CREATE EXTENSION IF NOT EXISTS pg_trgm;

ALTER TABLE oxi_go.groups
  ADD COLUMN name text,
  ADD COLUMN description text,
  ADD COLUMN created_at timestamptz NOT NULL DEFAULT statement_timestamp(),
  ADD COLUMN updated_at timestamptz NOT NULL DEFAULT statement_timestamp();
UPDATE oxi_go.groups SET name = id::text;
CREATE UNIQUE INDEX oxi_group_name ON oxi_go.groups (lower(coalesce(name,id::text)));
CREATE INDEX oxi_group_name_search ON oxi_go.groups USING gin (lower(coalesce(name,id::text)) gin_trgm_ops);

ALTER TABLE oxi_go.users ADD COLUMN created_at timestamptz NOT NULL DEFAULT statement_timestamp();
CREATE INDEX oxi_team_username_search ON oxi_go.users USING gin (lower(username) gin_trgm_ops) WHERE active AND NOT external;
CREATE INDEX oxi_team_email_search ON oxi_go.users USING gin (lower(email) gin_trgm_ops) WHERE active AND NOT external;

-- The existing members relation remains the effective projection consumed by
-- both transfer authorization and the existing drive listing.
CREATE TABLE oxi_go.team_direct_members (
  group_id uuid REFERENCES oxi_go.groups,
  user_id uuid REFERENCES oxi_go.users,
  PRIMARY KEY (group_id,user_id)
);
INSERT INTO oxi_go.team_direct_members(group_id,user_id) SELECT group_id,user_id FROM oxi_go.members;
CREATE TABLE oxi_go.team_group_edges (
  parent_id uuid REFERENCES oxi_go.groups,
  child_id uuid REFERENCES oxi_go.groups,
  PRIMARY KEY (parent_id,child_id),
  CHECK (parent_id<>child_id)
);
CREATE INDEX oxi_team_group_child ON oxi_go.team_group_edges (child_id,parent_id);
CREATE INDEX oxi_team_effective_group ON oxi_go.members (group_id,user_id);

ALTER TABLE oxi_go.grants
  ADD COLUMN granted_at timestamptz NOT NULL DEFAULT statement_timestamp(),
  ADD COLUMN granted_by uuid REFERENCES oxi_go.users;
UPDATE oxi_go.grants g SET granted_by=n.owner_id
FROM oxi_go.nodes n JOIN oxi_go.drives d ON n.id=d.root_id
WHERE n.id=g.node_id AND d.kind='personal' AND d.default_for=g.user_id AND n.owner_id=g.user_id;

-- Existing caps and usage are preserved. A smaller cap may freeze new
-- publications while reads and committed bytes remain intact.
ALTER TABLE oxi_go.drive_quota DROP CONSTRAINT drive_quota_check,
  ADD CONSTRAINT drive_quota_nonnegative CHECK (used>=0 AND quota>0);
ALTER TABLE oxi_go.user_quota DROP CONSTRAINT user_quota_check,
  ADD CONSTRAINT user_quota_nonnegative CHECK (used>=0 AND quota>0);
