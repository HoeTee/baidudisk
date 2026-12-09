package migrations_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	pgcollab "github.com/AtalayaLabs/OxiCloud/internal/postgres/collab"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/core"
	"github.com/AtalayaLabs/OxiCloud/internal/postgres/migrations"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestInstallation(t *testing.T) {
	dsn := os.Getenv("OXICLOUD_R3I1_MIGRATION_PG")
	if dsn == "" {
		t.Skip("set OXICLOUD_R3I1_MIGRATION_PG to the isolated loopback fixture")
	}
	base, err := url.Parse(dsn)
	requireOK(t, err)
	if base.Hostname() != "127.0.0.1" || base.Path != "/postgres" {
		t.Fatal("expected isolated PostgreSQL loopback maintenance database")
	}
	admin, err := pgxpool.New(t.Context(), dsn)
	requireOK(t, err)
	defer admin.Close()

	for i, name := range []string{"fresh", "upgrade", "browser_upgrade", "r3i3_metadata", "r3i3_content", "legacy"} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			db := "r3i1_" + name + "_" + strconv.Itoa(os.Getpid()) + "_" + strconv.Itoa(i)
			_, err := admin.Exec(ctx, "CREATE DATABASE "+db)
			requireOK(t, err)
			endpoint := *base
			endpoint.Path = "/" + db
			pool, err := pgxpool.New(ctx, endpoint.String())
			requireOK(t, err)
			defer pool.Close()
			paths := migrations.Paths{Objects: t.TempDir(), Staging: t.TempDir(), Archives: t.TempDir()}
			if name == "legacy" {
				_, err = pool.Exec(ctx, "CREATE SCHEMA auth")
				requireOK(t, err)
				if err := migrations.Apply(ctx, pool, paths); !errors.Is(err, migrations.ErrCatalog) {
					t.Fatalf("legacy admission returned %v", err)
				}
				return
			}
			if name == "r3i3_metadata" || name == "r3i3_content" {
				content := name == "r3i3_content"
				requireOK(t, migrations.ApplyR3I3Fixture(ctx, pool, paths, content))
				var before, after string
				const prior = `SELECT string_agg(version||':'||fingerprint,',' ORDER BY version) FROM oxi_go.schema_migrations WHERE version <= 5`
				requireOK(t, pool.QueryRow(ctx, prior).Scan(&before))
				_, err := pool.Exec(ctx, "CREATE TABLE oxi_go.browser_oidc_settings(collision boolean)")
				requireOK(t, err)
				if err := migrations.Apply(ctx, pool, paths); err == nil || !strings.Contains(err.Error(), "browser provider schema upgrade step 2") {
					t.Fatalf("expected failure after provider and sharing DDL, got %v", err)
				}
				var rolledBack bool
				requireOK(t, pool.QueryRow(ctx, `SELECT to_regclass('oxi_go.public_links') IS NULL
      AND to_regclass('oxi_go.private_download_intents') IS NULL
      AND to_regclass('oxi_go.identity_provider_sessions') IS NULL
      AND NOT EXISTS (SELECT FROM oxi_go.schema_migrations WHERE version > 5)`).Scan(&rolledBack))
				if !rolledBack {
					t.Fatal("late failure left partial shared schema")
				}
				requireOK(t, pool.QueryRow(ctx, prior).Scan(&after))
				if before != after {
					t.Fatal("late failure changed prior ledger")
				}
				_, err = pool.Exec(ctx, "ALTER TABLE oxi_go.browser_oidc_settings RENAME TO failed_r3i5_settings_fixture")
				requireOK(t, err)
				requireOK(t, migrations.Apply(ctx, pool, paths))
				requireOK(t, migrations.Apply(ctx, pool, paths))
				requireOK(t, migrations.Ready(ctx, pool, paths))
				requireOK(t, pool.QueryRow(ctx, prior).Scan(&after))
				if before != after {
					t.Fatal("integration changed prior migration fingerprints")
				}
				if !content && !errors.Is(migrations.ReadyWithContent(ctx, pool, paths), migrations.ErrCatalog) {
					t.Fatal("content admission should require its optional version")
				}
				requireOK(t, migrations.ApplyWithContent(ctx, pool, paths))
				requireOK(t, migrations.ReadyWithContent(ctx, pool, paths))
				requireOK(t, migrations.Apply(ctx, pool, paths))
				requireOK(t, migrations.ReadyWithContent(ctx, pool, paths))
				return
			}
			var ownerID, sessionID string
			var previousLedger string
			if name == "browser_upgrade" {
				requireOK(t, migrations.ApplyR3I2Fixture(ctx, pool, paths))
				requireOK(t, pool.QueryRow(ctx, `SELECT string_agg(fingerprint, ',' ORDER BY version) FROM oxi_go.schema_migrations`).Scan(&previousLedger))
				_, err = pool.Exec(ctx, `CREATE TABLE oxi_go.media_playlists (collision boolean)`)
				requireOK(t, err)
				if err := migrations.ApplyWithContent(ctx, pool, paths); err == nil || !strings.Contains(err.Error(), "library and media schema upgrade step 2") {
					t.Fatalf("expected media collision after library DDL, got %v", err)
				}
				var rolledBack bool
				requireOK(t, pool.QueryRow(ctx, `SELECT version=3 AND to_regclass('oxi_go.library_marks') IS NULL
					AND to_regclass('oxi_go.oxi_library_name_contains') IS NULL
					AND (SELECT count(*)=3 FROM oxi_go.schema_migrations) FROM oxi_go.installation`).Scan(&rolledBack))
				if !rolledBack {
					t.Fatal("failed integration upgrade left partial library DDL or ledger entries")
				}
				_, err = pool.Exec(ctx, `ALTER TABLE oxi_go.media_playlists RENAME TO failed_media_upgrade_fixture`)
				requireOK(t, err)
			}
			if name == "upgrade" {
				requireOK(t, migrations.ApplyR2Fixture(ctx, pool, paths))
				r2 := core.Store{Pool: pool}
				owner, err := r2.Setup(ctx, "upgrade-owner", "upgrade-owner@example.test", core.HashPassword("upgrade-passphrase", nil))
				requireOK(t, err)
				session, err := r2.Login(ctx, owner.Username, "upgrade-passphrase")
				requireOK(t, err)
				ownerID, sessionID = owner.ID, string(session.Principal.SessionID)
				_, err = pool.Exec(ctx, "CREATE TABLE oxi_go.schema_migrations (collision boolean)")
				requireOK(t, err)
				if err := migrations.Apply(ctx, pool, paths); err == nil || !strings.Contains(err.Error(), "upgrade step 5") {
					t.Fatalf("expected last-step upgrade failure, got %v", err)
				}
				var version int
				var rolledBack bool
				requireOK(t, pool.QueryRow(ctx, `SELECT version,
				  to_regclass('oxi_go.operation_events') IS NULL AND
				  to_regclass('oxi_go.team_direct_members') IS NULL AND
				  NOT EXISTS (SELECT 1 FROM information_schema.columns
				    WHERE table_schema='oxi_go' AND table_name='users' AND column_name='force_password_change')
				  FROM oxi_go.installation`).Scan(&version, &rolledBack))
				if version != 1 || !rolledBack {
					t.Fatal("failed migration left partial DDL or version")
				}
				_, err = pool.Exec(ctx, "ALTER TABLE oxi_go.schema_migrations RENAME TO failed_upgrade_fixture")
				requireOK(t, err)
			}
			requireOK(t, migrations.Apply(ctx, pool, paths))
			requireOK(t, migrations.Ready(ctx, pool, paths))
			var metadataOnly bool
			requireOK(t, pool.QueryRow(ctx, `SELECT to_regclass('oxi_go.library_marks') IS NOT NULL
				AND to_regclass('oxi_go.media_playlists') IS NOT NULL
				AND to_regclass('oxi_go.library_content_queue') IS NULL`).Scan(&metadataOnly))
			if !metadataOnly || !errors.Is(migrations.ReadyWithContent(ctx, pool, paths), migrations.ErrCatalog) {
				t.Fatal("metadata-only installation does not match its declared catalog")
			}
			if name == "browser_upgrade" {
				var ledger string
				requireOK(t, pool.QueryRow(ctx, `SELECT string_agg(fingerprint, ',' ORDER BY version) FROM oxi_go.schema_migrations WHERE version <= 3`).Scan(&ledger))
				if ledger != previousLedger {
					t.Fatal("upgrade changed earlier fingerprints")
				}
				requireOK(t, migrations.ApplyWithContent(ctx, pool, paths))
				requireOK(t, migrations.ReadyWithContent(ctx, pool, paths))
				// Disabling content search retains the installed queue and its ledger.
				requireOK(t, migrations.Apply(ctx, pool, paths))
				requireOK(t, migrations.ReadyWithContent(ctx, pool, paths))
			}
			requireOK(t, migrations.Apply(ctx, pool, paths))
			requireOK(t, migrations.Ready(ctx, pool, paths))
			if name == "upgrade" {
				var preserved bool
				requireOK(t, pool.QueryRow(ctx, `SELECT active AND NOT force_password_change
				  AND scopes=ARRAY['files:rw'] AND s.created_at=s.expires_at-interval '24 hours'
				  FROM oxi_go.users u JOIN oxi_go.sessions s ON s.user_id=u.id WHERE u.id=$1 AND s.id=$2`,
					ownerID, sessionID).Scan(&preserved))
				if !preserved {
					t.Fatal("R2 identity or its file-only session changed during upgrade")
				}
			}
			_, err = pool.Exec(ctx, "UPDATE oxi_go.schema_migrations SET fingerprint=repeat('0',64) WHERE version=2")
			requireOK(t, err)
			if err := migrations.Ready(ctx, pool, paths); !errors.Is(err, migrations.ErrCatalog) {
				t.Fatalf("corrupt ledger admitted by readiness: %v", err)
			}
		})
	}
}

// TestCollaborationLedger pins the independent collab layer at ledger revision
// 9: it upgrades both metadata-only and content catalogs without changing
// fingerprints 1-5, keeps the two states distinct, is repeatable, and rolls
// back a failed upgrade. Revision 9 leaves 6-8 to the sibling
// sharing/provider/operations lanes; a common release must reconcile 6-9.
func TestCollaborationLedger(t *testing.T) {
	dsn := os.Getenv("OXICLOUD_R3I1_MIGRATION_PG")
	if dsn == "" {
		t.Skip("set OXICLOUD_R3I1_MIGRATION_PG to the isolated loopback fixture")
	}
	base, err := url.Parse(dsn)
	requireOK(t, err)
	if base.Hostname() != "127.0.0.1" || base.Path != "/postgres" {
		t.Fatal("expected isolated PostgreSQL loopback maintenance database")
	}
	admin, err := pgxpool.New(t.Context(), dsn)
	requireOK(t, err)
	defer admin.Close()

	ledgerFingerprints := func(t *testing.T, pool *pgxpool.Pool, upTo int) map[int]string {
		t.Helper()
		rows, err := pool.Query(t.Context(), `SELECT version,fingerprint FROM oxi_go.schema_migrations WHERE version<=$1 ORDER BY version`, upTo)
		requireOK(t, err)
		defer rows.Close()
		out := make(map[int]string)
		for rows.Next() {
			var version int
			var digest string
			requireOK(t, rows.Scan(&version, &digest))
			out[version] = digest
		}
		requireOK(t, rows.Err())
		return out
	}
	versions := func(t *testing.T, pool *pgxpool.Pool) []int {
		t.Helper()
		rows, err := pool.Query(t.Context(), `SELECT version FROM oxi_go.schema_migrations ORDER BY version`)
		requireOK(t, err)
		defer rows.Close()
		var out []int
		for rows.Next() {
			var version int
			requireOK(t, rows.Scan(&version))
			out = append(out, version)
		}
		requireOK(t, rows.Err())
		return out
	}
	equalInts := func(left, right []int) bool {
		if len(left) != len(right) {
			return false
		}
		for i := range left {
			if left[i] != right[i] {
				return false
			}
		}
		return true
	}
	hasCollab := func(t *testing.T, pool *pgxpool.Pool) bool {
		t.Helper()
		var present bool
		requireOK(t, pool.QueryRow(t.Context(), `SELECT to_regclass('oxi_go.collab_documents') IS NOT NULL
			AND to_regclass('oxi_go.wopi_locks') IS NOT NULL AND to_regclass('oxi_go.edit_stages') IS NOT NULL`).Scan(&present))
		return present
	}

	for i, name := range []string{"metadata_collab", "content_collab", "content_from_metadata", "collab_rollback"} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			db := "r3i4_" + name + "_" + strconv.Itoa(os.Getpid()) + "_" + strconv.Itoa(i)
			_, err := admin.Exec(ctx, "CREATE DATABASE "+db)
			requireOK(t, err)
			endpoint := *base
			endpoint.Path = "/" + db
			pool, err := pgxpool.New(ctx, endpoint.String())
			requireOK(t, err)
			defer pool.Close()
			paths := migrations.Paths{Objects: t.TempDir(), Staging: t.TempDir(), Archives: t.TempDir()}

			switch name {
			case "metadata_collab":
				requireOK(t, migrations.ApplyR3I3Fixture(ctx, pool, paths, false))
				before := ledgerFingerprints(t, pool, 5)
				if len(before) != 4 || !equalInts(versions(t, pool), []int{1, 2, 3, 4}) || hasCollab(t, pool) {
					t.Fatalf("metadata fixture ledger = %v, collab present = %v", before, hasCollab(t, pool))
				}
				requireOK(t, migrations.Apply(ctx, pool, paths))
				requireOK(t, migrations.Ready(ctx, pool, paths))
				if !errors.Is(migrations.ReadyWithContent(ctx, pool, paths), migrations.ErrCatalog) {
					t.Fatal("metadata collab installation admitted as content-ready")
				}
				if !equalInts(versions(t, pool), []int{1, 2, 3, 4, 6, 7, 8, 9, 10, 11, 12, 13}) || !hasCollab(t, pool) {
					t.Fatalf("metadata upgrade versions = %v, collab = %v", versions(t, pool), hasCollab(t, pool))
				}
				var contentQueue bool
				requireOK(t, pool.QueryRow(ctx, `SELECT to_regclass('oxi_go.library_content_queue') IS NOT NULL`).Scan(&contentQueue))
				if contentQueue {
					t.Fatal("collab upgrade silently installed the optional content schema")
				}
				after := ledgerFingerprints(t, pool, 5)
				for version, digest := range before {
					if after[version] != digest {
						t.Fatalf("collab upgrade changed fingerprint %d", version)
					}
				}
				requireOK(t, migrations.Apply(ctx, pool, paths))
				requireOK(t, migrations.Ready(ctx, pool, paths))
				if !equalInts(versions(t, pool), []int{1, 2, 3, 4, 6, 7, 8, 9, 10, 11, 12, 13}) {
					t.Fatalf("repeat metadata upgrade versions = %v", versions(t, pool))
				}
			case "content_collab":
				requireOK(t, migrations.ApplyR3I3ContentFixture(ctx, pool, paths))
				before := ledgerFingerprints(t, pool, 5)
				if len(before) != 5 || !equalInts(versions(t, pool), []int{1, 2, 3, 4, 5}) || hasCollab(t, pool) {
					t.Fatalf("content fixture ledger = %v, collab present = %v", before, hasCollab(t, pool))
				}
				requireOK(t, migrations.ApplyWithContent(ctx, pool, paths))
				requireOK(t, migrations.ReadyWithContent(ctx, pool, paths))
				if !equalInts(versions(t, pool), []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13}) || !hasCollab(t, pool) {
					t.Fatalf("content upgrade versions = %v, collab = %v", versions(t, pool), hasCollab(t, pool))
				}
				after := ledgerFingerprints(t, pool, 5)
				for version, digest := range before {
					if after[version] != digest {
						t.Fatalf("content collab upgrade changed fingerprint %d", version)
					}
				}
				requireOK(t, migrations.ApplyWithContent(ctx, pool, paths))
				if !equalInts(versions(t, pool), []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13}) {
					t.Fatalf("repeat content upgrade versions = %v", versions(t, pool))
				}
				// A metadata Apply must retain the installed optional content layer.
				requireOK(t, migrations.Apply(ctx, pool, paths))
				requireOK(t, migrations.ReadyWithContent(ctx, pool, paths))
			case "content_from_metadata":
				requireOK(t, migrations.ApplyR3I3Fixture(ctx, pool, paths, false))
				requireOK(t, migrations.Apply(ctx, pool, paths))
				requireOK(t, migrations.ApplyWithContent(ctx, pool, paths))
				requireOK(t, migrations.ReadyWithContent(ctx, pool, paths))
				if !equalInts(versions(t, pool), []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13}) {
					t.Fatalf("late content upgrade versions = %v", versions(t, pool))
				}
			case "collab_rollback":
				requireOK(t, migrations.ApplyR3I3Fixture(ctx, pool, paths, false))
				_, err := pool.Exec(ctx, `CREATE TABLE oxi_go.collab_documents (collision boolean)`)
				requireOK(t, err)
				if err := migrations.Apply(ctx, pool, paths); err == nil || !strings.Contains(err.Error(), "collaboration schema upgrade step 1") {
					t.Fatalf("expected collab DDL collision, got %v", err)
				}
				var version int
				var rolledBack bool
				requireOK(t, pool.QueryRow(ctx, `SELECT version,
				  to_regclass('oxi_go.edit_stages') IS NULL AND to_regclass('oxi_go.wopi_locks') IS NULL
				  AND (SELECT count(*)=4 FROM oxi_go.schema_migrations) FROM oxi_go.installation`).Scan(&version, &rolledBack))
				if version != 4 || !rolledBack {
					t.Fatalf("failed collab upgrade left version=%d partial DDL or ledger", version)
				}
				_, err = pool.Exec(ctx, `ALTER TABLE oxi_go.collab_documents RENAME TO failed_collab_fixture`)
				requireOK(t, err)
				requireOK(t, migrations.Apply(ctx, pool, paths))
				requireOK(t, migrations.Ready(ctx, pool, paths))
			}
		})
	}
}

// TestLegacyCollabUpgrade pins the pre-join R3I4 catalog: revision 9 with the
// intentional 6-8 hole (rows 1-4, optional 5, 9). Apply must accept exactly
// that shape, preserve the existing fingerprints and applied_at, and install
// the joined 6-8 and 10-11 rows transactionally. Ready stays strict, so the sparse
// catalog is not ready until the backfill lands, and arbitrary partial sets are
// rejected without mutating the ledger.
func TestLegacyCollabUpgrade(t *testing.T) {
	dsn := os.Getenv("OXICLOUD_R3I1_MIGRATION_PG")
	if dsn == "" {
		t.Skip("set OXICLOUD_R3I1_MIGRATION_PG to the isolated loopback fixture")
	}
	base, err := url.Parse(dsn)
	requireOK(t, err)
	if base.Hostname() != "127.0.0.1" || base.Path != "/postgres" {
		t.Fatal("expected isolated PostgreSQL loopback maintenance database")
	}
	admin, err := pgxpool.New(t.Context(), dsn)
	requireOK(t, err)
	defer admin.Close()

	nonce := strconv.FormatInt(time.Now().UnixNano(), 10)
	legacyDigest := func() string {
		normalized := strings.ReplaceAll(pgcollab.Schema, "\r\n", "\n")
		sum := sha256.Sum256([]byte(normalized))
		return hex.EncodeToString(sum[:])
	}()

	type ledgerRow struct {
		version     int
		fingerprint string
		appliedAt   time.Time
	}
	readRows := func(t *testing.T, pool *pgxpool.Pool) []ledgerRow {
		t.Helper()
		rows, err := pool.Query(t.Context(), `SELECT version,fingerprint,applied_at FROM oxi_go.schema_migrations ORDER BY version`)
		requireOK(t, err)
		defer rows.Close()
		var out []ledgerRow
		for rows.Next() {
			var row ledgerRow
			requireOK(t, rows.Scan(&row.version, &row.fingerprint, &row.appliedAt))
			out = append(out, row)
		}
		requireOK(t, rows.Err())
		return out
	}
	openDB := func(t *testing.T, name string) (*pgxpool.Pool, migrations.Paths) {
		t.Helper()
		ctx := t.Context()
		_, err := admin.Exec(ctx, `DROP DATABASE IF EXISTS `+name+` WITH (FORCE)`)
		requireOK(t, err)
		_, err = admin.Exec(ctx, `CREATE DATABASE `+name)
		requireOK(t, err)
		endpoint := *base
		endpoint.Path = "/" + name
		pool, err := pgxpool.New(ctx, endpoint.String())
		requireOK(t, err)
		paths := migrations.Paths{Objects: t.TempDir(), Staging: t.TempDir(), Archives: t.TempDir()}
		t.Cleanup(func() {
			pool.Close()
			_, _ = admin.Exec(context.Background(), `DROP DATABASE IF EXISTS `+name+` WITH (FORCE)`)
		})
		return pool, paths
	}

	// A control full install supplies the joined 6-8 and 10-11 fingerprints
	// without duplicating the lane DDL in this test.
	controlName := "r3i4_legacy_control_" + nonce
	control, controlPaths := openDB(t, controlName)
	requireOK(t, migrations.Apply(t.Context(), control, controlPaths))
	controlLedger := make(map[int]string)
	for _, row := range readRows(t, control) {
		controlLedger[row.version] = row.fingerprint
	}
	control.Close()
	_, err = admin.Exec(t.Context(), `DROP DATABASE IF EXISTS `+controlName+` WITH (FORCE)`)
	requireOK(t, err)

	for _, content := range []bool{false, true} {
		name := "metadata"
		if content {
			name = "content"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			pool, paths := openDB(t, "r3i4_legacy_"+name+"_"+nonce)
			requireOK(t, migrations.ApplyR3I3Fixture(ctx, pool, paths, content))
			_, err := pool.Exec(ctx, pgcollab.Schema)
			requireOK(t, err)
			_, err = pool.Exec(ctx, `INSERT INTO oxi_go.schema_migrations(version,fingerprint) VALUES ($1,$2)`, 9, legacyDigest)
			requireOK(t, err)
			_, err = pool.Exec(ctx, `UPDATE oxi_go.installation SET version=9 WHERE singleton`)
			requireOK(t, err)
			before := readRows(t, pool)
			if err := migrations.Ready(ctx, pool, paths); !errors.Is(err, migrations.ErrCatalog) {
				t.Fatalf("sparse revision 9 admitted as ready: %v", err)
			}

			requireOK(t, migrations.Apply(ctx, pool, paths))
			requireOK(t, migrations.Ready(ctx, pool, paths))
			if content {
				requireOK(t, migrations.ReadyWithContent(ctx, pool, paths))
			} else if err := migrations.ReadyWithContent(ctx, pool, paths); !errors.Is(err, migrations.ErrCatalog) {
				t.Fatalf("metadata-only legacy upgrade admitted as content-ready: %v", err)
			}

			after := readRows(t, pool)
			want := []int{1, 2, 3, 4, 6, 7, 8, 9, 10, 11, 12, 13}
			if content {
				want = []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13}
			}
			if len(after) != len(want) {
				t.Fatalf("upgraded ledger rows = %v, want %v", after, want)
			}
			afterByVersion := make(map[int]ledgerRow)
			for i, row := range after {
				if row.version != want[i] {
					t.Fatalf("upgraded ledger versions = %v, want %v", after, want)
				}
				afterByVersion[row.version] = row
			}
			for _, old := range before {
				got, ok := afterByVersion[old.version]
				if !ok || got.fingerprint != old.fingerprint || !got.appliedAt.Equal(old.appliedAt) {
					t.Fatalf("upgrade changed historical row %d", old.version)
				}
			}
			for _, version := range []int{6, 7, 8, 10, 11, 12, 13} {
				if afterByVersion[version].fingerprint != controlLedger[version] {
					t.Fatalf("backfilled row %d does not match the joined lane fingerprint", version)
				}
			}
		})
	}

	t.Run("arbitrary_partial_rejected", func(t *testing.T) {
		ctx := t.Context()
		pool, paths := openDB(t, "r3i4_legacy_partial_"+nonce)
		requireOK(t, migrations.ApplyR3I3Fixture(ctx, pool, paths, false))
		_, err := pool.Exec(ctx, pgcollab.Schema)
		requireOK(t, err)
		_, err = pool.Exec(ctx, `INSERT INTO oxi_go.schema_migrations(version,fingerprint) VALUES ($1,$2),($3,$4)`, 7, controlLedger[7], 9, legacyDigest)
		requireOK(t, err)
		_, err = pool.Exec(ctx, `UPDATE oxi_go.installation SET version=9 WHERE singleton`)
		requireOK(t, err)
		before := readRows(t, pool)
		if err := migrations.Apply(ctx, pool, paths); !errors.Is(err, migrations.ErrCatalog) {
			t.Fatalf("arbitrary sparse revision 9 admitted: %v", err)
		}
		after := readRows(t, pool)
		if len(after) != len(before) {
			t.Fatalf("rejected upgrade mutated the ledger: %v -> %v", before, after)
		}
		for i := range before {
			if before[i] != after[i] {
				t.Fatalf("rejected upgrade changed row %d", before[i].version)
			}
		}
	})
}

// TestPoliciesLedger pins revision 12, the drive policy control plane. It
// upgrades the revision 11 catalog without touching rows 1-11, seeds both
// default kinds, records a pre-revision column decision as an override, is
// repeatable, and rolls back a failed upgrade whole.
func TestPoliciesLedger(t *testing.T) {
	dsn := os.Getenv("OXICLOUD_R3I1_MIGRATION_PG")
	if dsn == "" {
		t.Skip("set OXICLOUD_R3I1_MIGRATION_PG to the isolated loopback fixture")
	}
	base, err := url.Parse(dsn)
	requireOK(t, err)
	if base.Hostname() != "127.0.0.1" || base.Path != "/postgres" {
		t.Fatal("expected isolated PostgreSQL loopback maintenance database")
	}
	admin, err := pgxpool.New(t.Context(), dsn)
	requireOK(t, err)
	defer admin.Close()

	open := func(t *testing.T, name string) *pgxpool.Pool {
		t.Helper()
		ctx := t.Context()
		name = "r3i5_" + name + "_" + strconv.Itoa(os.Getpid())
		_, err := admin.Exec(ctx, `DROP DATABASE IF EXISTS `+name+` WITH (FORCE)`)
		requireOK(t, err)
		_, err = admin.Exec(ctx, `CREATE DATABASE `+name)
		requireOK(t, err)
		endpoint := *base
		endpoint.Path = "/" + name
		pool, err := pgxpool.New(ctx, endpoint.String())
		requireOK(t, err)
		t.Cleanup(func() {
			pool.Close()
			_, _ = admin.Exec(context.Background(), `DROP DATABASE IF EXISTS `+name+` WITH (FORCE)`)
		})
		return pool
	}
	// The applied_at epoch travels with each fingerprint, so a repeated
	// Apply is caught re-stamping a row it should have left alone.
	ledger := func(t *testing.T, pool *pgxpool.Pool) map[int]string {
		t.Helper()
		rows, err := pool.Query(t.Context(), `SELECT version,fingerprint||'@'||extract(epoch from applied_at)::text FROM oxi_go.schema_migrations`)
		requireOK(t, err)
		defer rows.Close()
		out := make(map[int]string)
		for rows.Next() {
			var version int
			var row string
			requireOK(t, rows.Scan(&version, &row))
			out[version] = row
		}
		requireOK(t, rows.Err())
		return out
	}
	unchanged := func(t *testing.T, before, after map[int]string) {
		t.Helper()
		for version, row := range before {
			if after[version] != row {
				t.Fatalf("upgrade changed ledger row %d", version)
			}
		}
	}
	// The default table is left out on purpose: a collision fixture of the
	// same name is what the rollback case plants before the retry.
	policiesObjects := `(SELECT count(*)=2 FROM information_schema.columns
	    WHERE table_schema='oxi_go' AND table_name='drives' AND column_name IN ('policy_overrides','policy_effective'))
	  AND to_regprocedure('oxi_go.derive_drive_policy()') IS NOT NULL
	  AND to_regprocedure('oxi_go.apply_drive_policy_defaults()') IS NOT NULL
	  AND to_regclass('oxi_go.oxi_grant_granter') IS NOT NULL`
	policiesSchemaPresent := policiesObjects + ` AND to_regclass('oxi_go.drive_policy_defaults') IS NOT NULL`

	for _, content := range []bool{false, true} {
		name := "metadata"
		if content {
			name = "content"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			pool := open(t, name)
			paths := migrations.Paths{Objects: t.TempDir(), Staging: t.TempDir(), Archives: t.TempDir()}
			requireOK(t, migrations.ApplyDPoPFixture(ctx, pool, paths, content))
			before := ledger(t, pool)
			want := []int{1, 2, 3, 4, 6, 7, 8, 9, 10, 11}
			if content {
				want = []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11}
			}
			if len(before) != len(want) {
				t.Fatalf("revision 11 ledger has %d rows, want %d", len(before), len(want))
			}
			for _, version := range want {
				if _, ok := before[version]; !ok {
					t.Fatalf("revision 11 ledger lacks row %d", version)
				}
			}
			if !errors.Is(migrations.Ready(ctx, pool, paths), migrations.ErrCatalog) {
				t.Fatal("revision 11 catalog admitted as ready")
			}
			exec := func(query string, args ...any) {
				t.Helper()
				_, err := pool.Exec(ctx, query, args...)
				requireOK(t, err)
			}
			// One drive with a column decision taken before the bag existed,
			// and one that took none.
			owner, err := core.Store{Pool: pool}.Setup(ctx, "policies-owner", "policies-owner@example.test", core.HashPassword("policies-passphrase", nil))
			requireOK(t, err)
			exec(`UPDATE oxi_go.drives SET forbid_public_links=true,writable=false WHERE default_for=$1`, owner.ID)
			// The root FK is deferred, so a drive and its root share a transaction.
			insertDrive := func(name string) string {
				t.Helper()
				id, root := core.NewID(), core.NewID()
				requireOK(t, pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
					if _, err := tx.Exec(ctx, `INSERT INTO oxi_go.drives(id,root_id,name,kind) VALUES($1,$2,$3,'shared')`, id, root, name); err != nil {
						return err
					}
					_, err := tx.Exec(ctx, `INSERT INTO oxi_go.nodes(id,drive_id,kind,name,owner_id) VALUES($1,$2,'folder',$3,$4)`, root, id, name, owner.ID)
					return err
				}))
				return id
			}
			shared := insertDrive("Policies")
			exec(`INSERT INTO oxi_go.drive_quota(id) VALUES($1)`, shared)

			requireOK(t, migrations.Apply(ctx, pool, paths))
			requireOK(t, migrations.Ready(ctx, pool, paths))
			if content {
				requireOK(t, migrations.ReadyWithContent(ctx, pool, paths))
			} else if !errors.Is(migrations.ReadyWithContent(ctx, pool, paths), migrations.ErrCatalog) {
				t.Fatal("metadata upgrade admitted as content-ready")
			}
			after := ledger(t, pool)
			unchanged(t, before, after)
			// Revision 13 follows 12 in the same Apply.
			if len(after) != len(before)+2 {
				t.Fatalf("upgrade wrote %d ledger rows, want the policy and enterprise rows", len(after)-len(before))
			}
			var seeded bool
			requireOK(t, pool.QueryRow(ctx, `SELECT count(*)=2 AND bool_and(policies='{}'::jsonb) FROM oxi_go.drive_policy_defaults`).Scan(&seeded))
			if !seeded {
				t.Fatal("upgrade did not seed both default kinds")
			}
			var personal, fresh string
			requireOK(t, pool.QueryRow(ctx, `SELECT policy_overrides::text||'|'||policy_effective::text FROM oxi_go.drives WHERE default_for=$1`, owner.ID).Scan(&personal))
			requireOK(t, pool.QueryRow(ctx, `SELECT policy_overrides::text||'|'||policy_effective::text FROM oxi_go.drives WHERE id=$1`, shared).Scan(&fresh))
			if personal != `{"read_only": true, "forbid_public_links": true}|{"read_only": true, "forbid_public_links": true, "require_public_link_password": false}` ||
				fresh != `{}|{"read_only": false, "forbid_public_links": false, "require_public_link_password": false}` {
				t.Fatalf("backfill personal=%s fresh=%s", personal, fresh)
			}
			requireOK(t, migrations.Apply(ctx, pool, paths))
			requireOK(t, migrations.Ready(ctx, pool, paths))
			unchanged(t, after, ledger(t, pool))

			// Columns follow the bag: a drive that overrides a knob keeps its
			// value through a default change, one that does not follows it.
			exec(`UPDATE oxi_go.drive_policy_defaults SET policies='{"forbid_public_links":true,"max_public_link_days":3}'::jsonb`)
			var personalFollowed, sharedFollowed bool
			requireOK(t, pool.QueryRow(ctx, `SELECT max_public_link_days=3 AND NOT writable FROM oxi_go.drives WHERE default_for=$1`, owner.ID).Scan(&personalFollowed))
			requireOK(t, pool.QueryRow(ctx, `SELECT forbid_public_links AND max_public_link_days=3 AND policy_overrides='{}'::jsonb FROM oxi_go.drives WHERE id=$1`, shared).Scan(&sharedFollowed))
			if !personalFollowed || !sharedFollowed {
				t.Fatalf("drives did not follow the new default: personal=%v shared=%v", personalFollowed, sharedFollowed)
			}
			born := insertDrive("Born later")
			requireOK(t, pool.QueryRow(ctx, `SELECT forbid_public_links AND max_public_link_days=3 FROM oxi_go.drives WHERE id=$1`, born).Scan(&sharedFollowed))
			if !sharedFollowed {
				t.Fatal("a drive created after a default change did not inherit it")
			}
			exec(`UPDATE oxi_go.drive_policy_defaults SET policies='{}'::jsonb`)
			requireOK(t, pool.QueryRow(ctx, `SELECT NOT forbid_public_links AND max_public_link_days IS NULL FROM oxi_go.drives WHERE id=$1`, born).Scan(&sharedFollowed))
			// The personal drive's override outlives the default it matched,
			// while the knob it never decided returns to the new default.
			requireOK(t, pool.QueryRow(ctx, `SELECT forbid_public_links AND max_public_link_days IS NULL AND NOT writable FROM oxi_go.drives WHERE default_for=$1`, owner.ID).Scan(&personalFollowed))
			if !sharedFollowed || !personalFollowed {
				t.Fatalf("default reset: inheriting drive followed=%v, overriding drive kept=%v", sharedFollowed, personalFollowed)
			}
		})
	}

	t.Run("rollback", func(t *testing.T) {
		ctx := t.Context()
		pool := open(t, "rollback")
		paths := migrations.Paths{Objects: t.TempDir(), Staging: t.TempDir(), Archives: t.TempDir()}
		requireOK(t, migrations.ApplyDPoPFixture(ctx, pool, paths, false))
		before := ledger(t, pool)
		_, err := pool.Exec(ctx, `CREATE TABLE oxi_go.drive_policy_defaults(collision boolean)`)
		requireOK(t, err)
		if err := migrations.Apply(ctx, pool, paths); err == nil || !strings.Contains(err.Error(), "drive policies schema upgrade step 1") {
			t.Fatalf("expected drive policies DDL collision, got %v", err)
		}
		var version int
		var rolledBack bool
		requireOK(t, pool.QueryRow(ctx, `SELECT version,NOT (`+policiesObjects+`) FROM oxi_go.installation`).Scan(&version, &rolledBack))
		if version != 11 || !rolledBack {
			t.Fatalf("failed upgrade left version=%d partial DDL or ledger", version)
		}
		unchanged(t, before, ledger(t, pool))
		_, err = pool.Exec(ctx, `ALTER TABLE oxi_go.drive_policy_defaults RENAME TO failed_policies_fixture`)
		requireOK(t, err)
		requireOK(t, migrations.Apply(ctx, pool, paths))
		requireOK(t, migrations.Ready(ctx, pool, paths))
		var installed, seeded bool
		requireOK(t, pool.QueryRow(ctx, `SELECT `+policiesSchemaPresent).Scan(&installed))
		requireOK(t, pool.QueryRow(ctx, `SELECT count(*)=2 AND bool_and(policies='{}'::jsonb) FROM oxi_go.drive_policy_defaults`).Scan(&seeded))
		after := ledger(t, pool)
		unchanged(t, before, after)
		if !installed || !seeded || len(after) != len(before)+2 {
			t.Fatalf("retry after collision: schema installed=%v seeded=%v, ledger rows %d", installed, seeded, len(after))
		}
	})
}

// TestEnterpriseLedger pins revision 13, the offboarding asset handoff. It
// upgrades the revision 12 catalog without touching rows 1-12, installs the
// handoff record table and the public-link mode with its default, is
// repeatable, and rolls back a failed upgrade whole.
func TestEnterpriseLedger(t *testing.T) {
	dsn := os.Getenv("OXICLOUD_R3I1_MIGRATION_PG")
	if dsn == "" {
		t.Skip("set OXICLOUD_R3I1_MIGRATION_PG to the isolated loopback fixture")
	}
	base, err := url.Parse(dsn)
	requireOK(t, err)
	if base.Hostname() != "127.0.0.1" || base.Path != "/postgres" {
		t.Fatal("expected isolated PostgreSQL loopback maintenance database")
	}
	admin, err := pgxpool.New(t.Context(), dsn)
	requireOK(t, err)
	defer admin.Close()

	open := func(t *testing.T, name string) *pgxpool.Pool {
		t.Helper()
		ctx := t.Context()
		name = "r3i6_" + name + "_" + strconv.Itoa(os.Getpid())
		_, err := admin.Exec(ctx, `DROP DATABASE IF EXISTS `+name+` WITH (FORCE)`)
		requireOK(t, err)
		_, err = admin.Exec(ctx, `CREATE DATABASE `+name)
		requireOK(t, err)
		endpoint := *base
		endpoint.Path = "/" + name
		pool, err := pgxpool.New(ctx, endpoint.String())
		requireOK(t, err)
		t.Cleanup(func() {
			pool.Close()
			_, _ = admin.Exec(context.Background(), `DROP DATABASE IF EXISTS `+name+` WITH (FORCE)`)
		})
		return pool
	}
	// The applied_at epoch travels with each fingerprint, so a repeated
	// Apply is caught re-stamping a row it should have left alone.
	ledger := func(t *testing.T, pool *pgxpool.Pool) map[int]string {
		t.Helper()
		rows, err := pool.Query(t.Context(), `SELECT version,fingerprint||'@'||extract(epoch from applied_at)::text FROM oxi_go.schema_migrations`)
		requireOK(t, err)
		defer rows.Close()
		out := make(map[int]string)
		for rows.Next() {
			var version int
			var row string
			requireOK(t, rows.Scan(&version, &row))
			out[version] = row
		}
		requireOK(t, rows.Err())
		return out
	}
	unchanged := func(t *testing.T, before, after map[int]string) {
		t.Helper()
		for version, row := range before {
			if after[version] != row {
				t.Fatalf("upgrade changed ledger row %d", version)
			}
		}
	}
	// The record table is left out on purpose: a collision fixture of the
	// same name is what the rollback case plants before the retry.
	handoffObjects := `(SELECT count(*)=6 FROM information_schema.columns
 	    WHERE table_schema='oxi_go' AND table_name='asset_handoffs'
 	      AND column_name IN ('idempotency_key','source_user_id','target_user_id','handoff_folder_id','status','cursor'))
 	  AND to_regclass('oxi_go.oxi_node_drive') IS NOT NULL`
	handoffSchemaPresent := handoffObjects + ` AND to_regclass('oxi_go.asset_handoffs') IS NOT NULL
 	  AND EXISTS (SELECT FROM information_schema.columns WHERE table_schema='oxi_go' AND table_name='public_links'
 	    AND column_name='mode' AND column_default='''download''::text')`
	refused := func(t *testing.T, err error, code string) {
		t.Helper()
		var pg *pgconn.PgError
		if !errors.As(err, &pg) || pg.Code != code {
			t.Fatalf("expected SQLSTATE %s, got %v", code, err)
		}
	}

	for _, content := range []bool{false, true} {
		name := "metadata"
		if content {
			name = "content"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			pool := open(t, name)
			paths := migrations.Paths{Objects: t.TempDir(), Staging: t.TempDir(), Archives: t.TempDir()}
			requireOK(t, migrations.ApplyPoliciesFixture(ctx, pool, paths, content))
			before := ledger(t, pool)
			want := []int{1, 2, 3, 4, 6, 7, 8, 9, 10, 11, 12}
			if content {
				want = []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12}
			}
			if len(before) != len(want) {
				t.Fatalf("revision 12 ledger has %d rows, want %d", len(before), len(want))
			}
			for _, version := range want {
				if _, ok := before[version]; !ok {
					t.Fatalf("revision 12 ledger lacks row %d", version)
				}
			}
			if !errors.Is(migrations.Ready(ctx, pool, paths), migrations.ErrCatalog) {
				t.Fatal("revision 12 catalog admitted as ready")
			}
			exec := func(query string, args ...any) {
				t.Helper()
				_, err := pool.Exec(ctx, query, args...)
				requireOK(t, err)
			}
			owner, err := core.Store{Pool: pool}.Setup(ctx, "enterprise-owner", "enterprise-owner@example.test", core.HashPassword("enterprise-passphrase", nil))
			requireOK(t, err)
			// A link published before the revision must read as a download
			// link afterwards, and the mode must stay a two-valued enum.
			link := core.NewID()
			exec(`INSERT INTO oxi_go.public_links(id,token,item_id,item_type,drive_id,creator_id) VALUES($1,'enterprise-fixture-token',$2,'file',$3,$4)`,
				link, core.NewID(), core.NewID(), owner.ID)

			requireOK(t, migrations.Apply(ctx, pool, paths))
			requireOK(t, migrations.Ready(ctx, pool, paths))
			if content {
				requireOK(t, migrations.ReadyWithContent(ctx, pool, paths))
			} else if !errors.Is(migrations.ReadyWithContent(ctx, pool, paths), migrations.ErrCatalog) {
				t.Fatal("metadata upgrade admitted as content-ready")
			}
			after := ledger(t, pool)
			unchanged(t, before, after)
			if len(after) != len(before)+1 {
				t.Fatalf("upgrade wrote %d ledger rows, want exactly one", len(after)-len(before))
			}
			var mode string
			requireOK(t, pool.QueryRow(ctx, `SELECT mode FROM oxi_go.public_links WHERE id=$1`, link).Scan(&mode))
			if mode != "download" {
				t.Fatalf("a pre-revision link reads as %q, want download", mode)
			}
			_, err = pool.Exec(ctx, `UPDATE oxi_go.public_links SET mode='sync' WHERE id=$1`, link)
			refused(t, err, "23514")

			// The record table refuses a reused key and a self-handoff, and
			// the key column cannot be blank.
			member := core.NewID()
			exec(`INSERT INTO oxi_go.users(id,username,email,password,role) VALUES($1,'enterprise-member','enterprise-member@example.test',$2,'user')`,
				member, core.HashPassword("enterprise-passphrase", nil))
			exec(`INSERT INTO oxi_go.asset_handoffs(id,idempotency_key,source_user_id,target_user_id,status,created_by) VALUES($1,'enterprise-key',$2,$3,'completed',$4)`,
				core.NewID(), owner.ID, member, owner.ID)
			_, err = pool.Exec(ctx, `INSERT INTO oxi_go.asset_handoffs(id,idempotency_key,source_user_id,target_user_id,status,created_by) VALUES($1,'enterprise-key',$2,$3,'completed',$4)`,
				core.NewID(), member, owner.ID, owner.ID)
			refused(t, err, "23505")
			_, err = pool.Exec(ctx, `INSERT INTO oxi_go.asset_handoffs(id,idempotency_key,source_user_id,target_user_id,status,created_by) VALUES($1,'enterprise-self',$2,$2,'completed',$2)`,
				core.NewID(), owner.ID)
			refused(t, err, "23514")
			_, err = pool.Exec(ctx, `INSERT INTO oxi_go.asset_handoffs(id,idempotency_key,source_user_id,target_user_id,status,created_by) VALUES($1,'   ',$2,$3,'completed',$4)`,
				core.NewID(), owner.ID, member, owner.ID)
			refused(t, err, "23514")
			requireOK(t, migrations.Apply(ctx, pool, paths))
			requireOK(t, migrations.Ready(ctx, pool, paths))
			unchanged(t, after, ledger(t, pool))
		})
	}

	t.Run("rollback", func(t *testing.T) {
		ctx := t.Context()
		pool := open(t, "rollback")
		paths := migrations.Paths{Objects: t.TempDir(), Staging: t.TempDir(), Archives: t.TempDir()}
		requireOK(t, migrations.ApplyPoliciesFixture(ctx, pool, paths, false))
		before := ledger(t, pool)
		_, err := pool.Exec(ctx, `CREATE TABLE oxi_go.asset_handoffs(collision boolean)`)
		requireOK(t, err)
		if err := migrations.Apply(ctx, pool, paths); err == nil || !strings.Contains(err.Error(), "enterprise asset handoff schema upgrade step 1") {
			t.Fatalf("expected enterprise handoff DDL collision, got %v", err)
		}
		var version int
		var rolledBack bool
		requireOK(t, pool.QueryRow(ctx, `SELECT version,NOT (`+handoffObjects+`) FROM oxi_go.installation`).Scan(&version, &rolledBack))
		if version != 12 || !rolledBack {
			t.Fatalf("failed upgrade left version=%d partial DDL or ledger", version)
		}
		unchanged(t, before, ledger(t, pool))
		_, err = pool.Exec(ctx, `ALTER TABLE oxi_go.asset_handoffs RENAME TO failed_handoff_fixture`)
		requireOK(t, err)
		requireOK(t, migrations.Apply(ctx, pool, paths))
		requireOK(t, migrations.Ready(ctx, pool, paths))
		var installed bool
		requireOK(t, pool.QueryRow(ctx, `SELECT `+handoffSchemaPresent).Scan(&installed))
		after := ledger(t, pool)
		unchanged(t, before, after)
		if !installed || len(after) != len(before)+1 {
			t.Fatalf("retry after collision: schema installed=%v, ledger rows %d", installed, len(after))
		}
	})
}

func requireOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
