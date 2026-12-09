package legacy

import (
	"context"
	"errors"

	"github.com/AtalayaLabs/OxiCloud/internal/legacy"
	"github.com/jackc/pgx/v5"
)

type Account struct {
	ID         string  `json:"id"`
	Username   *string `json:"username"`
	Email      *string `json:"email"`
	External   bool    `json:"external"`
	Active     bool    `json:"active"`
	Opaque     bool    `json:"opaque"`
	Federation *string `json:"federation"`
	Issuer     *string `json:"issuer"`
	Subject    *string `json:"subject"`
}

// VerifyLogin checks the synthetic password against the original Rust
// registration. It issues no session and requires a separate password input.
func (s *Snapshot) VerifyLogin(ctx context.Context, login, password string) (Account, bool, error) {
	var a Account
	var encoded *string
	var pending bool
	err := s.tx.QueryRow(ctx, `
		SELECT id::text, username, email, is_external, active, opaque_envelope IS NOT NULL,
		       federation_kind, federation_issuer, federation_subject, password_hash,
		       force_password_change_at_next_login
		FROM auth.users WHERE lower(username) = lower($1) OR lower(email) = lower($1)
	`, login).Scan(&a.ID, &a.Username, &a.Email, &a.External, &a.Active, &a.Opaque,
		&a.Federation, &a.Issuer, &a.Subject, &encoded, &pending)
	if errors.Is(err, pgx.ErrNoRows) {
		return Account{}, false, nil
	}
	if err != nil {
		return Account{}, false, err
	}
	if !a.Active {
		return a, false, nil
	}
	if a.External || a.Opaque || a.Federation != nil || encoded == nil || pending {
		return a, false, legacy.ErrUnsupported
	}
	ok, err := legacy.VerifyArgon2id(password, *encoded)
	return a, ok, err
}

// UserVisible models the pinned catalog read grants for an already resolved
// synthetic principal. It does not validate sessions or authenticate requests.
func (s *Snapshot) UserVisible(ctx context.Context, f File, id string) (bool, error) {
	if f.Trashed || f.ParentTrash {
		return false, nil
	}
	var allowed bool
	err := s.tx.QueryRow(ctx, `
		WITH RECURSIVE u AS (
			SELECT id, is_external FROM auth.users WHERE id = $1::text::uuid AND active
		), groups(id) AS (
			SELECT m.group_id FROM auth.subject_group_members m JOIN u ON u.id = m.member_user_id
			UNION
			SELECT m.group_id FROM auth.subject_group_members m JOIN groups g ON g.id = m.member_group_id
		), subjects(kind, id) AS (
			SELECT 'user', id FROM u
			UNION ALL SELECT 'group', id FROM groups
			UNION ALL SELECT 'group', '00000000-0000-0000-0000-000000000001'::uuid FROM u WHERE NOT is_external
		)
		SELECT EXISTS (
			SELECT 1 FROM storage.role_grants grant_row
			JOIN subjects ON grant_row.subject_type::text = subjects.kind AND grant_row.subject_id = subjects.id
			WHERE (grant_row.expires_at IS NULL OR grant_row.expires_at > now())
			  AND (
			    (grant_row.resource_type = 'drive' AND grant_row.resource_id = $2::text::uuid)
			    OR (grant_row.resource_type = 'file' AND grant_row.resource_id = $3::text::uuid)
			    OR (grant_row.resource_type = 'folder' AND grant_row.resource_id IN (
			      SELECT ancestor.id FROM storage.folders ancestor JOIN storage.folders p
			        ON ancestor.drive_id = p.drive_id AND ancestor.lpath @> p.lpath
			      WHERE p.id = $4::text::uuid)))
		)
	`, id, f.Drive, f.ID, f.Folder).Scan(&allowed)
	return allowed, err
}

// ShareVisible checks a passwordless, unlimited direct file link. Other share
// modes need the Rust unlock and download attribution semantics in R3.
func (s *Snapshot) ShareVisible(ctx context.Context, f File, token string) (bool, error) {
	if f.Trashed || f.ParentTrash {
		return false, nil
	}
	var restricted, allowed bool
	err := s.tx.QueryRow(ctx, `
		SELECT password_hash IS NOT NULL OR max_downloads IS NOT NULL OR item_type <> 'file',
		       s.item_id = $2
		       AND NOT coalesce((d.policies->>'forbid_public_links')::boolean, false)
		       AND EXISTS (
		           SELECT 1 FROM storage.role_grants g
		           WHERE g.subject_type = 'token' AND g.subject_id = s.id
		             AND g.resource_type = 'file' AND g.resource_id = $2::text::uuid
		             AND (g.expires_at IS NULL OR g.expires_at > now()))
		FROM storage.shares s JOIN storage.drives d ON d.id = $3::text::uuid WHERE s.token = $1
	`, token, f.ID, f.Drive).Scan(&restricted, &allowed)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err == nil && restricted {
		return false, legacy.ErrUnsupported
	}
	return allowed, err
}
