package core

import (
	"context"
	"errors"
	"strings"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/identity"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type identityReader interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

// IdentitySelf is the common projection for me, successful login/refresh and
// profile edits. Shared callers should use it only with an authenticated session.
func (s Store) IdentitySelf(ctx context.Context, p contract.Principal) (identity.SelfUser, error) {
	if s.Providers != nil {
		me, err := s.Providers().ProviderSelf(ctx, p)
		return me.SelfUser, err
	}
	me, err := readIdentitySelf(ctx, s.Pool, p)
	if errors.Is(err, identity.ErrSession) {
		err = ErrSession
	}
	if err == nil && s.DPoPEnabled {
		var bound bool
		if qerr := s.Pool.QueryRow(ctx, `SELECT dpop_jkt IS NOT NULL FROM oxi_go.sessions WHERE id=$1`, p.SessionID).Scan(&bound); qerr == nil {
			me.DPoPBound = bound
		}
	}
	return me, err
}

func readIdentitySelf(ctx context.Context, reader identityReader, p contract.Principal) (identity.SelfUser, error) {
	var me identity.SelfUser
	if p.Kind != contract.InternalUser {
		return me, identity.ErrSession
	}
	full := &me.Full
	u := &full.User
	err := reader.QueryRow(ctx, `SELECT u.id,u.username,u.email,u.role,u.external,u.given_name,u.family_name,u.image,
    u.active,q.used,coalesce(nullif(q.quota,$3),0),
    u.preferred_locale,u.created_at,u.updated_at,u.force_password_change,u.ui_preferences,u.notify_on_share,s.scopes
    FROM oxi_go.users u JOIN oxi_go.user_quota q ON q.id=u.id
    JOIN oxi_go.sessions s ON s.user_id=u.id
    WHERE u.id=$1 AND s.id=$2 AND u.active AND NOT u.external AND NOT s.revoked
      AND s.expires_at>statement_timestamp() AND s.access_expires_at>statement_timestamp()`, p.UserID, p.SessionID, teamUnlimited).
		Scan(&u.ID, &u.Username, &u.Email, &u.Role, &u.External, &u.Given, &u.Family, &u.Image,
			&full.Active, &full.Used, &full.Quota, &full.Locale, &full.Created, &full.Updated,
			&me.PasswordPending, &me.Preferences, &me.Notify, &me.BrowserScopes)
	if errors.Is(err, pgx.ErrNoRows) {
		return me, identity.ErrSession
	}
	full.Created, full.Updated = full.Created.UTC(), full.Updated.UTC()
	full.HasPassword = !u.External
	me.CanEditImage = !u.External && full.Active
	return me, err
}

func (s IdentityStore) UpdateProfile(ctx context.Context, p contract.Principal, patch identity.ProfilePatch) (me identity.SelfUser, err error) {
	err = s.withIdentity(ctx, p, "profile.update", identityGate{scope: "account:rw"}, "", func(tx pgx.Tx) error {
		if patch.Username != nil {
			name := strings.ToLower(strings.TrimSpace(*patch.Username))
			if !accountName.MatchString(name) {
				return identity.ErrInvalid
			}
			tag, err := tx.Exec(ctx, `UPDATE oxi_go.users SET username=$2,updated_at=clock_timestamp()
			  WHERE id=$1 AND username IS NULL`, p.UserID, name)
			var conflict *pgconn.PgError
			if errors.As(err, &conflict) && conflict.Code == "23505" && conflict.ConstraintName == "oxi_username" {
				return identity.ErrUsernameTaken
			}
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				return identity.ErrUsernameClaimed
			}
		}
		if patch.Given != nil || patch.Family != nil || patch.Locale != nil || patch.Notify != nil || patch.Preferences != nil {
			if _, err := tx.Exec(ctx, `UPDATE oxi_go.users SET
    given_name=coalesce($2,given_name),family_name=coalesce($3,family_name),
    preferred_locale=CASE WHEN $4::text IS NULL THEN preferred_locale ELSE nullif($4,'') END,
    notify_on_share=coalesce($5,notify_on_share),
    ui_preferences=coalesce((SELECT jsonb_object_agg(key,value)
      FROM jsonb_each(ui_preferences || coalesce($6::jsonb,'{}')) WHERE value<>'null'::jsonb),'{}'),
    updated_at=clock_timestamp() WHERE id=$1`, p.UserID, patch.Given, patch.Family, patch.Locale, patch.Notify, patch.Preferences); err != nil {
				var invalid *pgconn.PgError
				if errors.As(err, &invalid) && (invalid.Code == "22003" || invalid.Code == "22P05" || invalid.Code == "22P02") {
					return identity.ErrInvalid
				}
				return err
			}
		}
		me, err = readIdentitySelf(ctx, tx, p)
		return err
	})
	return
}

func (s IdentityStore) UpdateImage(ctx context.Context, p contract.Principal, image *string) error {
	return s.withIdentity(ctx, p, "profile.image", identityGate{scope: "account:rw"}, "", func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE oxi_go.users SET image=$2,updated_at=clock_timestamp() WHERE id=$1`, p.UserID, image)
		return err
	})
}
