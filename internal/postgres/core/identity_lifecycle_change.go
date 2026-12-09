package core

import (
	"context"
	"log/slog"
	"strconv"
	"strings"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/AtalayaLabs/OxiCloud/internal/identity"
	"github.com/jackc/pgx/v5"
)

func (s LifecycleStore) ChangeAccount(ctx context.Context, p contract.Principal, cmd identity.LifecycleCommand) (result any, err error) {
	if cmd.Action == identity.UpgradeAccount && p.Kind == contract.ExternalUser && s.Providers != nil {
		return s.Providers().UpgradeExternal(ctx, p, cmd.Password)
	}

	if cmd.Action == identity.UpgradeAccount {
		cmd.Target = p.UserID
	}
	defer func() { auditLifecycle(p, cmd.Target, cmd.Action, err) }()
	if cmd.Target == "" && cmd.Action != identity.SetRegistration {
		return nil, identity.ErrInvalid
	}
	var encoded []byte
	if cmd.Action == identity.ResetAccount || cmd.Action == identity.UpgradeAccount {
		err = s.lifecycleTx(ctx, p, cmd, func(tx pgx.Tx, _ lifecycleUser, target lifecycleUser) error {
			if cmd.Action == identity.UpgradeAccount {
				return s.canSelfUpgrade(ctx, tx, target, cmd.Password)
			}
			return nil
		})
		if err != nil {
			return
		}
		encoded, err = lifecycleHash(cmd.Password)
		if err != nil {
			return
		}
	}
	err = s.lifecycleTx(ctx, p, cmd, func(tx pgx.Tx, _, target lifecycleUser) error {
		var changeErr error
		result, changeErr = s.applyLifecycle(ctx, tx, p.UserID, cmd, target, encoded)
		return changeErr
	})
	if err != nil {
		return nil, err
	}
	if cmd.Action == identity.TransferOwnership {
		slog.Info("server ownership transferred", "target", "audit", "event", "server_owner.transferred",
			"from_user_id", p.UserID, "to_user_id", cmd.Target)
	}
	return
}

func (s LifecycleStore) applyLifecycle(ctx context.Context, tx pgx.Tx, actorID contract.UserID,
	cmd identity.LifecycleCommand, target lifecycleUser, password []byte) (any, error) {
	own := actorID == cmd.Target
	switch cmd.Action {
	case identity.SetAccountActive:
		if own && !cmd.Enabled {
			return nil, lifecycleInvalid("self_target", "You cannot deactivate your own account.")
		}
		if target.active == cmd.Enabled {
			return nil, nil
		}
		if _, err := tx.Exec(ctx, `UPDATE oxi_go.users SET active=$2,updated_at=clock_timestamp() WHERE id=$1`, cmd.Target, cmd.Enabled); err != nil {
			return nil, err
		}
		return nil, finishAccountChange(ctx, tx, actorID, cmd, strconv.FormatBool(cmd.Enabled))
	case identity.SetAccountRole:
		if own {
			return nil, lifecycleInvalid("self_target", "You cannot change your own role.")
		}
		if cmd.Role != identity.RoleAdmin && cmd.Role != identity.RoleUser {
			return nil, lifecycleInvalid("unassignable_role", "Assign a user or admin role here. Use transfer-ownership to change the owner.")
		}
		if target.external && cmd.Role == identity.RoleAdmin {
			return nil, lifecycleInvalid("external_cannot_be_privileged", "External accounts cannot hold a privileged role. Promote the user to internal first.")
		}
		if target.role == cmd.Role {
			return nil, nil
		}
		if _, err := tx.Exec(ctx, `UPDATE oxi_go.users SET role=$2,updated_at=clock_timestamp() WHERE id=$1`, cmd.Target, cmd.Role); err != nil {
			return nil, err
		}
		return nil, finishAccountChange(ctx, tx, actorID, cmd, string(cmd.Role))
	case identity.ResetAccount:
		if _, err := tx.Exec(ctx, `UPDATE oxi_go.users SET password=$2,force_password_change=true,updated_at=clock_timestamp() WHERE id=$1`, cmd.Target, password); err != nil {
			return nil, err
		}
		return nil, finishAccountChange(ctx, tx, actorID, cmd, "")
	case identity.TransferOwnership:
		if own {
			return nil, lifecycleInvalid("self_target", "You already own this instance.")
		}
		if target.external {
			return nil, lifecycleInvalid("target_external", "Ownership cannot be transferred to an external account.")
		}
		if !target.active {
			return nil, lifecycleInvalid("target_inactive", "Ownership cannot be transferred to a deactivated account.")
		}
		if target.username == nil || strings.TrimSpace(*target.username) == "" {
			return nil, lifecycleInvalid("target_no_username", "Ownership cannot be transferred to an account with no username.")
		}
		if _, err := tx.Exec(ctx, `UPDATE oxi_go.users SET role='admin',updated_at=clock_timestamp() WHERE id=$1`, actorID); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(ctx, `UPDATE oxi_go.users SET role='owner',updated_at=clock_timestamp() WHERE id=$1`, cmd.Target); err != nil {
			return nil, err
		}
		if err := revokeLifecycleSessions(ctx, tx, actorID); err != nil {
			return nil, err
		}
		return nil, finishAccountChange(ctx, tx, actorID, cmd, string(identity.RoleOwner))
	case identity.PromoteAccount:
		if !target.external {
			return nil, alreadyInternal("Conflict")
		}
		return nil, lifecycleInvalid("no_login_path", "Cannot promote: magic-link login is disabled on this deployment, so the user would have no login path.")
	case identity.UpgradeAccount:
		return s.upgradeLocalAccount(ctx, tx, actorID, cmd, target, password)
	case identity.DeleteAccount:
		if own {
			return nil, lifecycleInvalid("self_target", "You cannot delete your own account.")
		}
		return nil, lifecycleError(409, "AccountDispositionRequired", "account_disposition_required",
			"Account deletion requires coordinated disposition of files, retained versions, transfers, archives and grants. Deactivation preserves the account and its data.")
	case identity.SetRegistration:
		if s.DisableRegistration && cmd.Enabled {
			return nil, lifecycleDenied("registration_disabled_by_configuration")
		}
		tag, err := tx.Exec(ctx, `UPDATE oxi_go.registration_policy SET enabled=$1 WHERE singleton AND enabled<>$1`, cmd.Enabled)
		if err != nil || tag.RowsAffected() == 0 {
			return nil, err
		}
		return nil, recordLifecycle(ctx, tx, actorID, "", cmd.Action, strconv.FormatBool(cmd.Enabled))
	default:
		return nil, identity.ErrInvalid
	}
}

func finishAccountChange(ctx context.Context, tx pgx.Tx, actor contract.UserID, cmd identity.LifecycleCommand, value string) error {
	if err := revokeLifecycleSessions(ctx, tx, cmd.Target); err != nil {
		return err
	}
	return recordLifecycle(ctx, tx, actor, cmd.Target, cmd.Action, value)
}

func alreadyInternal(key string) error {
	return lifecycleError(409, key, "already_internal", "Account is already internal")
}

func (s LifecycleStore) canSelfUpgrade(ctx context.Context, tx pgx.Tx, target lifecycleUser, password string) error {
	if err := s.requireRegistration(ctx, tx, target.email); err != nil {
		return err
	}
	if !target.external {
		return alreadyInternal("AlreadyInternal")
	}
	if password == "" {
		return lifecycleError(400, "PasswordRequired", "password_required", "Password is required when magic-link login is disabled.")
	}
	return nil
}

func (s LifecycleStore) upgradeLocalAccount(ctx context.Context, tx pgx.Tx, actorID contract.UserID,
	cmd identity.LifecycleCommand, target lifecycleUser, password []byte) (identity.LifecycleSelfUser, error) {
	var me identity.LifecycleSelfUser
	if err := s.canSelfUpgrade(ctx, tx, target, cmd.Password); err != nil {
		return me, err
	}
	limit, err := s.allocation(identity.RoleUser, nil)
	if err != nil {
		return me, err
	}
	err = tx.QueryRow(ctx, `UPDATE oxi_go.users SET external=false,password=$2,force_password_change=false,updated_at=clock_timestamp()
	  WHERE id=$1 RETURNING ui_preferences,notify_on_share`, actorID, password).Scan(&me.Preferences, &me.Notify)
	if err != nil {
		return me, err
	}
	if _, err = tx.Exec(ctx, `UPDATE oxi_go.user_quota SET quota=$2 WHERE id=$1`, actorID, limit); err != nil {
		return me, err
	}
	if err = provisionPersonalDrive(ctx, tx, actorID, actorID, limit); err != nil {
		return me, err
	}
	if err = finishAccountChange(ctx, tx, actorID, cmd, "internal"); err != nil {
		return me, err
	}
	me.Full, err = readLifecycleFull(ctx, tx, actorID)
	me.CanEditImage = true
	return me, err
}
