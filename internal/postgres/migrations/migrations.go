package migrations

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	pgcollab "github.com/AtalayaLabs/OxiCloud/internal/postgres/collab"
	pgdownload "github.com/AtalayaLabs/OxiCloud/internal/postgres/download"
	pgfileops "github.com/AtalayaLabs/OxiCloud/internal/postgres/fileops"
	pghistory "github.com/AtalayaLabs/OxiCloud/internal/postgres/history"
	pgidentity "github.com/AtalayaLabs/OxiCloud/internal/postgres/identity"
	pgdpop "github.com/AtalayaLabs/OxiCloud/internal/postgres/identity/dpop"
	pgopaque "github.com/AtalayaLabs/OxiCloud/internal/postgres/identity/opaque"
	pgproviders "github.com/AtalayaLabs/OxiCloud/internal/postgres/identity/providers"
	pglibrary "github.com/AtalayaLabs/OxiCloud/internal/postgres/library"
	pgmedia "github.com/AtalayaLabs/OxiCloud/internal/postgres/media"
	pgnotifications "github.com/AtalayaLabs/OxiCloud/internal/postgres/notifications"
	pgoperations "github.com/AtalayaLabs/OxiCloud/internal/postgres/operations"
	pgadmin "github.com/AtalayaLabs/OxiCloud/internal/postgres/operationsadmin"
	pgsharing "github.com/AtalayaLabs/OxiCloud/internal/postgres/sharing"
	pgteam "github.com/AtalayaLabs/OxiCloud/internal/postgres/team"
	pgupload "github.com/AtalayaLabs/OxiCloud/internal/postgres/upload"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed core.sql
var schema string

const (
	r2Version              = 1
	r3i1Version            = 2
	r3i2Version            = 3
	libraryVersion         = 4
	contentVersion         = 5
	sharingVersion         = 6
	providerVersion        = 7
	operationsAdminVersion = 8
	// collabVersion is an independent, always-installed layer recorded in the
	// same ledger but outside the optional content axis. It follows the joined
	// sharing (6), provider (7) and operations (8) lanes, so a database at this
	// revision may still have or lack the optional version-5 content schema.
	//
	// Collaboration was never published on its own, so branch-only databases
	// that recorded it as revision 6 were disposable synthetic witnesses: do
	// not add an alias, placeholder rows 6-8 or a rewrite path for a live v6
	// database.
	collabVersion = 9
	// OPAQUE and DPoP continue the same ledger after the collaboration lane so
	// the joined catalog is contiguous at its published revisions.
	opaqueSchemaVersion = 10
	dpopSchemaVersion   = 11
	// Drive policies continue the ledger after DPoP. Appended as independent
	// DDL so the fingerprints of revisions 1-11 stay as recorded.
	policiesSchemaVersion = 12
	// The enterprise offboarding layer continues the ledger after drive
	// policies, again as independent DDL so the fingerprints of revisions
	// 1-12 stay as recorded.
	enterpriseSchemaVersion = 13
	schemaVersion           = enterpriseSchemaVersion
)

const ledger = `CREATE TABLE oxi_go.schema_migrations (
  version integer PRIMARY KEY,
  fingerprint text NOT NULL CHECK (length(fingerprint)=64),
  applied_at timestamptz NOT NULL DEFAULT transaction_timestamp()
)`

var baseDDL = []string{schema, pgupload.SchemaSQL, pgdownload.Schema}
var upgradeDDL = []string{pgteam.SchemaSQL, pghistory.Schema, pgidentity.SchemaSQL, pgoperations.Schema, ledger}

var browserDDL = []string{pgfileops.Schema, pgnotifications.SchemaSQL, pgidentity.LifecycleSchemaSQL,
	`ALTER TABLE oxi_go.users ALTER COLUMN username DROP NOT NULL`}

var libraryDDL = []string{pglibrary.Schema, pgmedia.Schema}
var contentDDL = []string{pglibrary.ContentSchema}
var collabDDL = []string{pgcollab.Schema}

var sharingDDL = []string{pgsharing.Schema, `CREATE TABLE oxi_go.private_download_intents (
 id uuid PRIMARY KEY,
 user_id uuid NOT NULL REFERENCES oxi_go.users(id) ON DELETE CASCADE,
 session_id uuid NOT NULL REFERENCES oxi_go.sessions(id) ON DELETE CASCADE,
 replay_key uuid NOT NULL,
 file_id uuid, version_id uuid, archive_id uuid, archive_digest bytea,
 expires_at timestamptz NOT NULL,
 UNIQUE (session_id,replay_key),
 CHECK ((file_id IS NOT NULL AND version_id IS NOT NULL AND archive_id IS NULL AND archive_digest IS NULL)
  OR (file_id IS NULL AND version_id IS NULL AND archive_id IS NOT NULL AND octet_length(archive_digest)=32))
);
CREATE INDEX private_download_intents_expiry ON oxi_go.private_download_intents(expires_at)`}
var opaqueDDL = []string{pgopaque.SchemaSQL}
var dpopDDL = []string{pgdpop.SchemaSQL}
var policiesDDL = []string{pgteam.PoliciesSchemaSQL}
var enterpriseDDL = []string{pgteam.HandoffSchemaSQL}

var providerDDL = []string{pgproviders.SchemaSQL, `CREATE TABLE oxi_go.browser_oidc_settings (
 singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
 issuer text NOT NULL,
 enabled boolean NOT NULL,
 settings bytea NOT NULL
)`}

var upgrades = []struct {
	version int
	ddl     []string
	name    string
}{
	{r3i2Version, browserDDL, "Go browser schema upgrade"},
	{libraryVersion, libraryDDL, "Go library and media schema upgrade"},
	{contentVersion, contentDDL, "Go content search schema upgrade"},
	{sharingVersion, sharingDDL, "Go public sharing schema upgrade"},
	{providerVersion, providerDDL, "Go browser provider schema upgrade"},
	{operationsAdminVersion, []string{pgadmin.Schema, pgoperations.AdminSchema}, "Go operations administration schema upgrade"},
	{collabVersion, collabDDL, "Go collaboration schema upgrade"},
	{opaqueSchemaVersion, opaqueDDL, "Go OPAQUE identity schema upgrade"},
	{dpopSchemaVersion, dpopDDL, "Go DPoP identity schema upgrade"},
	{policiesSchemaVersion, policiesDDL, "Go drive policies schema upgrade"},
	{enterpriseSchemaVersion, enterpriseDDL, "Go enterprise asset handoff schema upgrade"},
}

func fingerprint(ddl []string) string {
	normalized := strings.ReplaceAll(strings.Join(ddl, "\x00"), "\r\n", "\n")
	digest := sha256.Sum256([]byte(normalized))
	return hex.EncodeToString(digest[:])
}

type Paths struct{ Objects, Staging, Archives string }

var ErrCatalog = errors.New("database must be dedicated to Go and have the supported schema version")
var ErrPaths = errors.New("database is bound to different object, staging or archive directories")

func inspect(ctx context.Context, tx pgx.Tx) (legacy, installed, populated bool, err error) {
	err = tx.QueryRow(ctx, `
 SELECT EXISTS (SELECT FROM pg_namespace WHERE nspname IN ('auth','storage'))
     OR EXISTS (SELECT FROM pg_class WHERE relname='_sqlx_migrations'),
     EXISTS (SELECT FROM pg_namespace WHERE nspname='oxi_go'),
     EXISTS (SELECT FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
             WHERE n.nspname NOT IN ('pg_catalog','information_schema')
             AND n.nspname NOT LIKE 'pg_toast%' AND n.nspname NOT LIKE 'pg_temp_%')
     OR EXISTS (SELECT FROM pg_namespace WHERE nspname NOT IN ('pg_catalog','information_schema','public')
             AND nspname NOT LIKE 'pg_toast%' AND nspname NOT LIKE 'pg_temp_%')`).Scan(&legacy, &installed, &populated)
	return
}

func Apply(ctx context.Context, pool *pgxpool.Pool, paths Paths) error {
	return apply(ctx, pool, paths, schemaVersion, false)
}

func ApplyWithContent(ctx context.Context, pool *pgxpool.Pool, paths Paths) error {
	return apply(ctx, pool, paths, schemaVersion, true)
}

// ApplyR2Fixture installs the frozen base for compatibility and upgrade tests.
func ApplyR2Fixture(ctx context.Context, pool *pgxpool.Pool, paths Paths) error {
	return apply(ctx, pool, paths, r2Version, false)
}

// ApplyR3I1Fixture preserves the exact input catalog for isolated lane tests.
func ApplyR3I1Fixture(ctx context.Context, pool *pgxpool.Pool, paths Paths) error {
	return apply(ctx, pool, paths, r3i1Version, false)
}

// ApplyR3I2Fixture installs the previous browser catalog for upgrade tests.
func ApplyR3I2Fixture(ctx context.Context, pool *pgxpool.Pool, paths Paths) error {
	return apply(ctx, pool, paths, r3i2Version, false)
}

// ApplyR3I3Fixture installs the frozen catalog before browser sharing and providers.
func ApplyR3I3Fixture(ctx context.Context, pool *pgxpool.Pool, paths Paths, content bool) error {
	if content {
		return apply(ctx, pool, paths, contentVersion, true)
	}
	return apply(ctx, pool, paths, libraryVersion, false)
}

// ApplyR3I3ContentFixture installs the content catalog before collaboration.
func ApplyR3I3ContentFixture(ctx context.Context, pool *pgxpool.Pool, paths Paths) error {
	return apply(ctx, pool, paths, contentVersion, true)
}

// ApplyDPoPFixture installs the revision 11 catalog, the last one without
// drive policies, for the upgrade tests of the policy control plane.
func ApplyDPoPFixture(ctx context.Context, pool *pgxpool.Pool, paths Paths, content bool) error {
	if content {
		return apply(ctx, pool, paths, dpopSchemaVersion, true)
	}
	return apply(ctx, pool, paths, dpopSchemaVersion, false)
}

// ApplyPoliciesFixture installs the revision 12 catalog, the last one without
// the offboarding handoff, for the upgrade tests of the enterprise layer.
func ApplyPoliciesFixture(ctx context.Context, pool *pgxpool.Pool, paths Paths, content bool) error {
	if content {
		return apply(ctx, pool, paths, policiesSchemaVersion, true)
	}
	return apply(ctx, pool, paths, policiesSchemaVersion, false)
}

func apply(ctx context.Context, pool *pgxpool.Pool, paths Paths, target int, content bool) error {
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(442179564247)"); err != nil {
			return err
		}
		legacy, installed, populated, err := inspect(ctx, tx)
		if err != nil {
			return err
		}
		if legacy || (!installed && populated) {
			return ErrCatalog
		}
		found := r2Version
		if installed {
			found, err = checkInstallation(ctx, tx, paths)
			if err != nil {
				return err
			}
		} else {
			for _, migration := range baseDDL {
				if _, err := tx.Exec(ctx, migration); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(ctx, `INSERT INTO oxi_go.installation(version,objects,staging,archives) VALUES ($1,$2,$3,$4)`, found, paths.Objects, paths.Staging, paths.Archives); err != nil {
				return err
			}
		}
		if found < r2Version || found > target {
			return ErrCatalog
		}
		if found == r2Version && target > r2Version {
			if err := applyDDL(ctx, tx, upgradeDDL, "Go schema upgrade"); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO oxi_go.schema_migrations(version,fingerprint) VALUES ($1,$2),($3,$4)`, r2Version, fingerprint(baseDDL), r3i1Version, fingerprint(upgradeDDL)); err != nil {
				return err
			}
			found = r3i1Version
		}
		if found >= r3i1Version {
			if err := verifyUpgradeLedger(ctx, tx, found); err != nil {
				return err
			}
		}
		if target > r2Version {
			present, _, err := readLedger(ctx, tx)
			if err != nil {
				return err
			}
			for _, migration := range upgrades {
				if target < migration.version || migration.version == contentVersion && !content {
					continue
				}
				if _, ok := present[migration.version]; ok {
					continue
				}
				if err := applyDDL(ctx, tx, migration.ddl, migration.name); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `INSERT INTO oxi_go.schema_migrations(version,fingerprint) VALUES ($1,$2)`, migration.version, fingerprint(migration.ddl)); err != nil {
					return err
				}
				present[migration.version] = fingerprint(migration.ddl)
				found = max(found, migration.version)
			}
		}
		if found >= r3i1Version {
			if err := verifyLedger(ctx, tx, found); err != nil {
				return err
			}
		}
		_, err = tx.Exec(ctx, `UPDATE oxi_go.installation SET version=$1 WHERE singleton AND version<>$1`, found)
		return err
	})
}

func checkInstallation(ctx context.Context, tx pgx.Tx, paths Paths) (int, error) {
	var found int
	var actual Paths
	if err := tx.QueryRow(ctx, `SELECT version,objects,staging,archives FROM oxi_go.installation WHERE singleton`).Scan(&found, &actual.Objects, &actual.Staging, &actual.Archives); err != nil {
		return 0, err
	}
	if paths != actual {
		return 0, ErrPaths
	}
	return found, nil
}

func applyDDL(ctx context.Context, tx pgx.Tx, statements []string, description string) error {
	for index, statement := range statements {
		if _, err := tx.Exec(ctx, statement); err != nil {
			return fmt.Errorf("%s step %d: %w", description, index+1, err)
		}
	}
	return nil
}

func hasMigration(ctx context.Context, tx pgx.Tx, version int) (bool, error) {
	var exists bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM oxi_go.schema_migrations WHERE version=$1)`, version).Scan(&exists)
	return exists, err
}

func expectedFingerprints() map[int]string {
	expected := map[int]string{
		r2Version:   fingerprint(baseDDL),
		r3i1Version: fingerprint(upgradeDDL),
	}
	for _, migration := range upgrades {
		expected[migration.version] = fingerprint(migration.ddl)
	}
	return expected
}

func readLedger(ctx context.Context, tx pgx.Tx) (map[int]string, int, error) {
	rows, err := tx.Query(ctx, `SELECT version,fingerprint FROM oxi_go.schema_migrations`)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	ledger := make(map[int]string)
	maxVersion := 0
	for rows.Next() {
		var version int
		var digest string
		if err := rows.Scan(&version, &digest); err != nil {
			return nil, 0, err
		}
		ledger[version] = digest
		if version > maxVersion {
			maxVersion = version
		}
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	return ledger, maxVersion, nil
}

func verifyFingerprints(ledger map[int]string) error {
	expected := expectedFingerprints()
	for version, digest := range ledger {
		want, ok := expected[version]
		if !ok || want != digest {
			return ErrCatalog
		}
	}
	return nil
}

func hasVersion(ledger map[int]string, version int) bool {
	_, ok := ledger[version]
	return ok
}

// verifyCompleteLedger accepts only the joined catalog shape: every version up
// to found is present except the optional content layer at 5, which is required
// only when found is exactly 5.
func verifyCompleteLedger(ledger map[int]string, maxVersion, found int) error {
	if maxVersion != found {
		return ErrCatalog
	}
	for version := r2Version; version <= found; version++ {
		if version == contentVersion {
			continue
		}
		if !hasVersion(ledger, version) {
			return ErrCatalog
		}
	}
	if found == contentVersion && !hasVersion(ledger, contentVersion) {
		return ErrCatalog
	}
	return nil
}

// verifyUpgradeLedger accepts the complete shape and, for the upgrade path
// only, the exact sparse collaboration shape produced before this join: rows
// 1-4 plus revision 9, with the optional content row 5. It never accepts an
// arbitrary partial set, so apply can safely backfill the missing 6-8 and
// 10-13 lane rows.
func verifyUpgradeLedger(ctx context.Context, tx pgx.Tx, found int) error {
	ledger, maxVersion, err := readLedger(ctx, tx)
	if err != nil {
		return err
	}
	if err := verifyFingerprints(ledger); err != nil {
		return err
	}
	if found == collabVersion && maxVersion == collabVersion &&
		hasVersion(ledger, r2Version) && hasVersion(ledger, r3i1Version) &&
		hasVersion(ledger, r3i2Version) && hasVersion(ledger, libraryVersion) &&
		hasVersion(ledger, collabVersion) {
		sparse := true
		for version := range ledger {
			switch version {
			case r2Version, r3i1Version, r3i2Version, libraryVersion, contentVersion, collabVersion:
			default:
				sparse = false
			}
		}
		if sparse {
			return nil
		}
	}
	return verifyCompleteLedger(ledger, maxVersion, found)
}

// verifyLedger validates the joined catalog. The content layer stays optional
// on that axis, so a complete database may legitimately skip the version-5 row.
func verifyLedger(ctx context.Context, tx pgx.Tx, found int) error {
	ledger, maxVersion, err := readLedger(ctx, tx)
	if err != nil {
		return err
	}
	if err := verifyFingerprints(ledger); err != nil {
		return err
	}
	return verifyCompleteLedger(ledger, maxVersion, found)
}

func Ready(ctx context.Context, pool *pgxpool.Pool, paths Paths) error {
	return ready(ctx, pool, paths, false)
}

func ReadyWithContent(ctx context.Context, pool *pgxpool.Pool, paths Paths) error {
	return ready(ctx, pool, paths, true)
}

func ready(ctx context.Context, pool *pgxpool.Pool, paths Paths, content bool) error {
	return pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
		legacy, installed, _, err := inspect(ctx, tx)
		if err != nil {
			return err
		}
		if legacy || !installed {
			return ErrCatalog
		}
		found, err := checkInstallation(ctx, tx, paths)
		if err != nil {
			return err
		}
		if found != schemaVersion {
			return ErrCatalog
		}
		if err := verifyLedger(ctx, tx, found); err != nil {
			return err
		}
		if content {
			present, err := hasMigration(ctx, tx, contentVersion)
			if err != nil {
				return err
			}
			if !present {
				return ErrCatalog
			}
		}
		return nil
	})
}
