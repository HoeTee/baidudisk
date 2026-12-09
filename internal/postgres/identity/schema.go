package identity

const SchemaSQL = `
ALTER TABLE oxi_go.users
  ADD COLUMN IF NOT EXISTS created_at timestamptz NOT NULL DEFAULT statement_timestamp();
ALTER TABLE oxi_go.users
  ADD COLUMN given_name text,
  ADD COLUMN family_name text,
  ADD COLUMN image text,
  ADD COLUMN preferred_locale text,
  ADD COLUMN ui_preferences jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(ui_preferences)='object'),
  ADD COLUMN notify_on_share boolean NOT NULL DEFAULT false,
  ADD COLUMN force_password_change boolean NOT NULL DEFAULT false,
  ADD COLUMN updated_at timestamptz NOT NULL DEFAULT statement_timestamp();
ALTER TABLE oxi_go.sessions ADD COLUMN created_at timestamptz;
-- V1 fixed refresh expiry at issuance plus one day.
UPDATE oxi_go.sessions SET created_at=expires_at-interval '24 hours';
ALTER TABLE oxi_go.sessions ALTER COLUMN created_at SET DEFAULT clock_timestamp(),
  ALTER COLUMN created_at SET NOT NULL;
CREATE INDEX oxi_identity_user_sessions ON oxi_go.sessions (user_id, id) WHERE NOT revoked;
CREATE INDEX oxi_identity_recent_sessions ON oxi_go.sessions (created_at DESC, id);
CREATE INDEX oxi_identity_recent_user_sessions ON oxi_go.sessions (user_id, created_at DESC, id);
`
