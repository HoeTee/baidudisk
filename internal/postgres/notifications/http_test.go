package notifications_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/notifications"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/core"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/migrations"
	pginbox "github.com/AtalayaLabs/OxiCloud/internal/postgres/notifications"
	"github.com/AtalayaLabs/OxiCloud/internal/realtime"
	"github.com/AtalayaLabs/OxiCloud/internal/server"
	"github.com/AtalayaLabs/OxiCloud/internal/team"
	"github.com/AtalayaLabs/OxiCloud/internal/webbase"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const password = "synthetic-password-r3e"

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

type fixture struct {
	t                                              *testing.T
	pool                                           *pgxpool.Pool
	http                                           *httptest.Server
	outbox                                         pginbox.Outbox
	hub                                            *realtime.Hub
	owner, member, unrelated, folder, drive, grant string
	control                                        string
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	ctx := t.Context()
	dsn := os.Getenv("OXICLOUD_R3E_TEST_PG")
	if dsn == "" {
		t.Skip("set OXICLOUD_R3E_TEST_PG to the isolated loopback r3e fixture")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	must(t, err)
	if cfg.ConnConfig.Host != "127.0.0.1" || cfg.ConnConfig.Database != "r3e" || cfg.ConnConfig.User != "r3e" ||
		cfg.ConnConfig.TLSConfig != nil || len(cfg.ConnConfig.Fallbacks) != 0 {
		t.Fatal("expected dedicated r3e test database on loopback")
	}
	admin, err := pgxpool.NewWithConfig(ctx, cfg)
	must(t, err)
	t.Cleanup(admin.Close)
	cfg = cfg.Copy()
	cfg.ConnConfig.Database = "r3e_" + strings.ReplaceAll(core.NewID(), "-", "")
	ident := pgx.Identifier{cfg.ConnConfig.Database}.Sanitize()
	_, err = admin.Exec(ctx, "CREATE DATABASE "+ident)
	must(t, err)
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := admin.Exec(cleanup, "DROP DATABASE "+ident)
		if err != nil {
			t.Error(err)
		}
	})
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	must(t, err)
	t.Cleanup(pool.Close)
	paths := migrations.Paths{Objects: t.TempDir(), Staging: t.TempDir(), Archives: t.TempDir()}
	must(t, migrations.ApplyR3I1Fixture(ctx, pool, paths))
	f := fixture{t: t, pool: pool, hub: realtime.NewHub(), outbox: pginbox.Outbox{Pool: pool},
		member: core.NewID(), unrelated: core.NewID(), folder: core.NewID(), grant: core.NewID()}
	f.exec(pginbox.SchemaSQL)
	store := core.Store{Pool: pool, BrowserIdentity: true}
	hash := core.HashPassword(password, nil)
	owner, err := store.Setup(ctx, "r3e-owner", "r3e-owner@example.invalid", hash)
	must(t, err)
	f.owner = string(owner.ID)
	f.exec(`INSERT INTO oxi_go.users(id,username,email,password,role,notify_on_share)
 VALUES($1,'r3e-member','r3e-member@example.invalid',$3,'user',true),
 ($2,'r3e-unrelated','r3e-unrelated@example.invalid',$3,'user',false)`, f.member, f.unrelated, hash)
	f.exec(`INSERT INTO oxi_go.user_quota(id) VALUES($1),($2)`, f.member, f.unrelated)
	var root string
	must(t, pool.QueryRow(ctx, `SELECT id,root_id FROM oxi_go.drives WHERE default_for=$1`, f.owner).Scan(&f.drive, &root))
	f.exec(`INSERT INTO oxi_go.nodes(id,drive_id,parent_id,kind,name,owner_id)
 VALUES($1,$2,$3,'folder','Shared for R3E',$4)`, f.folder, f.drive, root, f.owner)
	f.exec(`INSERT INTO oxi_go.grants(id,node_id,user_id,level,granted_by) VALUES($1,$2,$3,1,$4)`, f.grant, f.folder, f.member, f.owner)
	mux := http.NewServeMux()
	base, err := webbase.New(store, "r3e-contract", "")
	must(t, err)
	base.Register(mux, http.NotFoundHandler())
	team.Register(mux, core.TeamStore{Store: store, Record: core.RecordTeamOperation}, base.AuthenticateUpload)
	notifications.Register(mux, core.NotificationStore{Store: store}, base.AuthenticateUpload)
	rt := realtime.Service{Backend: core.RealtimeStore{Store: store}, Hub: f.hub, Authenticate: base.AuthenticateUpload,
		Origin: func(r *http.Request) bool {
			site := r.Header.Get("Sec-Fetch-Site")
			return site != "cross-site" && site != "same-site" && r.Header.Get("Origin") == "http://"+r.Host
		}}
	rt.Register(mux)
	var handler http.Handler = mux
	if dir := os.Getenv("OXICLOUD_R3E_SPA"); dir != "" {
		spa, err := server.OpenSPA(dir)
		must(t, err)
		t.Cleanup(func() { _ = spa.Close() })
		mux.Handle("/", spa)
		f.control = "/r3e-fixture-" + core.NewID()
		mux.HandleFunc("POST "+f.control, func(w http.ResponseWriter, r *http.Request) {
			f.hub.DisconnectAll()
			if _, err := f.pool.Exec(r.Context(), `DELETE FROM oxi_go.notification_throttles WHERE grant_id=$1`, f.grant); err != nil {
				http.Error(w, err.Error(), 500)
				return
			}
			w.WriteHeader(204)
		})
		handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/config" {
				mux.ServeHTTP(w, r)
				return
			}
			capture := httptest.NewRecorder()
			mux.ServeHTTP(capture, r)
			var result map[string]any
			if json.Unmarshal(capture.Body.Bytes(), &result) != nil {
				http.Error(w, "could not read fixture config", 500)
				return
			}
			features, ok := result["features"].(map[string]any)
			if !ok {
				http.Error(w, "fixture config has no features", 500)
				return
			}
			features["message_bus"] = true
			features["shared_worker_bus"] = true
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(result)
		})
	}
	f.http = httptest.NewServer(handler)
	t.Cleanup(f.http.Close)
	t.Cleanup(f.hub.DisconnectAll)
	listener, cancel := context.WithCancel(ctx)
	stopped, ready := make(chan error, 1), make(chan struct{})
	go func() { stopped <- f.outbox.Listen(listener, func() { close(ready) }, f.hub.Publish) }()
	select {
	case <-ready:
	case err := <-stopped:
		cancel()
		t.Fatal(err)
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("LISTEN startup timeout")
	}
	t.Cleanup(func() { cancel(); <-stopped })
	t.Logf("isolated PostgreSQL %s:%d/%s and HTTP %s", cfg.ConnConfig.Host, cfg.ConnConfig.Port, cfg.ConnConfig.Database, f.http.URL)
	return f
}

func (f fixture) exec(sql string, args ...any) {
	f.t.Helper()
	_, err := f.pool.Exec(f.t.Context(), sql, args...)
	must(f.t, err)
}

type browser struct {
	f      fixture
	client *http.Client
	csrf   string
}

func (f fixture) browser(name string) browser {
	f.t.Helper()
	jar, err := cookiejar.New(nil)
	must(f.t, err)
	b := browser{f: f, client: &http.Client{Jar: jar, Timeout: 5 * time.Second}}
	b.call("POST", "/api/auth/login", map[string]string{"username": name, "password": password}, 200)
	for _, c := range jar.Cookies(b.origin()) {
		if c.Name == "oxicloud_csrf" {
			b.csrf = c.Value
		}
	}
	if b.csrf == "" {
		f.t.Fatal("missing CSRF cookie")
	}
	return b
}
func (b browser) origin() *url.URL {
	out, err := url.Parse(b.f.http.URL)
	must(b.f.t, err)
	return out
}
func (b browser) call(method, path string, body any, status int) []byte {
	t := b.f.t
	t.Helper()
	var data []byte
	if body != nil {
		var err error
		data, err = json.Marshal(body)
		must(t, err)
	}
	r, err := http.NewRequestWithContext(t.Context(), method, b.f.http.URL+path, bytes.NewReader(data))
	must(t, err)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", b.f.http.URL)
	r.Header.Set("X-CSRF-Token", b.csrf)
	res, err := b.client.Do(r)
	must(t, err)
	defer res.Body.Close()
	data, err = io.ReadAll(res.Body)
	must(t, err)
	if res.StatusCode != status {
		t.Fatalf("%s %s status=%d, want %d: %s", method, path, res.StatusCode, status, data)
	}
	t.Logf("%s %s -> %d", method, strings.Split(path, "?")[0], status)
	return data
}
func (b browser) ticket() string {
	var out struct {
		Ticket      string
		Expires     int    `json:"expires_in_seconds"`
		Subprotocol string `json:"subprotocol"`
	}
	must(b.f.t, json.Unmarshal(b.call("POST", "/api/rt/ticket", nil, 200), &out))
	if out.Ticket == "" || out.Expires != 30 || out.Subprotocol != "oxi.ticket."+out.Ticket {
		b.f.t.Fatal("invalid ticket response")
	}
	return out.Ticket
}

type wire struct {
	t *testing.T
	net.Conn
	reader *bufio.Reader
}

func (b browser) dial(ticket, origin string, want int) *wire {
	t := b.f.t
	t.Helper()
	addr := b.origin().Host
	conn, err := net.DialTimeout("tcp", addr, 3*time.Second)
	must(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	r, err := http.NewRequest("GET", b.f.http.URL+"/api/rt/ws", nil)
	must(t, err)
	for _, c := range b.client.Jar.Cookies(b.origin()) {
		r.AddCookie(c)
	}
	r.Header.Set("Connection", "Upgrade")
	r.Header.Set("Upgrade", "websocket")
	r.Header.Set("Sec-WebSocket-Version", "13")
	r.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	if ticket != "" {
		r.Header.Set("Sec-WebSocket-Protocol", "oxi.ticket."+ticket)
	}
	must(t, conn.SetDeadline(time.Now().Add(3*time.Second)))
	must(t, r.Write(conn))
	reader := bufio.NewReader(conn)
	resp, err := http.ReadResponse(reader, r)
	must(t, err)
	if resp.StatusCode != want {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("WebSocket handshake status=%d, want %d: %s", resp.StatusCode, want, body)
	}
	t.Logf("WebSocket upgrade -> %d", want)
	if want != 101 {
		_ = resp.Body.Close()
		_ = conn.Close()
		return nil
	}
	if resp.Header.Get("Sec-WebSocket-Accept") != "s3pPLMBiTxaQ9kYGzzhZRbK+xOo=" ||
		resp.Header.Get("Sec-WebSocket-Protocol") != "oxi.ticket."+ticket {
		t.Fatal("invalid upgrade response")
	}
	return &wire{t, conn, reader}
}
func (w *wire) send(op byte, body []byte) {
	w.t.Helper()
	mask := []byte{11, 19, 23, 29}
	packet := []byte{0x80 | op, 0x80 | byte(len(body))}
	packet = append(packet, mask...)
	for i, b := range body {
		packet = append(packet, b^mask[i%4])
	}
	must(w.t, w.SetWriteDeadline(time.Now().Add(time.Second)))
	_, err := w.Write(packet)
	must(w.t, err)
}
func (w *wire) rpc(id int, method, topic string, contains string) {
	w.t.Helper()
	w.send(1, []byte(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":%q,"params":{"topic":%q}}`, id, method, topic)))
	w.expect(1, contains, 2*time.Second)
}
func (w *wire) receive(timeout time.Duration) (byte, []byte, error) {
	if err := w.SetReadDeadline(time.Now().Add(timeout)); err != nil {
		return 0, nil, err
	}
	var header [2]byte
	if _, err := io.ReadFull(w.reader, header[:]); err != nil {
		return 0, nil, err
	}
	n := uint16(header[1])
	if n == 126 {
		if err := binary.Read(w.reader, binary.BigEndian, &n); err != nil {
			return 0, nil, err
		}
	}
	data := make([]byte, n)
	_, err := io.ReadFull(w.reader, data)
	return header[0] & 15, data, err
}
func (w *wire) expect(code byte, contains string, timeout time.Duration) {
	w.t.Helper()
	opcode, body, err := w.receive(timeout)
	must(w.t, err)
	if opcode != code || !bytes.Contains(body, []byte(contains)) {
		w.t.Fatalf("frame opcode=%d body=%q, expected opcode=%d containing %q", opcode, body, code, contains)
	}
	w.t.Logf("WebSocket opcode=%d body=%q", opcode, body)
}
func (w *wire) quiet() {
	w.t.Helper()
	opcode, body, err := w.receive(300 * time.Millisecond)
	if netErr, ok := err.(net.Error); !ok || !netErr.Timeout() {
		w.t.Fatalf("expected silence, got frame opcode=%d body=%q err=%v", opcode, body, err)
	}
}
