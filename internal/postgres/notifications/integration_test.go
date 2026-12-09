package notifications_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/notifications"
	"github.com/AtalayaLabs/OxiCloud/internal/operations"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/core"
	pgops "github.com/AtalayaLabs/OxiCloud/internal/postgres/operations"
	"github.com/jackc/pgx/v5"
)

func (f fixture) drain(want int) {
	f.t.Helper()
	n, err := f.outbox.Drain(f.t.Context(), 64)
	must(f.t, err)
	if n != want {
		f.t.Fatalf("claimed %d outbox items, want %d", n, want)
	}
	f.t.Logf("transactional outbox claimed %d", n)
}

func TestInboxRealtimePostgresHTTP(t *testing.T) {
	f := newFixture(t)
	owner := f.browser("r3e-owner")
	member := f.browser("r3e-member")
	other := f.browser("r3e-unrelated")
	sameUser := f.browser("r3e-member")
	path := "/api/notifications"
	grantPath := "/api/grants/" + f.grant
	origin := f.http.URL
	folderTopic := "folder:" + f.folder

	noCSRF := owner
	noCSRF.csrf = ""
	noCSRF.call("POST", "/api/rt/ticket", nil, 403)
	ticket := member.ticket()
	member.dial("", "", 403)
	member.dial("", origin, 401)
	member.dial(ticket, "http://127.0.0.1:1", 403)
	sameUser.dial(ticket, origin, 401)
	other.dial(ticket, origin, 401)
	ws := member.dial(ticket, origin, 101)
	member.dial(ticket, origin, 401)
	expired := member.ticket()
	f.exec(`UPDATE oxi_go.realtime_tickets SET expires_at=clock_timestamp()-interval '1 sec' WHERE digest=$1`, digest(expired))
	member.dial(expired, origin, 401)
	ws.rpc(1, "rt.subscribe", folderTopic, `"ok":true`)
	ws.rpc(2, "rt.subscribe", "user:"+f.unrelated+":notifications", "no_read")
	ws.rpc(3, "rt.subscribe", "collab:"+f.folder, "unknown_topic")
	ws.rpc(4, "rt.collab_flush", "", "method_unavailable")
	otherWS := other.dial(other.ticket(), origin, 101)
	otherWS.rpc(1, "rt.subscribe", folderTopic, "no_read")
	otherWS.rpc(2, "rt.subscribe", "user:"+f.member+":notifications", "no_read")

	other.call("POST", grantPath+"/notify", nil, 404)
	owner.call("POST", grantPath+"/notify", nil, 204)
	if out := owner.call("POST", grantPath+"/notify", nil, 200); !strings.Contains(string(out), `"kind":"coalesced"`) {
		t.Fatalf("coalesced outcome missing: %s", out)
	}
	f.drain(1)
	ws.expect(1, "notification_received", 2*time.Second)
	otherWS.quiet()

	var first notifications.Page
	must(t, json.Unmarshal(member.call("GET", path, nil, 200), &first))
	if len(first.Items) != 1 || first.UnreadCount != 1 || first.Items[0].Kind != "share_granted" {
		t.Fatalf("unexpected first inbox page: %+v", first)
	}
	id := first.Items[0].ID
	other.call("POST", path+"/"+id+"/read", nil, 204)
	other.call("DELETE", path+"/"+id, nil, 204)
	var isolated notifications.Page
	must(t, json.Unmarshal(other.call("GET", path, nil, 200), &isolated))
	if isolated.Items == nil || len(isolated.Items) != 0 || isolated.UnreadCount != 0 {
		t.Fatalf("notification escaped account scope: %+v", isolated)
	}

	ctx := t.Context()
	grantEvent := func(tx pgx.Tx) (string, int64) {
		t.Helper()
		e := operations.Append{Event: operations.Event{
			Actor: operations.Actor{Kind: operations.UserActor, ID: f.owner}, Action: operations.GrantChanged, DriveID: &f.drive,
			Target: operations.Target{Kind: operations.GrantTarget, ID: f.grant}, OperationID: operations.OperationID(core.NewID()),
		}, Fingerprint: sha256.Sum256([]byte("explicit grant delivery fixture"))}
		must(t, pgops.Record(ctx, tx, e))
		var id int64
		must(t, tx.QueryRow(ctx, `SELECT event_id FROM oxi_go.operation_events WHERE operation_id=$1`, e.OperationID).Scan(&id))
		must(t, core.EnqueueGrantNotification(ctx, tx, id, f.grant))
		return string(e.OperationID), id
	}
	folderEvent := func(tx pgx.Tx) {
		t.Helper()
		e := operations.Append{Event: operations.Event{
			Actor: operations.Actor{Kind: operations.UserActor, ID: f.owner}, Action: operations.Renamed, DriveID: &f.drive,
			Target: operations.Target{Kind: operations.FolderTarget, ID: core.NewID()}, OperationID: operations.OperationID(core.NewID()),
			ParentBeforeID: &f.folder, ParentAfterID: &f.folder,
		}, Fingerprint: sha256.Sum256([]byte("folder touch"))}
		must(t, pgops.Record(ctx, tx, e))
		must(t, pgops.Record(ctx, tx, e))
	}
	aborted, err := f.pool.Begin(ctx)
	must(t, err)
	t.Cleanup(func() { _ = aborted.Rollback(context.Background()) })
	grantEvent(aborted)
	folderEvent(aborted)
	must(t, aborted.Rollback(ctx))
	f.drain(0)
	ws.quiet()

	late, err := f.pool.Begin(ctx)
	must(t, err)
	t.Cleanup(func() { _ = late.Rollback(context.Background()) })
	_, lateID := grantEvent(late)
	folderEvent(late)
	must(t, pgx.BeginFunc(ctx, f.pool, func(tx pgx.Tx) error {
		_, laterID := grantEvent(tx)
		if laterID <= lateID {
			t.Fatal("expected sequence allocated before later transaction")
		}
		return nil
	}))
	f.drain(1)
	ws.expect(1, "notification_received", 2*time.Second)
	f.drain(0)
	must(t, late.Commit(ctx))
	f.drain(2)
	ws.expect(1, "notification_received", 2*time.Second)
	ws.expect(1, "folder_invalidated", 2*time.Second)
	must(t, pgx.BeginFunc(ctx, f.pool, func(tx pgx.Tx) error {
		return core.EnqueueGrantNotification(ctx, tx, lateID, f.grant)
	}))
	f.drain(1)
	ws.quiet()

	var page notifications.Page
	must(t, json.Unmarshal(member.call("GET", path+"?limit=1", nil, 200), &page))
	if len(page.Items) != 1 || page.UnreadCount != 3 {
		t.Fatalf("delivery did not deduplicate: %+v", page)
	}
	before := url.QueryEscape(page.Items[0].CreatedAt.Format(time.RFC3339Nano))
	must(t, json.Unmarshal(member.call("GET", path+"?limit=1&before="+before, nil, 200), &page))
	after := url.QueryEscape(page.Items[0].CreatedAt.Format(time.RFC3339Nano))
	must(t, json.Unmarshal(member.call("GET", path+"?after="+after, nil, 200), &page))
	if len(page.Items) != 1 || page.Items[0].ID == id {
		t.Fatalf("strict time cursor failed: %+v", page)
	}
	member.call("POST", path+"/"+id+"/read", nil, 204)
	if out := member.call("POST", path+"/read-all", nil, 200); !strings.Contains(string(out), `"marked":2`) {
		t.Fatalf("mark all: %s", out)
	}
	member.call("GET", path+"/unread", nil, 200)
	member.call("DELETE", path+"/"+id, nil, 204)

	f.exec(`UPDATE oxi_go.users SET notify_on_share=false WHERE id=$1`, f.member)
	if out := owner.call("POST", grantPath+"/notify", nil, 200); !strings.Contains(string(out), "recipient_opted_out") {
		t.Fatalf("opt-out outcome missing: %s", out)
	}
	f.drain(0)
	f.exec(`UPDATE oxi_go.users SET notify_on_share=true WHERE id=$1`, f.member)

	var retryEvent string
	must(t, pgx.BeginFunc(ctx, f.pool, func(tx pgx.Tx) error {
		_, id := grantEvent(tx)
		retryEvent = "operation:" + strconv.FormatInt(id, 10)
		return nil
	}))
	// A failing insert must leave both the notification and its receipt retryable.
	f.exec(`CREATE FUNCTION oxi_go.r3e_fail_insert() RETURNS trigger LANGUAGE plpgsql
AS $$ BEGIN RAISE EXCEPTION 'synthetic R3E notification write failure'; END $$;
CREATE TRIGGER r3e_fail_insert BEFORE INSERT ON oxi_go.notifications
FOR EACH ROW EXECUTE FUNCTION oxi_go.r3e_fail_insert()`)
	f.drain(1)
	ws.quiet()
	var attempts int
	var admitted int
	must(t, f.pool.QueryRow(ctx, `SELECT attempts,(SELECT count(*) FROM oxi_go.notification_receipts WHERE event_key=$1)
 FROM oxi_go.notification_outbox WHERE event_key=$1`, retryEvent).Scan(&attempts, &admitted))
	if attempts != 1 || admitted != 0 {
		t.Fatalf("retry state attempts=%d receipts=%d", attempts, admitted)
	}
	f.exec(`DROP TRIGGER r3e_fail_insert ON oxi_go.notifications`)
	f.exec(`UPDATE oxi_go.notification_outbox SET ready_at=clock_timestamp() WHERE event_key=$1`, retryEvent)
	f.drain(1)
	ws.expect(1, "notification_received", 2*time.Second)

	var pending string
	must(t, pgx.BeginFunc(ctx, f.pool, func(tx pgx.Tx) error {
		_, id := grantEvent(tx)
		pending = "operation:" + strconv.FormatInt(id, 10)
		return nil
	}))

	originalSocket := ws
	ws = member.dial(member.ticket(), origin, 101)
	ws.rpc(1, "rt.subscribe", folderTopic, `"ok":true`)
	owner.call("DELETE", grantPath, nil, 204)
	owner.call("POST", grantPath+"/notify", nil, 404)
	must(t, pgx.BeginFunc(ctx, f.pool, func(tx pgx.Tx) error { folderEvent(tx); return nil }))
	f.drain(2)
	ws.expect(1, "permission_lost", 2*time.Second)
	originalSocket.expect(1, "permission_lost", 2*time.Second)
	var disposition string
	must(t, f.pool.QueryRow(ctx, `SELECT outcome FROM oxi_go.notification_receipts WHERE event_key=$1 AND user_id=$2`, pending, f.member).Scan(&disposition))
	if disposition != "ineligible" {
		t.Fatalf("revoked recipient delivery: %s", disposition)
	}
	ws.rpc(2, "rt.ping", "", "pong")
	ws.rpc(3, "rt.subscribe", folderTopic, "no_read")
	otherWS.quiet()

	accountOnly := f.browser("r3e-member")
	oldScopeTicket := accountOnly.ticket()
	f.exec(`UPDATE oxi_go.sessions SET scopes=ARRAY['account:ro']
 WHERE id=(SELECT session_id FROM oxi_go.realtime_tickets WHERE digest=$1)`, digest(oldScopeTicket))
	accountOnly.dial(oldScopeTicket, origin, 401)
	accountOnly.call("GET", path, nil, 200)
	accountOnly.call("POST", path+"/read-all", nil, 403)
	accountSocket := accountOnly.dial(accountOnly.ticket(), origin, 101)
	accountSocket.rpc(1, "rt.subscribe", "user:"+f.member+":notifications", `"ok":true`)
	accountSocket.rpc(2, "rt.subscribe", "server:status", "no_read")
	accountSocket.rpc(3, "rt.subscribe", "job:purge", "unknown_topic")

	oversized := other.dial(other.ticket(), origin, 101)
	must(t, oversized.SetWriteDeadline(time.Now().Add(time.Second)))
	_, err = oversized.Write([]byte{0x81, 0xfe, 0x40, 0x01})
	must(t, err)
	oversized.expect(8, "", 2*time.Second)

	expiredSessionTicket := sameUser.ticket()
	expirySocket := sameUser.dial(sameUser.ticket(), origin, 101)
	f.exec(`UPDATE oxi_go.sessions SET access_expires_at=clock_timestamp()-interval '1 sec'
 WHERE user_id=$1 AND id=(SELECT session_id FROM oxi_go.realtime_tickets WHERE digest=$2)`, f.member, digest(expiredSessionTicket))
	sameUser.dial(expiredSessionTicket, origin, 401)
	expirySocket.send(1, []byte(`{"jsonrpc":"2.0","id":1,"method":"rt.ping"}`))
	expirySocket.expect(8, "", 2*time.Second)
	member.call("POST", "/api/auth/logout", nil, 204)
	ws.send(1, []byte(`{"jsonrpc":"2.0","id":5,"method":"rt.ping"}`))
	ws.expect(8, "", 2*time.Second)
	otherWS.rpc(3, "rt.ping", "", "pong")
	otherWS.send(2, []byte{1, 2, 3})
	otherWS.expect(8, "", 2*time.Second)
}

func digest(ticket string) []byte {
	d := core.DigestToken(ticket)
	return d[:]
}
