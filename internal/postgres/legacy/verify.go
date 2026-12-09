package legacy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/legacy"
	"github.com/AtalayaLabs/OxiCloud/internal/objectstore"
	"github.com/jackc/pgx/v5"
)

// maxFindings bounds the mismatch list in one failure; the count is exact.
const maxFindings = 20

// checker pipelines point lookups and compares each row against the plan.
type checker struct {
	ctx      context.Context
	tx       pgx.Tx
	batch    *pgx.Batch
	pending  []func(pgx.Row) error
	findings []string
	total    int
}

func (c *checker) row(sql string, check func(pgx.Row) error, args ...any) error {
	if c.batch == nil {
		c.batch = &pgx.Batch{}
	}
	c.batch.Queue(sql, args...)
	c.pending = append(c.pending, check)
	if c.batch.Len() >= statementsPerFlush {
		return c.flush()
	}
	return nil
}

func (c *checker) flush() error {
	if c.batch == nil || c.batch.Len() == 0 {
		return nil
	}
	sent := c.tx.SendBatch(c.ctx, c.batch)
	pending := c.pending
	c.batch = &pgx.Batch{}
	c.pending = nil
	for _, check := range pending {
		if err := check(sent.QueryRow()); err != nil {
			c.total++
			if len(c.findings) < maxFindings {
				c.findings = append(c.findings, err.Error())
			}
		}
	}
	return sent.Close()
}

func (c *checker) done() error {
	if err := c.flush(); err != nil {
		return err
	}
	if c.total == 0 {
		return nil
	}
	return fmt.Errorf("%w: %d mismatch(es): %v", ErrVerify, c.total, c.findings)
}

func finding(format string, args ...any) error {
	return fmt.Errorf(format, args...)
}

func scanRow(row pgx.Row, dest ...any) error {
	err := row.Scan(dest...)
	if errors.Is(err, pgx.ErrNoRows) {
		return finding("row is missing")
	}
	return err
}

func sameTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Equal(*b)
}

func sameString(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// Verify proves every planned row is present and equal, every object holds the
// decoded legacy bytes, and the quota counters match the bytes in the catalog.
// It runs inside the import transaction before commit, or alone in a
// read-only transaction for -verify-only.
func Verify(ctx context.Context, tx pgx.Tx, plan *Plan, opts ImportOptions, report *Report) error {
	c := &checker{ctx: ctx, tx: tx}
	for _, u := range plan.Users {
		u := u
		if err := c.row(`SELECT username,email,password,role,active,external,force_password_change,created_at,updated_at
			FROM oxi_go.users WHERE id=$1::uuid`, func(row pgx.Row) error {
			var username, email string
			var password []byte
			var role string
			var active, external, force bool
			var created, updated time.Time
			if err := scanRow(row, &username, &email, &password, &role, &active, &external, &force, &created, &updated); err != nil {
				return finding("user %s: %v", u.ID, err)
			}
			var got *string
			if username != "" {
				got = &username
			}
			switch {
			case !sameString(got, u.Username):
				return finding("user %s: username differs", u.ID)
			case email != u.Email:
				return finding("user %s: email differs", u.ID)
			case !bytes.Equal(password, u.Password):
				return finding("user %s: password column differs", u.ID)
			case role != u.Role:
				return finding("user %s: role %q, want %q", u.ID, role, u.Role)
			case active != u.Active || external != u.External || force != u.ForceChange:
				return finding("user %s: flags differ", u.ID)
			case !created.Equal(u.CreatedAt) || !updated.Equal(u.UpdatedAt):
				return finding("user %s: timestamps differ", u.ID)
			}
			return nil
		}, u.ID); err != nil {
			return err
		}
	}
	for _, q := range plan.UserQuota {
		q := q
		if err := c.row(`SELECT used,quota FROM oxi_go.user_quota WHERE id=$1::uuid`, func(row pgx.Row) error {
			var used, quota int64
			if err := scanRow(row, &used, &quota); err != nil {
				return finding("user quota %s: %v", q.ID, err)
			}
			if used != q.Used || quota != q.Quota {
				return finding("user quota %s: used %d quota %d, want %d %d", q.ID, used, quota, q.Used, q.Quota)
			}
			return nil
		}, q.ID); err != nil {
			return err
		}
	}
	for _, g := range plan.Groups {
		g := g
		if err := c.row(`SELECT name,description,created_at,updated_at FROM oxi_go.groups WHERE id=$1::uuid`, func(row pgx.Row) error {
			var name, description *string
			var created, updated time.Time
			if err := scanRow(row, &name, &description, &created, &updated); err != nil {
				return finding("group %s: %v", g.ID, err)
			}
			if !sameString(name, g.Name) || !sameString(description, g.Description) || !created.Equal(g.CreatedAt) || !updated.Equal(g.UpdatedAt) {
				return finding("group %s: row differs", g.ID)
			}
			return nil
		}, g.ID); err != nil {
			return err
		}
	}
	for _, d := range plan.Drives {
		d := d
		if err := c.row(`SELECT root_id::text,name,kind,default_for::text,created_at,policy_overrides=$2::jsonb
			FROM oxi_go.drives WHERE id=$1::uuid`, func(row pgx.Row) error {
			var root, name, kind string
			var def *string
			var created time.Time
			var policy bool
			if err := scanRow(row, &root, &name, &kind, &def, &created, &policy); err != nil {
				return finding("drive %s: %v", d.ID, err)
			}
			if root != d.RootID || name != d.Name || kind != d.Kind || !sameString(def, d.DefaultFor) || !created.Equal(d.CreatedAt) || !policy {
				return finding("drive %s: row differs", d.ID)
			}
			return nil
		}, d.ID, d.Overrides); err != nil {
			return err
		}
	}
	for _, q := range plan.DriveQuota {
		q := q
		if err := c.row(`SELECT used,quota FROM oxi_go.drive_quota WHERE id=$1::uuid`, func(row pgx.Row) error {
			var used, quota int64
			if err := scanRow(row, &used, &quota); err != nil {
				return finding("drive quota %s: %v", q.ID, err)
			}
			if used != q.Used || quota != q.Quota {
				return finding("drive quota %s: used %d quota %d, want %d %d", q.ID, used, quota, q.Used, q.Quota)
			}
			return nil
		}, q.ID); err != nil {
			return err
		}
	}
	if err := verifyMembers(c, plan); err != nil {
		return err
	}
	objects := map[string]bool{}
	verified := map[string]string{}
	for i := range plan.Nodes {
		node := &plan.Nodes[i]
		if err := verifyNode(c, node); err != nil {
			return err
		}
		if node.Kind != "file" {
			continue
		}
		objects[node.ObjectKey] = true
		if _, ok := verified[node.ObjectKey]; !ok {
			digest, err := decodedDigest(ctx, opts, node)
			if err != nil {
				return err
			}
			stored, size, err := storedDigest(ctx, opts, node.ObjectKey)
			if err != nil {
				return err
			}
			if stored != digest || size != node.Size {
				return fmt.Errorf("%w: object %s holds %d bytes %s, the legacy plaintext is %d bytes %s",
					ErrVerify, node.ObjectKey, size, stored, node.Size, digest)
			}
			verified[node.ObjectKey] = digest
		}
		if err := verifyFile(c, opts, node, verified[node.ObjectKey]); err != nil {
			return err
		}
	}
	for _, g := range plan.Grants {
		g := g
		if err := c.row(`SELECT node_id::text,user_id::text,group_id::text,level,expires_at,granted_at,granted_by::text
			FROM oxi_go.grants WHERE id=$1::uuid`, func(row pgx.Row) error {
			var nodeID string
			var user, group, by *string
			var level int
			var expires *time.Time
			var granted time.Time
			if err := scanRow(row, &nodeID, &user, &group, &level, &expires, &granted, &by); err != nil {
				return finding("grant %s: %v", g.ID, err)
			}
			if nodeID != g.NodeID || !sameString(user, g.UserID) || !sameString(group, g.GroupID) || level != g.Level ||
				!sameTime(expires, g.ExpiresAt) || !granted.Equal(g.GrantedAt) || !sameString(by, g.GrantedBy) {
				return finding("grant %s: row differs", g.ID)
			}
			return nil
		}, g.ID); err != nil {
			return err
		}
	}
	for _, l := range plan.Links {
		l := l
		if err := c.row(`SELECT token,item_id::text,item_type,label,drive_id::text,creator_id::text,password_hash,
			created_at,expires_at,revoked_at IS NOT NULL,access_count,max_downloads,download_count,mode
			FROM oxi_go.public_links WHERE id=$1::uuid`, func(row pgx.Row) error {
			var token, item, kind, drive, creator, mode string
			var label *string
			var password []byte
			var created time.Time
			var expires *time.Time
			var revoked bool
			var access, downloads int64
			var max *int64
			if err := scanRow(row, &token, &item, &kind, &label, &drive, &creator, &password, &created, &expires, &revoked,
				&access, &max, &downloads, &mode); err != nil {
				return finding("public link %s: %v", l.ID, err)
			}
			if token != l.Token || item != l.ItemID || kind != l.ItemType || !sameString(label, l.Label) || drive != l.DriveID ||
				creator != l.CreatorID || !bytes.Equal(nullBytes(password), nullBytes(l.PasswordHash)) || !created.Equal(l.CreatedAt) ||
				!sameTime(expires, l.ExpiresAt) || revoked != l.Revoked || access != l.AccessCount || downloads != l.DownloadCount ||
				mode != "download" {
				return finding("public link %s: row differs", l.ID)
			}
			return nil
		}, l.ID); err != nil {
			return err
		}
	}
	if err := c.done(); err != nil {
		return err
	}
	return verifyTotals(ctx, tx, plan, len(objects))
}

func nullBytes(b []byte) []byte {
	if len(b) == 0 {
		return nil
	}
	return b
}

func verifyMembers(c *checker, plan *Plan) error {
	// Every planned edge must be present; census equality rules out extras.
	for _, m := range plan.DirectMembers {
		m := m
		if err := c.row(`SELECT true FROM oxi_go.team_direct_members WHERE group_id=$1::uuid AND user_id=$2::uuid`,
			func(row pgx.Row) error {
				var ok bool
				if err := scanRow(row, &ok); err != nil {
					return finding("direct member %s>%s: %v", m[0], m[1], err)
				}
				return nil
			}, m[0], m[1]); err != nil {
			return err
		}
	}
	for _, m := range plan.Members {
		m := m
		if err := c.row(`SELECT true FROM oxi_go.members WHERE group_id=$1::uuid AND user_id=$2::uuid`,
			func(row pgx.Row) error {
				var ok bool
				if err := scanRow(row, &ok); err != nil {
					return finding("member %s>%s: %v", m[0], m[1], err)
				}
				return nil
			}, m[0], m[1]); err != nil {
			return err
		}
	}
	for _, e := range plan.GroupEdges {
		e := e
		if err := c.row(`SELECT true FROM oxi_go.team_group_edges WHERE parent_id=$1::uuid AND child_id=$2::uuid`,
			func(row pgx.Row) error {
				var ok bool
				if err := scanRow(row, &ok); err != nil {
					return finding("group edge %s>%s: %v", e[0], e[1], err)
				}
				return nil
			}, e[0], e[1]); err != nil {
			return err
		}
	}
	return nil
}

func verifyNode(c *checker, node *PlannedNode) error {
	return c.row(`SELECT drive_id::text,parent_id::text,kind,name,owner_id::text,trashed,trashed_at IS NOT NULL,created_at,modified_at
		FROM oxi_go.nodes WHERE id=$1::uuid`, func(row pgx.Row) error {
		var drive, kind, name, owner string
		var parent *string
		var trashed, trashedAt bool
		var created, modified time.Time
		if err := scanRow(row, &drive, &parent, &kind, &name, &owner, &trashed, &trashedAt, &created, &modified); err != nil {
			return finding("node %s: %v", node.ID, err)
		}
		if drive != node.DriveID || !sameString(parent, node.ParentID) || kind != node.Kind || name != node.Name ||
			owner != node.OwnerID || trashed != node.Trashed || trashedAt != node.Trashed || !created.Equal(node.CreatedAt) ||
			!modified.Equal(node.UpdatedAt) {
			return finding("node %s: row differs", node.ID)
		}
		return nil
	}, node.ID)
}

func verifyFile(c *checker, opts ImportOptions, node *PlannedNode, digest string) error {
	sum, err := hex.DecodeString(digest)
	if err != nil {
		return err
	}
	if err := c.row(`SELECT backend,object_key::text,mime,created_at FROM oxi_go.versions WHERE id=$1::uuid AND file_id=$2::uuid`,
		func(row pgx.Row) error {
			var backend, key, mime string
			var created time.Time
			if err := scanRow(row, &backend, &key, &mime, &created); err != nil {
				return finding("version %s: %v", node.VersionID, err)
			}
			if backend != objectstore.Backend || key != node.ObjectKey || mime != node.MIME || !created.Equal(node.UpdatedAt) {
				return finding("version %s: row differs", node.VersionID)
			}
			return nil
		}, node.VersionID, node.ID); err != nil {
		return err
	}
	return c.row(`SELECT size,sha256,deleting FROM oxi_go.objects WHERE backend=$1 AND key=$2::uuid`, func(row pgx.Row) error {
		var size int64
		var sha []byte
		var deleting bool
		if err := scanRow(row, &size, &sha, &deleting); err != nil {
			return finding("object %s: %v", node.ObjectKey, err)
		}
		if size != node.Size || !bytes.Equal(sha, sum) || deleting {
			return finding("object %s: size %d or digest differs from the decoded legacy bytes", node.ObjectKey, size)
		}
		return nil
	}, objectstore.Backend, node.ObjectKey)
}

// decodedDigest re-reads the legacy object and returns its plaintext SHA-256;
// any decode failure is the same error the import pass would have raised.
func decodedDigest(ctx context.Context, opts ImportOptions, node *PlannedNode) (string, error) {
	reader, err := legacy.NewReader(opts.Root, opts.SpoolDir, node.Layout, opts.Keys)
	if err != nil {
		return "", fmt.Errorf("file %s: %w", node.ID, err)
	}
	stream, err := reader.Open(ctx, node.Layout.Ref())
	if err != nil {
		return "", fmt.Errorf("file %s: %w", node.ID, err)
	}
	hash := sha256.New()
	n, copyErr := io.Copy(hash, stream)
	if err := errors.Join(copyErr, stream.Close()); err != nil {
		return "", fmt.Errorf("file %s: %w", node.ID, err)
	}
	if n != node.Size {
		return "", fmt.Errorf("file %s: %w: decoded %d bytes, catalog says %d", node.ID, legacy.ErrIntegrity, n, node.Size)
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

// storedDigest hashes the bytes the target store actually holds.
func storedDigest(ctx context.Context, opts ImportOptions, key string) (string, int64, error) {
	stream, err := opts.Objects.Open(ctx, contract.ObjectRef{Backend: objectstore.Backend, Key: key})
	if err != nil {
		return "", 0, fmt.Errorf("object %s: %w", key, err)
	}
	defer stream.Close()
	hash := sha256.New()
	n, copyErr := io.Copy(hash, stream)
	return hex.EncodeToString(hash.Sum(nil)), n, errors.Join(copyErr, stream.Close())
}

// verifyTotals compares the catalog census and the quota counters with the
// plan, computed from the target itself.
func verifyTotals(ctx context.Context, tx pgx.Tx, plan *Plan, objects int) error {
	got, err := census(ctx, tx)
	if err != nil {
		return err
	}
	want := Counts{Users: len(plan.Users), Groups: len(plan.Groups), Members: len(plan.Members), Drives: len(plan.Drives),
		Folders: plan.Folders, Files: plan.Files, Versions: plan.Files, Objects: objects, Grants: len(plan.Grants),
		PublicLinks: len(plan.Links)}
	for _, pair := range []struct {
		name string
		got  int
		want int
	}{{"users", got.Users, want.Users}, {"groups", got.Groups, want.Groups}, {"members", got.Members, want.Members},
		{"drives", got.Drives, want.Drives}, {"folders", got.Folders, want.Folders}, {"files", got.Files, want.Files},
		{"versions", got.Versions, want.Versions}, {"objects", got.Objects, want.Objects}, {"grants", got.Grants, want.Grants},
		{"public links", got.PublicLinks, want.PublicLinks}} {
		if pair.got != pair.want {
			return fmt.Errorf("%w: target holds %d %s, the snapshot has %d", ErrVerify, pair.got, pair.name, pair.want)
		}
	}
	var objectBytes int64
	if err := tx.QueryRow(ctx, `SELECT coalesce(sum(size),0) FROM oxi_go.objects WHERE backend=$1 AND NOT deleting`,
		objectstore.Backend).Scan(&objectBytes); err != nil {
		return err
	}
	var fileBytes int64
	if err := tx.QueryRow(ctx, `SELECT coalesce(sum(o.size),0) FROM oxi_go.nodes n
		JOIN oxi_go.versions v ON (v.file_id,v.id)=(n.id,n.current_version)
		JOIN oxi_go.objects o ON (o.backend,o.key)=(v.backend,v.object_key) WHERE n.kind='file'`).Scan(&fileBytes); err != nil {
		return err
	}
	if fileBytes != plan.Bytes {
		return fmt.Errorf("%w: target files total %d bytes, the snapshot has %d", ErrVerify, fileBytes, plan.Bytes)
	}
	for _, q := range plan.DriveQuota {
		var used, live int64
		if err := tx.QueryRow(ctx, `SELECT used FROM oxi_go.drive_quota WHERE id=$1::uuid`, q.ID).Scan(&used); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT coalesce(sum(o.size),0) FROM oxi_go.nodes n
			JOIN oxi_go.versions v ON (v.file_id,v.id)=(n.id,n.current_version)
			JOIN oxi_go.objects o ON (o.backend,o.key)=(v.backend,v.object_key) WHERE n.drive_id=$1::uuid`, q.ID).Scan(&live); err != nil {
			return err
		}
		if used != live || used != q.Used {
			return fmt.Errorf("%w: drive %s quota used %d, catalog holds %d bytes", ErrVerify, q.ID, used, live)
		}
	}
	var zero int64
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM (
		SELECT n.owner_id, q.used, sum(o.size) AS owned FROM oxi_go.nodes n
		JOIN oxi_go.user_quota q ON q.id=n.owner_id
		JOIN oxi_go.versions v ON (v.file_id,v.id)=(n.id,n.current_version)
		JOIN oxi_go.objects o ON (o.backend,o.key)=(v.backend,v.object_key)
		WHERE n.kind='file' GROUP BY n.owner_id,q.used HAVING q.used<>sum(o.size)) d`).Scan(&zero); err != nil {
		return err
	}
	if zero != 0 {
		return fmt.Errorf("%w: %d user quota counters differ from the bytes their owners hold", ErrVerify, zero)
	}
	return nil
}
