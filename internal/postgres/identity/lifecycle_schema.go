package identity

// LifecycleSchemaSQL follows the frozen R3I1 migration, which owns the user
// identity and team quota columns used here.
const LifecycleSchemaSQL = `
CREATE UNIQUE INDEX oxi_single_server_owner ON oxi_go.users ((true)) WHERE role='owner';
ALTER TABLE oxi_go.users ADD CONSTRAINT oxi_owner_eligible
  CHECK (role<>'owner' OR (active AND NOT external AND coalesce(length(btrim(username)),0)>0)),
  ADD CONSTRAINT oxi_external_role CHECK (NOT external OR role='user'),
  ADD COLUMN email_verified_at timestamptz;

ALTER TABLE oxi_go.user_quota DROP CONSTRAINT user_quota_nonnegative,
  ADD CONSTRAINT user_quota_nonnegative CHECK (used>=0 AND quota>=0);

CREATE TABLE oxi_go.registration_policy (
  singleton boolean PRIMARY KEY CHECK (singleton),
  enabled boolean NOT NULL DEFAULT false
);
INSERT INTO oxi_go.registration_policy (singleton) VALUES (true);

CREATE TABLE oxi_go.account_actions (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  occurred_at timestamptz NOT NULL DEFAULT clock_timestamp(),
  actor_id uuid,
  target_id uuid,
  action text NOT NULL,
  new_value text
);
`
