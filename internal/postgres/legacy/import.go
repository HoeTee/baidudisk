package legacy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/legacy"
	"github.com/AtalayaLabs/OxiCloud/internal/objectstore"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ImportOptions binds the pinned object capture and the target store. Root is
// read-only; SpoolDir is private workspace disjoint from both trees.
type ImportOptions struct {
	Root     *os.Root
	SpoolDir string
	Keys     [][]byte
	Objects  *objectstore.Local
}

// MaxReportFiles caps the per-file list in the report; the counts always
// cover every file.
const MaxReportFiles = 1000

// ErrVerify marks a target row that differs from the legacy snapshot.
var ErrVerify = errors.New("imported catalog differs from the legacy snapshot")

// statementsPerFlush bounds the pipelined statements in flight at once.
const statementsPerFlush = 256

type FileReport struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Size      int64  `json:"size"`
	BLAKE3    string `json:"legacy_blake3"`
	SHA256    string `json:"sha256"`
	ObjectKey string `json:"object_key"`
	VersionID string `json:"version_id"`
}

type CredentialReport struct {
	UserID      string `json:"user_id"`
	Username    string `json:"username,omitempty"`
	Status      string `json:"status"`
	ForceChange bool   `json:"force_password_change"`
}

type QuotaReport struct {
	ID         string `json:"id"`
	Kind       string `json:"kind,omitempty"`
	LegacyUsed *int64 `json:"legacy_used_bytes,omitempty"`
	Used       int64  `json:"used"`
	Quota      int64  `json:"quota"`
}

// Report is the importer's stdout contract. It is emitted on success and on
// failure; a failure carries the reason in Errors.
type Report struct {
	Status        string             `json:"status"`
	Mode          string             `json:"mode"`
	StartedAt     time.Time          `json:"started_at"`
	DurationMS    int64              `json:"duration_ms"`
	Source        Proof              `json:"source"`
	SchemaVersion int                `json:"schema_version"`
	Counts        Counts             `json:"counts"`
	Credentials   []CredentialReport `json:"credentials"`
	Files         []FileReport       `json:"files"`
	FilesOmitted  int                `json:"files_omitted"`
	DriveQuotas   []QuotaReport      `json:"drive_quotas"`
	UserQuotas    []QuotaReport      `json:"user_quotas"`
	RevokedLinks  int                `json:"revoked_public_links"`
	Warnings      []string           `json:"warnings"`
	Errors        []string           `json:"errors"`
}

func newReport(mode string, proof Proof) *Report {
	started := time.Now()
	return &Report{Status: "ok", Mode: mode, StartedAt: started, Source: proof,
		Credentials: []CredentialReport{}, Files: []FileReport{}, DriveQuotas: []QuotaReport{},
		UserQuotas: []QuotaReport{}, Warnings: []string{}, Errors: []string{}}
}

func (r *Report) finish() *Report {
	r.DurationMS = time.Since(r.StartedAt).Milliseconds()
	return r
}

func (r *Report) fail(err error) (*Report, error) {
	r.Status = "failed"
	r.Errors = append(r.Errors, err.Error())
	return r.finish(), err
}

// Import copies the snapshot into the target database and object store in one
// target transaction. Nothing is committed unless the built-in verifier
// accepts every row afterwards, so a failed run leaves the catalog as it was.
func Import(ctx context.Context, target *pgxpool.Pool, snapshot *Snapshot, opts ImportOptions) (*Report, error) {
	report := newReport("import", snapshot.Proof)
	ex, err := snapshot.ExportSnapshot(ctx)
	if err != nil {
		return report.fail(err)
	}
	plan, err := BuildPlan(ex)
	if err != nil {
		return report.fail(err)
	}
	report.Warnings = append(report.Warnings, plan.Warnings...)
	tx, err := target.Begin(ctx)
	if err != nil {
		return report.fail(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SET CONSTRAINTS ALL DEFERRED`); err != nil {
		return report.fail(err)
	}
	if report.SchemaVersion, err = schemaVersion(ctx, tx); err != nil {
		return report.fail(err)
	}
	im := &Importer{ctx: ctx, tx: tx, opts: opts, plan: plan, report: report, batch: &pgx.Batch{},
		objects: map[string]string{}}
	if err := im.apply(); err != nil {
		return report.fail(err)
	}
	if err := Verify(ctx, tx, plan, opts, report); err != nil {
		return report.fail(err)
	}
	if report.Counts, err = census(ctx, tx); err != nil {
		return report.fail(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return report.fail(err)
	}
	return report.finish(), nil
}

// VerifyOnly re-runs the reconciliation against an already imported target
// without writing a row.
func VerifyOnly(ctx context.Context, target *pgxpool.Pool, snapshot *Snapshot, opts ImportOptions) (*Report, error) {
	report := newReport("verify", snapshot.Proof)
	ex, err := snapshot.ExportSnapshot(ctx)
	if err != nil {
		return report.fail(err)
	}
	plan, err := BuildPlan(ex)
	if err != nil {
		return report.fail(err)
	}
	report.Warnings = append(report.Warnings, plan.Warnings...)
	tx, err := target.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return report.fail(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if report.SchemaVersion, err = schemaVersion(ctx, tx); err != nil {
		return report.fail(err)
	}
	if err := Verify(ctx, tx, plan, opts, report); err != nil {
		return report.fail(err)
	}
	if report.Counts, err = census(ctx, tx); err != nil {
		return report.fail(err)
	}
	return report.finish(), nil
}

// Importer streams planned rows through one pipelined batch.
type Importer struct {
	ctx     context.Context
	tx      pgx.Tx
	opts    ImportOptions
	plan    *Plan
	report  *Report
	batch   *pgx.Batch
	objects map[string]string // object key -> verified plaintext SHA-256
}

func (im *Importer) exec(sql string, args ...any) error {
	im.batch.Queue(sql, args...)
	if im.batch.Len() >= statementsPerFlush {
		return im.flush()
	}
	return nil
}

// flush sends the queued statements and reads every result. The batch value
// stays alive for the results object, which reads it back, so each flush
// starts a fresh batch.
func (im *Importer) flush() error {
	if im.batch.Len() == 0 {
		return nil
	}
	queued := im.batch.Len()
	sent := im.tx.SendBatch(im.ctx, im.batch)
	im.batch = &pgx.Batch{}
	for range queued {
		if _, err := sent.Exec(); err != nil {
			_ = sent.Close()
			return err
		}
	}
	return sent.Close()
}

func (im *Importer) apply() error {
	p := im.plan
	for _, u := range p.Users {
		if err := im.exec(`INSERT INTO oxi_go.users
			(id,username,email,password,role,active,external,force_password_change,created_at,updated_at)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) ON CONFLICT (id) DO NOTHING`,
			u.ID, u.Username, u.Email, u.Password, u.Role, u.Active, u.External, u.ForceChange, u.CreatedAt, u.UpdatedAt); err != nil {
			return fmt.Errorf("user %s: %w", u.ID, err)
		}
		im.report.Credentials = append(im.report.Credentials, CredentialReport{UserID: u.ID,
			Username: deref(u.Username), Status: u.CredentialStatus, ForceChange: u.ForceChange})
	}
	for _, q := range p.UserQuota {
		if err := im.exec(`INSERT INTO oxi_go.user_quota(id,used,quota) VALUES($1,$2,$3) ON CONFLICT (id) DO NOTHING`,
			q.ID, q.Used, q.Quota); err != nil {
			return fmt.Errorf("user quota %s: %w", q.ID, err)
		}
		im.report.UserQuotas = append(im.report.UserQuotas, QuotaReport{ID: q.ID, Used: q.Used, Quota: q.Quota})
	}
	for _, g := range p.Groups {
		if err := im.exec(`INSERT INTO oxi_go.groups(id,name,description,created_at,updated_at)
			VALUES($1,$2,$3,$4,$5) ON CONFLICT (id) DO NOTHING`, g.ID, g.Name, g.Description, g.CreatedAt, g.UpdatedAt); err != nil {
			return fmt.Errorf("group %s: %w", g.ID, err)
		}
	}
	for _, e := range p.GroupEdges {
		if err := im.exec(`INSERT INTO oxi_go.team_group_edges(parent_id,child_id) VALUES($1,$2) ON CONFLICT DO NOTHING`,
			e[0], e[1]); err != nil {
			return fmt.Errorf("group edge %s>%s: %w", e[0], e[1], err)
		}
	}
	for _, m := range p.DirectMembers {
		if err := im.exec(`INSERT INTO oxi_go.team_direct_members(group_id,user_id) VALUES($1,$2) ON CONFLICT DO NOTHING`,
			m[0], m[1]); err != nil {
			return fmt.Errorf("direct member %s>%s: %w", m[0], m[1], err)
		}
	}
	for _, m := range p.Members {
		if err := im.exec(`INSERT INTO oxi_go.members(group_id,user_id) VALUES($1,$2) ON CONFLICT DO NOTHING`,
			m[0], m[1]); err != nil {
			return fmt.Errorf("member %s>%s: %w", m[0], m[1], err)
		}
	}
	for _, d := range p.Drives {
		if err := im.exec(`INSERT INTO oxi_go.drives
			(id,root_id,name,kind,default_for,created_at,policy_overrides)
			VALUES($1,$2,$3,$4,$5,$6,$7::jsonb) ON CONFLICT (id) DO NOTHING`,
			d.ID, d.RootID, d.Name, d.Kind, d.DefaultFor, d.CreatedAt, d.Overrides); err != nil {
			return fmt.Errorf("drive %s: %w", d.ID, err)
		}
		im.report.DriveQuotas = append(im.report.DriveQuotas, QuotaReport{ID: d.ID, Kind: d.Kind,
			LegacyUsed: d.LegacyUsed, Used: d.Used, Quota: d.Quota})
	}
	for _, q := range p.DriveQuota {
		if err := im.exec(`INSERT INTO oxi_go.drive_quota(id,used,quota) VALUES($1,$2,$3) ON CONFLICT (id) DO NOTHING`,
			q.ID, q.Used, q.Quota); err != nil {
			return fmt.Errorf("drive quota %s: %w", q.ID, err)
		}
	}
	for i := range p.Nodes {
		node := &p.Nodes[i]
		if node.Kind == "folder" {
			if err := im.folder(node); err != nil {
				return err
			}
			continue
		}
		fr, err := im.file(node)
		if err != nil {
			return err
		}
		if len(im.report.Files) < MaxReportFiles {
			im.report.Files = append(im.report.Files, fr)
		} else {
			im.report.FilesOmitted++
		}
	}
	for _, g := range p.Grants {
		if err := im.exec(`INSERT INTO oxi_go.grants
			(id,node_id,user_id,group_id,level,expires_at,granted_at,granted_by)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8) ON CONFLICT (id) DO NOTHING`,
			g.ID, g.NodeID, g.UserID, g.GroupID, g.Level, g.ExpiresAt, g.GrantedAt, g.GrantedBy); err != nil {
			return fmt.Errorf("grant %s: %w", g.ID, err)
		}
	}
	for _, l := range p.Links {
		if l.Revoked {
			im.report.RevokedLinks++
		}
		if err := im.exec(`INSERT INTO oxi_go.public_links
			(id,token,item_id,item_type,label,drive_id,creator_id,password_hash,password_revision,preview_only,
			 created_at,expiry_set_at,expires_at,revoked_at,access_count,max_downloads,download_count,mode)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8,0,false,$9,$9,$10,CASE WHEN $11 THEN transaction_timestamp() END,$12,$13,$14,'download')
			ON CONFLICT (id) DO NOTHING`,
			l.ID, l.Token, l.ItemID, l.ItemType, l.Label, l.DriveID, l.CreatorID, l.PasswordHash, l.CreatedAt,
			l.ExpiresAt, l.Revoked, l.AccessCount, l.MaxDownloads, l.DownloadCount); err != nil {
			return fmt.Errorf("public link %s: %w", l.ID, err)
		}
	}
	return im.flush()
}

func (im *Importer) folder(node *PlannedNode) error {
	if err := im.exec(`INSERT INTO oxi_go.nodes
		(id,drive_id,parent_id,kind,name,owner_id,trashed,trashed_at,trashed_by,created_at,modified_at)
		VALUES($1,$2,$3,'folder',$4,$5,$6,$7,NULL,$8,$9) ON CONFLICT (id) DO NOTHING`,
		node.ID, node.DriveID, node.ParentID, node.Name, node.OwnerID, node.Trashed, node.TrashedAt,
		node.CreatedAt, node.UpdatedAt); err != nil {
		return fmt.Errorf("folder %s: %w", node.ID, err)
	}
	return nil
}

// file decodes one legacy object into the target store, then records the
// object, version and node. Objects already written in this run are not
// decoded again; the verifier re-checks every one of them afterwards.
func (im *Importer) file(node *PlannedNode) (FileReport, error) {
	fr := FileReport{ID: node.ID, Name: node.Name, Size: node.Size, BLAKE3: node.Layout.Hash,
		ObjectKey: node.ObjectKey, VersionID: node.VersionID}
	digest, seen := im.objects[node.ObjectKey]
	if !seen {
		var err error
		if digest, err = im.put(node); err != nil {
			return fr, err
		}
		im.objects[node.ObjectKey] = digest
	}
	fr.SHA256 = digest
	sum, err := hex.DecodeString(digest)
	if err != nil {
		return fr, err
	}
	if err := im.exec(`INSERT INTO oxi_go.objects(backend,key,size,sha256) VALUES($1,$2,$3,$4)
		ON CONFLICT (backend,key) DO NOTHING`, objectstore.Backend, node.ObjectKey, node.Size, sum); err != nil {
		return fr, fmt.Errorf("object %s: %w", node.ObjectKey, err)
	}
	if err := im.exec(`INSERT INTO oxi_go.nodes
		(id,drive_id,parent_id,kind,name,owner_id,current_version,trashed,trashed_at,trashed_by,created_at,modified_at)
		VALUES($1,$2,$3,'file',$4,$5,$6,$7,$8,NULL,$9,$10) ON CONFLICT (id) DO NOTHING`,
		node.ID, node.DriveID, node.ParentID, node.Name, node.OwnerID, node.VersionID, node.Trashed,
		node.TrashedAt, node.CreatedAt, node.UpdatedAt); err != nil {
		return fr, fmt.Errorf("file %s: %w", node.ID, err)
	}
	if err := im.exec(`INSERT INTO oxi_go.versions(id,file_id,backend,object_key,mime,created_at)
		VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT (id) DO NOTHING`,
		node.VersionID, node.ID, objectstore.Backend, node.ObjectKey, node.MIME, node.UpdatedAt); err != nil {
		return fr, fmt.Errorf("version %s: %w", node.VersionID, err)
	}
	return fr, nil
}

// put assembles and authenticates the legacy object, then streams it into the
// target store under its deterministic key. Put itself proves the length and
// SHA-256 it was told to expect.
func (im *Importer) put(node *PlannedNode) (string, error) {
	reader, err := legacy.NewReader(im.opts.Root, im.opts.SpoolDir, node.Layout, im.opts.Keys)
	if err != nil {
		return "", fmt.Errorf("file %s: %w", node.ID, err)
	}
	stream, err := reader.Open(im.ctx, node.Layout.Ref())
	if err != nil {
		return "", fmt.Errorf("file %s: %w", node.ID, err)
	}
	defer func() { _ = stream.Close() }()
	hash := sha256.New()
	n, err := io.Copy(hash, stream)
	if err != nil {
		return "", fmt.Errorf("file %s: %w", node.ID, err)
	}
	if n != node.Size {
		return "", fmt.Errorf("file %s: %w: decoded %d bytes, catalog says %d", node.ID, legacy.ErrIntegrity, n, node.Size)
	}
	if _, err := stream.Seek(0, io.SeekStart); err != nil {
		return "", fmt.Errorf("file %s: %w", node.ID, err)
	}
	var expected contract.SHA256
	copy(expected[:], hash.Sum(nil))
	if err := im.opts.Objects.Put(im.ctx, contract.ObjectSpec{Ref: contract.ObjectRef{
		Backend: objectstore.Backend, Key: node.ObjectKey}, SizeBytes: n, SHA256: expected}, stream); err != nil {
		return "", fmt.Errorf("file %s: %w", node.ID, err)
	}
	return hex.EncodeToString(expected[:]), nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func census(ctx context.Context, q querier) (Counts, error) {
	var c Counts
	err := q.QueryRow(ctx, `
		SELECT (SELECT count(*) FROM oxi_go.users), (SELECT count(*) FROM oxi_go.groups),
		       (SELECT count(*) FROM oxi_go.members), (SELECT count(*) FROM oxi_go.drives),
		       (SELECT count(*) FROM oxi_go.nodes WHERE kind='folder'), (SELECT count(*) FROM oxi_go.nodes WHERE kind='file'),
		       (SELECT count(*) FROM oxi_go.versions), (SELECT count(*) FROM oxi_go.objects),
		       (SELECT count(*) FROM oxi_go.grants), (SELECT count(*) FROM oxi_go.public_links),
		       (SELECT coalesce(sum(size),0) FROM oxi_go.objects)`).Scan(&c.Users, &c.Groups, &c.Members, &c.Drives,
		&c.Folders, &c.Files, &c.Versions, &c.Objects, &c.Grants, &c.PublicLinks, &c.Bytes)
	return c, err
}

type querier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

// schemaVersion reads the ledger revision the target carries.
func schemaVersion(ctx context.Context, q querier) (int, error) {
	var version int
	err := q.QueryRow(ctx, `SELECT version FROM oxi_go.installation WHERE singleton`).Scan(&version)
	return version, err
}
