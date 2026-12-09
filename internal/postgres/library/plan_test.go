package library_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AtalayaLabs/OxiCloud/internal/team"
	"github.com/jackc/pgx/v5"
)

type planTrace chan pgx.TraceQueryStartData

func (p planTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	if strings.HasPrefix(q.SQL, "WITH hits AS MATERIALIZED") {
		p <- q
	}
	return ctx
}

func (p planTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestLibraryMetadataPlans(t *testing.T) {
	trace := make(planTrace, 8)
	f := start(t, false, trace)
	owner, member, ownerID, memberID := setup(t, f)
	ctx := t.Context()
	seed := func(name string, allow bool) string {
		t.Helper()
		d := parse[drive](t, owner.call(t, "POST", "/api/drives", team.DriveInput{Kind: "shared", Name: name,
			Owner: team.Subject{Type: "user", ID: ownerID}}, 201))
		if allow {
			owner.call(t, "POST", "/api/admin/drives/"+d.ID+"/members", team.GrantInput{
				Subject: team.Subject{Type: "user", ID: memberID}, Role: "viewer"}, 201)
		}
		_, err := f.pool.Exec(ctx, `INSERT INTO oxi_go.nodes(id,drive_id,parent_id,kind,name,owner_id)
		 SELECT gen_random_uuid(),$1,$2,'folder','document-'||i::text,$3 FROM generate_series(1,60000) AS i`, d.ID, d.Root, ownerID)
		must(t, err)
		owner.folder(t, d.Root, "quasar-hidden-or-visible")
		return owner.folder(t, d.Root, "memo-with-quasar-token")
	}
	visible := seed("Visible index fixture", true)
	seed("Private index fixture", false)
	_, err := f.pool.Exec(ctx, "ANALYZE oxi_go.nodes")
	must(t, err)
	p := member.page(t, "/api/search?query=quasar-token")
	ids(t, p, visible)
	suggest := member.call(t, "GET", "/api/search/suggest?query=quasar", nil, 200)
	result := parse[struct {
		Items []struct{ ID string } `json:"suggestions"`
	}](t, suggest)
	if len(result.Items) != 1 {
		t.Fatalf("expected one authorized suggestion, body %s", suggest.body)
	}
	var log strings.Builder
	for _, spec := range []struct{ name, index string }{
		{"contains", "oxi_library_name_contains"},
		{"prefix", "oxi_library_name_prefix"},
	} {
		var query pgx.TraceQueryStartData
		select {
		case query = <-trace:
		default:
			t.Fatal("no HTTP query captured")
		}
		rows, err := f.pool.Query(ctx, "EXPLAIN (ANALYZE, BUFFERS, COSTS, TIMING OFF) "+query.SQL, query.Args...)
		must(t, err)
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		must(t, err)
		plan := strings.Join(lines, "\n")
		if !strings.Contains(plan, spec.index) {
			t.Errorf("expected %s in the %s plan:\n%s", spec.index, spec.name, plan)
		}
		log.WriteString(spec.name + "\n" + plan + "\n\n")
	}
	t.Logf("120,004 synthetic descendants on two drives with rare matches and one authorized drive\n%s", log.String())
	if out := os.Getenv("OXICLOUD_R3Q_TEST_ARTIFACTS"); out != "" {
		must(t, os.WriteFile(filepath.Join(out, "metadata-query-plans.txt"), []byte(log.String()), 0600))
	}
}
