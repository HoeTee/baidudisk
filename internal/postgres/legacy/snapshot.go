// Package legacy reads the pinned Rust PostgreSQL schema for the L0 probe.
package legacy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/legacy"
	"github.com/jackc/pgx/v5"
)

type Proof struct {
	Database  string `json:"database"`
	Role      string `json:"role"`
	Snapshot  string `json:"snapshot"`
	Isolation string `json:"isolation"`
	ReadOnly  bool   `json:"read_only"`
	Ledger    string `json:"ledger_sha256"`
	Rows      int    `json:"migration_count"`
}

type File struct {
	ID          string        `json:"id"`
	Name        string        `json:"name"`
	CreatedBy   *string       `json:"created_by"`
	UpdatedBy   *string       `json:"updated_by"`
	Folder      string        `json:"folder"`
	Parent      *string       `json:"parent"`
	Original    *string       `json:"original_folder"`
	Drive       string        `json:"drive"`
	DriveKind   string        `json:"drive_kind"`
	Root        string        `json:"root"`
	FolderPath  string        `json:"folder_path"`
	MIME        string        `json:"mime"`
	Trashed     bool          `json:"trashed"`
	ParentTrash bool          `json:"ancestor_trashed"`
	Layout      legacy.Layout `json:"layout"`
}

type Snapshot struct {
	tx    pgx.Tx
	Proof Proof
}

// Open rejects a writable login and an unexpected database or migration ledger.
func Open(ctx context.Context, dsn, snapshot, ledger string) (*Snapshot, func() error, error) {
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, nil, errors.New("invalid dedicated PostgreSQL DSN")
	}
	config.ConnectTimeout = 5 * time.Second
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return nil, nil, errors.New("connect to legacy PostgreSQL failed")
	}
	closeConn := func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return conn.Close(ctx)
	}
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, nil, errors.Join(err, closeConn())
	}
	closeSnapshot := func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return errors.Join(tx.Rollback(ctx), closeConn())
	}
	s := &Snapshot{tx: tx}
	if err := s.verify(ctx, snapshot, ledger); err != nil {
		return nil, nil, errors.Join(err, closeSnapshot())
	}
	return s, closeSnapshot, nil
}

func (s *Snapshot) verify(ctx context.Context, snapshot, ledger string) error {
	if _, err := s.tx.Exec(ctx, `SET LOCAL statement_timeout = '5s'`); err != nil {
		return err
	}
	var privileged bool
	p := &s.Proof
	err := s.tx.QueryRow(ctx, `
		SELECT current_database(), current_user, coalesce(shobj_description(d.oid, 'pg_database'), ''),
		       current_setting('transaction_isolation'), current_setting('transaction_read_only') = 'on',
		       r.rolsuper OR r.rolcreaterole OR r.rolcreatedb OR r.rolreplication OR r.rolbypassrls
		       OR r.oid = d.datdba OR current_user <> session_user
		       OR EXISTS (SELECT 1 FROM pg_auth_members WHERE member = r.oid)
		       OR has_database_privilege(current_database(), 'CREATE,TEMP')
		       OR EXISTS (SELECT 1 FROM pg_namespace n
		                  WHERE n.nspname !~ '^pg_' AND has_schema_privilege(n.oid, 'CREATE'))
		       OR EXISTS (
		           SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		           WHERE n.nspname NOT IN ('pg_catalog','information_schema') AND n.nspname !~ '^pg_'
		             AND c.relkind IN ('r','p','v','m','f')
		             AND (has_table_privilege(c.oid, 'INSERT,UPDATE,DELETE,TRUNCATE,TRIGGER')
                      OR has_any_column_privilege(c.oid, 'INSERT,UPDATE')))
		FROM pg_database d CROSS JOIN pg_roles r
		WHERE d.datname = current_database() AND r.rolname = current_user
	`).Scan(&p.Database, &p.Role, &p.Snapshot, &p.Isolation, &p.ReadOnly, &privileged)
	if err != nil {
		return err
	}
	if !p.ReadOnly || p.Isolation != "repeatable read" || privileged || snapshot == "" || p.Snapshot != snapshot {
		return errors.New("legacy PostgreSQL login or snapshot identity rejected")
	}
	rows, err := s.tx.Query(ctx, `SELECT version, checksum, success
		FROM public._sqlx_migrations ORDER BY version LIMIT 1025`)
	if err != nil {
		return err
	}
	defer rows.Close()
	hash := sha256.New()
	for rows.Next() {
		var version int64
		var checksum []byte
		var success bool
		if err := rows.Scan(&version, &checksum, &success); err != nil {
			return err
		}
		p.Rows++
		if !success || len(checksum) != 48 || p.Rows > 1024 {
			return fmt.Errorf("%w: invalid SQLx ledger", legacy.ErrIntegrity)
		}
		fmt.Fprintf(hash, "%d %x\n", version, checksum)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	p.Ledger = hex.EncodeToString(hash.Sum(nil))
	if p.Rows == 0 || p.Ledger != ledger {
		return fmt.Errorf("%w: SQLx ledger mismatch (%s)", legacy.ErrIntegrity, p.Ledger)
	}
	return nil
}

func (s *Snapshot) File(ctx context.Context, id string) (File, error) {
	var f File
	err := s.tx.QueryRow(ctx, `
		SELECT f.id::text, f.name, f.created_by::text, f.updated_by::text, p.id::text, p.parent_id::text,
		       f.original_folder_id::text, d.id::text, d.kind, d.root_folder_id::text,
		       p.path, f.mime_type, f.is_trashed, EXISTS (
		           SELECT 1 FROM storage.folders ancestor
		           WHERE ancestor.drive_id = p.drive_id AND ancestor.lpath @> p.lpath AND ancestor.is_trashed),
		       f.blob_hash, f.size
		FROM storage.files f LEFT JOIN storage.folders p ON p.id = f.folder_id AND p.drive_id = f.drive_id
		     LEFT JOIN storage.drives d ON d.id = f.drive_id
		WHERE f.id = $1::uuid
	`, id).Scan(&f.ID, &f.Name, &f.CreatedBy, &f.UpdatedBy, &f.Folder, &f.Parent, &f.Original,
		&f.Drive, &f.DriveKind, &f.Root, &f.FolderPath,
		&f.MIME, &f.Trashed, &f.ParentTrash, &f.Layout.Hash, &f.Layout.Size)
	if errors.Is(err, pgx.ErrNoRows) {
		return File{}, legacy.ErrMissing
	}
	return f, err
}

func (s *Snapshot) Resolve(ctx context.Context, l legacy.Layout) (legacy.Layout, error) {
	var total int64
	var count, hashCount, sizeCount int
	var hashes []string
	var sizes []int64
	err := s.tx.QueryRow(ctx, `
		SELECT total_size, chunk_count,
		       CASE WHEN cardinality(chunk_hashes) <= $2 AND coalesce(array_ndims(chunk_hashes), 1) = 1
		            THEN array_remove(chunk_hashes, NULL) END,
		       CASE WHEN cardinality(chunk_sizes) <= $2 AND coalesce(array_ndims(chunk_sizes), 1) = 1
		            THEN array_remove(chunk_sizes, NULL) END,
		       cardinality(chunk_hashes), cardinality(chunk_sizes)
		FROM storage.chunk_manifests WHERE file_hash = $1
	`, l.Hash, legacy.MaxPieces).Scan(&total, &count, &hashes, &sizes, &hashCount, &sizeCount)
	if errors.Is(err, pgx.ErrNoRows) {
		var blobSize int64
		err := s.tx.QueryRow(ctx, `SELECT size FROM storage.blobs WHERE hash = $1`, l.Hash).Scan(&blobSize)
		if errors.Is(err, pgx.ErrNoRows) {
			return l, fmt.Errorf("%w: no whole blob row for %s", legacy.ErrMissing, l.Hash)
		}
		if err != nil {
			return l, err
		}
		if blobSize != l.Size {
			return l, fmt.Errorf("%w: whole blob row size differs from file", legacy.ErrIntegrity)
		}
		return l, nil
	}
	if err != nil {
		return l, err
	}
	if hashes == nil || sizes == nil || total != l.Size ||
		count != hashCount || count != sizeCount || count != len(hashes) || count != len(sizes) {
		return l, fmt.Errorf("%w: inconsistent chunk manifest row", legacy.ErrIntegrity)
	}
	var matching int
	if err := s.tx.QueryRow(ctx, `SELECT count(*) FROM unnest($1::text[], $2::bigint[]) AS piece(hash, size)
		JOIN storage.blobs b ON b.hash = piece.hash AND b.size = piece.size
	`, hashes, sizes).Scan(&matching); err != nil {
		return l, err
	}
	if matching != count {
		return l, fmt.Errorf("%w: missing or mismatched chunk catalog row", legacy.ErrIntegrity)
	}
	l.Pieces = make([]legacy.Piece, count)
	for i := range count {
		l.Pieces[i] = legacy.Piece{Hash: hashes[i], Size: sizes[i]}
	}
	return l, nil
}
