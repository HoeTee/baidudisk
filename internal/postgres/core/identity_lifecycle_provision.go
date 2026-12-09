package core

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"unicode"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/identity"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

var accountName = regexp.MustCompile(`^[a-z0-9_][a-z0-9_.-]{0,62}[a-z0-9_]$`)

func normalizeAccount(input *identity.CreateAccountInput, admin bool) error {
	input.Username = strings.ToLower(strings.TrimSpace(input.Username))
	if (admin || input.Username != "") && !accountName.MatchString(input.Username) {
		return lifecycleInvalid("invalid_username", "Username must be 2 to 64 characters and may use letters, digits, underscores, hyphens and dots.")
	}
	if admin && strings.TrimSpace(input.Email) == "" {
		input.Email = input.Username + "@oxicloud.local"
	}
	local, domain, found := strings.Cut(input.Email, "@")
	if !found || local == "" || !strings.Contains(domain, ".") || len(input.Email) > 254 ||
		strings.ContainsAny(input.Email, "<>\"'\\(),;") || strings.Contains(domain, "@") ||
		strings.ContainsFunc(input.Email, func(c rune) bool { return unicode.IsSpace(c) || unicode.IsControl(c) }) {
		return lifecycleInvalid("invalid_email", "Invalid email address.")
	}
	if input.Role == "" {
		input.Role = identity.RoleUser
	}
	if input.Role.Rank() == 0 || input.Quota != nil && (*input.Quota < 0 || *input.Quota >= teamUnlimited) {
		return identity.ErrInvalid
	}
	return nil
}

func (s LifecycleStore) allocation(role identity.AccountRole, override *int64) (int64, error) {
	if override == nil {
		override = s.DefaultUserQuota
		if role == identity.RoleAdmin {
			override = s.DefaultAdminQuota
		}
	}
	if override == nil {
		return 10 << 30, nil
	}
	if *override < 0 || *override >= teamUnlimited {
		return 0, identity.ErrInvalid
	}
	return teamQuotaLimit(*override), nil
}

func (s LifecycleStore) Create(ctx context.Context, p contract.Principal, input identity.CreateAccountInput) (result identity.LifecycleFullUser, err error) {
	cmd := identity.LifecycleCommand{Action: identity.CreateAccount}
	defer func() { auditLifecycle(p, "", cmd.Action, err) }()
	if err = normalizeAccount(&input, true); err != nil {
		return
	}
	authorize := func(actor lifecycleUser) error {
		if actor.role.Rank() <= input.Role.Rank() {
			return lifecycleDenied("does_not_outrank_requested_role")
		}
		if input.External && input.Role != identity.RoleUser {
			return lifecycleInvalid("external_cannot_be_privileged", "External accounts cannot hold a privileged role.")
		}
		return nil
	}
	if err = s.lifecycleTx(ctx, p, cmd, func(_ pgx.Tx, actor, _ lifecycleUser) error {
		return authorize(actor)
	}); err != nil {
		return
	}
	encoded, err := lifecycleHash(input.Password)
	if err != nil {
		return
	}
	limit, err := s.allocation(input.Role, input.Quota)
	if err != nil {
		return
	}
	err = s.lifecycleTx(ctx, p, cmd, func(tx pgx.Tx, actor, _ lifecycleUser) error {
		if err := authorize(actor); err != nil {
			return err
		}
		result, err = provisionAccount(ctx, tx, p.UserID, cmd.Action, input, encoded, limit)
		return err
	})
	if err != nil {
		return identity.LifecycleFullUser{}, err
	}
	return
}

func (s LifecycleStore) RegisterLocal(ctx context.Context, input identity.RegistrationInput) (result identity.LifecyclePublicUser, err error) {
	const action = identity.RegisterAccount
	defer func() { auditLifecycle(contract.Principal{}, "", action, err) }()
	if input.Role != "" && input.Role != identity.RoleUser {
		return result, lifecycleInvalid("invalid_registration_role", "Public registration creates regular accounts only.")
	}
	if input.Password == nil {
		return result, lifecycleError(403, "MagicLinkLoginDisabled", "magic_link_disabled", "Email-only registration requires magic-link login, which is disabled.")
	}
	if err = s.requireRegistration(ctx, s.Pool, input.Email); err != nil {
		return
	}
	newAccount := identity.CreateAccountInput{Email: input.Email, Role: identity.RoleUser}
	if input.Username != nil {
		newAccount.Username = strings.TrimSpace(*input.Username)
		if newAccount.Username == "" {
			return result, lifecycleInvalid("invalid_username", "Username cannot be blank.")
		}
	}
	if err = normalizeAccount(&newAccount, false); err != nil {
		return
	}
	encoded, err := lifecycleHash(*input.Password)
	if err != nil {
		return
	}
	limit, err := s.allocation(identity.RoleUser, nil)
	if err != nil {
		return
	}
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := lifecycleFence(ctx, tx); err != nil {
			return err
		}
		if err := s.requireRegistration(ctx, tx, newAccount.Email); err != nil {
			return err
		}
		full, err := provisionAccount(ctx, tx, "", action, newAccount, encoded, limit)
		result = full.User
		return err
	})
	if err != nil {
		return identity.LifecyclePublicUser{}, err
	}
	return
}

func provisionAccount(ctx context.Context, tx pgx.Tx, actor contract.UserID, action identity.LifecycleAction,
	input identity.CreateAccountInput, password []byte, limit int64) (identity.LifecycleFullUser, error) {
	id := contract.UserID(NewID())
	active := input.Active == nil || *input.Active
	_, err := tx.Exec(ctx, `INSERT INTO oxi_go.users
	  (id,username,email,password,role,active,external,notify_on_share,email_verified_at)
	  VALUES ($1,nullif($2,''),$3,$4,$5,$6,$7,true,CASE WHEN $8 THEN clock_timestamp() END)`,
		id, input.Username, input.Email, password, input.Role, active, input.External, actor != "")
	if err != nil {
		var conflict *pgconn.PgError
		if errors.As(err, &conflict) && conflict.Code == "23505" {
			switch conflict.ConstraintName {
			case "oxi_username":
				if action == identity.RegisterAccount {
					return identity.LifecycleFullUser{}, lifecycleError(409, "UsernameTaken", "username_taken", "Username is already taken")
				}
				return identity.LifecycleFullUser{}, lifecycleError(409, "AlreadyExists", "username_taken", "Username is already taken")
			case "oxi_email":
				if action == identity.RegisterAccount {
					return identity.LifecycleFullUser{}, lifecycleError(409, "EmailTaken", "email_taken", "Email is already registered")
				}
				return identity.LifecycleFullUser{}, lifecycleError(409, "AlreadyExists", "email_taken", "Email is already registered")
			}
		}
		return identity.LifecycleFullUser{}, err
	}
	if input.External {
		limit = 0
	}
	if _, err = tx.Exec(ctx, `INSERT INTO oxi_go.user_quota(id,quota) VALUES ($1,$2)`, id, limit); err != nil {
		return identity.LifecycleFullUser{}, err
	}
	if !input.External {
		if err = provisionPersonalDrive(ctx, tx, actor, id, limit); err != nil {
			return identity.LifecycleFullUser{}, err
		}
	}
	if err = recordLifecycle(ctx, tx, actor, id, action, string(input.Role)); err != nil {
		return identity.LifecycleFullUser{}, err
	}
	return readLifecycleFull(ctx, tx, id)
}

func provisionPersonalDrive(ctx context.Context, tx pgx.Tx, actor, owner contract.UserID, limit int64) error {
	drive, root := NewID(), NewID()
	for _, write := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO oxi_go.drives(id,root_id,name,kind,default_for) VALUES ($1,$2,'Personal','personal',$3)`, []any{drive, root, owner}},
		{`INSERT INTO oxi_go.nodes(id,drive_id,kind,name,owner_id) VALUES ($1,$2,'folder','Personal',$3)`, []any{root, drive, owner}},
		{`INSERT INTO oxi_go.grants(id,node_id,user_id,level,granted_by) VALUES ($1,$2,$3,3,coalesce(nullif($4,'')::uuid,$3))`, []any{NewID(), root, owner, actor}},
		{`INSERT INTO oxi_go.drive_quota(id,quota) VALUES ($1,$2)`, []any{drive, limit}},
	} {
		if _, err := tx.Exec(ctx, write.sql, write.args...); err != nil {
			return err
		}
	}
	return nil
}

func readLifecycleFull(ctx context.Context, tx pgx.Tx, id contract.UserID) (full identity.LifecycleFullUser, err error) {
	u := &full.User
	err = tx.QueryRow(ctx, `SELECT u.id,u.username,u.email,u.role,u.external,u.given_name,u.family_name,u.image,
	  u.active,u.password IS NOT NULL,q.used,coalesce(nullif(q.quota,$2),0),u.preferred_locale,u.email_verified_at,
	  u.created_at,u.updated_at FROM oxi_go.users u JOIN oxi_go.user_quota q ON q.id=u.id WHERE u.id=$1`, id, teamUnlimited).
		Scan(&u.ID, &u.Username, &u.Email, &u.Role, &u.External, &u.Given, &u.Family, &u.Image,
			&full.Active, &full.HasPassword, &full.Used, &full.Quota, &full.Locale, &full.EmailVerifiedAt, &full.Created, &full.Updated)
	full.Created, full.Updated = full.Created.UTC(), full.Updated.UTC()
	return
}
