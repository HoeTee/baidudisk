package sharing

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"slices"
	"time"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/download"
	"github.com/AtalayaLabs/OxiCloud/internal/operations"
	"github.com/AtalayaLabs/OxiCloud/internal/sharing"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/argon2"
)

const (
	VisitTTL  = 8 * time.Hour
	intentTTL = 30 * time.Minute
)

type Catalog interface {
	BeginShareOwner(context.Context, pgx.Tx, contract.Principal, bool) error
	ShareResource(context.Context, pgx.Tx, contract.UserID, sharing.Target) (name, drive string, err error)
	RecordShareChange(context.Context, pgx.Tx, contract.Principal, operations.Action, string, string) error
}

type Store struct {
	Pool    *pgxpool.Pool
	Catalog Catalog
}

type LinkRow struct {
	sharing.Link
	Drive       string
	label       *string
	hash        []byte
	revision    int64
	expirySetAt time.Time
	expired     bool
}

const linkColumns = `id,item_id,item_type,label,token,creator_id,drive_id,password_hash,password_revision,
 created_at,expires_at,expiry_set_at,preview_only,access_count,max_downloads,download_count,mode,
 coalesce(expires_at<=clock_timestamp(),false)`

func scanLink(row pgx.Row) (link LinkRow, err error) {
	err = row.Scan(&link.ID, &link.Target.ID, &link.Kind, &link.label, &link.Token, &link.Creator, &link.Drive, &link.hash,
		&link.revision, &link.Created, &link.Expires, &link.expirySetAt, &link.PreviewOnly,
		&link.AccessCount, &link.MaxDownloads, &link.DownloadCount, &link.Mode, &link.expired)
	link.HasPassword = len(link.hash) != 0
	if errors.Is(err, pgx.ErrNoRows) {
		err = sharing.ErrMissing
	}
	return
}

func policy(ctx context.Context, tx pgx.Tx, link LinkRow) error {
	var allowed bool
	// The guard wraps the whole conjunction: a cleared expiry makes the day
	// cap NULL, which must read as refused, never as a scan failure.
	err := tx.QueryRow(ctx, `SELECT (NOT forbid_public_links
 AND (NOT require_public_link_password OR $2)
 AND (max_public_link_days IS NULL OR $3::timestamptz <= $4::timestamptz + max_public_link_days * interval '1 day')
 AND ($5 <> 'upload_only' OR writable)) IS TRUE FROM oxi_go.drives WHERE id=$1`, link.Drive, link.HasPassword, link.Expires, link.expirySetAt, link.Mode).Scan(&allowed)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !allowed {
		return sharing.ErrPolicy
	}
	return err
}

func (s Store) resource(ctx context.Context, tx pgx.Tx, link *LinkRow) error {
	name, drive, err := s.Catalog.ShareResource(ctx, tx, contract.UserID(link.Creator), link.Target)
	if err == nil && drive != link.Drive {
		err = sharing.ErrMissing
	}
	link.Name = name
	if link.label != nil {
		link.Name = *link.label
	}
	return err
}

func fence(ctx context.Context, tx pgx.Tx) error {
	var held bool
	return tx.QueryRow(ctx, `SELECT singleton FROM oxi_go.policy_fence FOR SHARE`).Scan(&held)
}

var passwordSlots = make(chan struct{}, 4)

func passwordHash(password string, salt []byte) ([]byte, error) {
	select {
	case passwordSlots <- struct{}{}:
		defer func() { <-passwordSlots }()
	default:
		return nil, sharing.ErrBusy
	}
	return argon2.IDKey([]byte(password), salt, 2, 32*1024, 1, 32), nil
}

func newHash(password *string) ([]byte, error) {
	if password == nil || *password == "" {
		return nil, nil
	}
	if len(*password) > 1024 {
		return nil, sharing.ErrInvalid
	}
	salt := make([]byte, 16)
	rand.Read(salt)
	hash, err := passwordHash(*password, salt)
	if err != nil {
		return nil, err
	}
	return append(salt, hash...), nil
}

func verifyHash(password string, encoded []byte) (bool, error) {
	if len(encoded) == 0 {
		return true, nil
	}
	if len(encoded) != 48 || len(password) > 1024 {
		return false, nil
	}
	hash, err := passwordHash(password, encoded[:16])
	return subtle.ConstantTimeCompare(hash, encoded[16:]) == 1, err
}

func (s Store) Open(ctx context.Context, token string, visit sharing.Visit, password *string) (result sharing.Link, sessionID string, until time.Time, err error) {
	if len(token) < 16 || len(token) > 128 || !operations.ValidID(visit.BrowserID) {
		return result, "", until, sharing.ErrMissing
	}
	var verifiedHash []byte
	verified := false
	if password != nil {
		err = s.Pool.QueryRow(ctx, `SELECT password_hash FROM oxi_go.public_links WHERE token=$1 AND revoked_at IS NULL`, token).Scan(&verifiedHash)
		if errors.Is(err, pgx.ErrNoRows) {
			err = sharing.ErrMissing
		}
		if err != nil {
			return
		}
		verified, err = verifyHash(*password, verifiedHash)
		if err != nil {
			return
		}
	}
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := fence(ctx, tx); err != nil {
			return err
		}
		link, err := scanLink(tx.QueryRow(ctx, `SELECT `+linkColumns+` FROM oxi_go.public_links
 WHERE token=$1 AND revoked_at IS NULL FOR UPDATE`, token))
		if err != nil {
			return err
		}
		err = tx.QueryRow(ctx, `SELECT id,expires_at FROM oxi_go.public_visits WHERE link_id=$1
 AND browser_id=$2 AND password_revision=$3 AND expires_at>clock_timestamp()`, link.ID, visit.BrowserID, link.revision).Scan(&sessionID, &until)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		unlocked := sessionID != "" && slices.Contains(visit.SessionIDs, sessionID)
		if link.HasPassword && (password == nil && !unlocked ||
			password != nil && (!verified || subtle.ConstantTimeCompare(verifiedHash, link.hash) != 1)) {
			return sharing.ErrPassword
		}
		if err := s.resource(ctx, tx, &link); err != nil {
			return err
		}
		if err := policy(ctx, tx, link); errors.Is(err, sharing.ErrPolicy) {
			return sharing.ErrMissing
		} else if err != nil {
			return err
		}
		if link.expired {
			return sharing.ErrExpired
		}
		if sessionID == "" {
			// An expired visit is never resurrected with the old session ID.
			if _, err := tx.Exec(ctx, `DELETE FROM oxi_go.public_visits WHERE link_id=$1
 AND browser_id=$2 AND password_revision=$3 AND expires_at<=clock_timestamp()`,
				link.ID, visit.BrowserID, link.revision); err != nil {
				return err
			}
			err = tx.QueryRow(ctx, `INSERT INTO oxi_go.public_visits(id,link_id,browser_id,password_revision,expires_at)
 VALUES($1,$2,$3,$4,clock_timestamp()+interval '8 hours')
 RETURNING id,expires_at`, download.NewID(), link.ID, visit.BrowserID, link.revision).Scan(&sessionID, &until)
			if err != nil {
				return err
			}
		}
		err = tx.QueryRow(ctx, `UPDATE oxi_go.public_links SET access_count=access_count+1
 WHERE id=$1 AND (expires_at IS NULL OR expires_at>clock_timestamp())
 RETURNING access_count`, link.ID).Scan(&link.AccessCount)
		if errors.Is(err, pgx.ErrNoRows) {
			return sharing.ErrExpired
		}
		if err != nil {
			return err
		}
		result = link.Link
		result.Token, result.Creator = "", ""
		return nil
	})
	return
}

// Live admits only a visit for its exact link. Call it inside the same
// transaction as resource checks and any result capture.
func (s Store) Live(ctx context.Context, tx pgx.Tx, p contract.Principal, exclusive bool) (LinkRow, error) {
	link, err := s.live(ctx, tx, p, exclusive)
	if err == nil && link.Mode != sharing.ModeDownload {
		// An upload-only box shows nothing: its visitor reads the same
		// "not found" as a stranger, never a hint that the item exists.
		err = sharing.ErrMissing
	}
	return link, err
}

// LiveUpload admits only a live visit of an upload-only link and returns the
// visit's expiry, which bounds every upload session opened through it.
func (s Store) LiveUpload(ctx context.Context, tx pgx.Tx, p contract.Principal) (link LinkRow, until time.Time, err error) {
	if link, err = s.live(ctx, tx, p, false); err != nil {
		return link, until, err
	}
	if link.Mode != sharing.ModeUploadOnly {
		return link, until, sharing.ErrDenied
	}
	err = tx.QueryRow(ctx, `SELECT expires_at FROM oxi_go.public_visits WHERE id=$1`, p.SessionID).Scan(&until)
	return link, until, err
}

func (s Store) live(ctx context.Context, tx pgx.Tx, p contract.Principal, exclusive bool) (LinkRow, error) {
	if p.Kind != sharing.VisitorKind || string(p.SessionID) != string(p.UserID) || !operations.ValidID(string(p.SessionID)) {
		return LinkRow{}, sharing.ErrMissing
	}
	if err := fence(ctx, tx); err != nil {
		return LinkRow{}, err
	}
	lock := " FOR SHARE"
	if exclusive {
		lock = " FOR UPDATE"
	}
	link, err := scanLink(tx.QueryRow(ctx, `SELECT `+linkColumns+` FROM oxi_go.public_links l
 WHERE l.revoked_at IS NULL AND EXISTS (
   SELECT FROM oxi_go.public_visits v WHERE v.id=$1 AND v.link_id=l.id
   AND v.password_revision=l.password_revision AND v.expires_at>clock_timestamp())
 `+lock, p.SessionID))
	if err != nil {
		return link, err
	}
	var live bool
	err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM oxi_go.public_visits
 WHERE id=$1 AND link_id=$2 AND password_revision=$3 AND expires_at>clock_timestamp())
 AND coalesce($4::timestamptz>clock_timestamp(),true)`, p.SessionID, link.ID, link.revision, link.Expires).Scan(&live)
	if err != nil {
		return link, err
	}
	if !live {
		return link, sharing.ErrMissing
	}
	if err = s.resource(ctx, tx, &link); err != nil {
		return link, err
	}
	err = policy(ctx, tx, link)
	if errors.Is(err, sharing.ErrPolicy) {
		err = sharing.ErrMissing
	}
	return link, err
}
