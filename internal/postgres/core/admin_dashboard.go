package core

import (
	"context"
	"encoding/json"

	"github.com/AtalayaLabs/OxiCloud/internal/contract"
	"github.com/jackc/pgx/v5"
)

type AdminDashboard struct {
	TotalUsers          int64           `json:"total_users"`
	ActiveUsers         int64           `json:"active_users"`
	AdminUsers          int64           `json:"admin_users"`
	ExternalUsers       int64           `json:"external_users"`
	OnlineUsers         int64           `json:"online_users"`
	OnlineSessions      int64           `json:"online_sessions"`
	ActiveWSSessions    int             `json:"active_ws_sessions"`
	ServerVersion       string          `json:"server_version"`
	DriveUsage          json.RawMessage `json:"drive_usage"`
	OIDCConfigured      bool            `json:"oidc_configured"`
	RegistrationEnabled *bool           `json:"registration_enabled,omitempty"`
	UsersOver80Percent  int64           `json:"users_over_80_percent"`
	UsersOverQuota      int64           `json:"users_over_quota"`
}

func (s LifecycleStore) Dashboard(ctx context.Context, principal contract.Principal) (result AdminDashboard, err error) {
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := s.RequireServerAdmin(ctx, tx, principal); err != nil {
			return err
		}
		if !s.DisableRegistration {
			enabled, err := s.registrationEnabled(ctx, tx)
			if err != nil {
				return err
			}
			result.RegistrationEnabled = &enabled
		}
		if err := tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE NOT external),
		  count(*) FILTER (WHERE active AND NOT external), count(*) FILTER (WHERE role IN ('admin','owner')),
		  count(*) FILTER (WHERE external),
		  count(*) FILTER (WHERE NOT external AND quota>0 AND quota<$1 AND used::numeric*5>=quota::numeric*4),
		  count(*) FILTER (WHERE NOT external AND quota>0 AND quota<$1 AND used>=quota)
		  FROM oxi_go.users JOIN oxi_go.user_quota USING(id)`, teamUnlimited).
			Scan(&result.TotalUsers, &result.ActiveUsers, &result.AdminUsers, &result.ExternalUsers,
				&result.UsersOver80Percent, &result.UsersOverQuota); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT count(DISTINCT user_id),count(*)
		  FROM oxi_go.sessions s JOIN oxi_go.users u ON u.id=s.user_id
		  WHERE u.active AND NOT u.external AND NOT s.revoked AND s.expires_at>statement_timestamp()
		    AND s.access_expires_at>statement_timestamp()+interval '10 minutes'`).
			Scan(&result.OnlineUsers, &result.OnlineSessions); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT coalesce(json_agg(row ORDER BY kind),'[]'::json) FROM (
		  SELECT kind,sum(used) AS used_bytes,sum(quota) FILTER (WHERE quota<$1) AS capped_quota_bytes,
		    count(*) FILTER (WHERE quota=$1) AS unlimited_count,count(*) FILTER (WHERE quota<$1) AS capped_count
		  FROM oxi_go.drives JOIN oxi_go.drive_quota USING(id) GROUP BY kind
		) AS row`, teamUnlimited).Scan(&result.DriveUsage)
	})
	return
}
