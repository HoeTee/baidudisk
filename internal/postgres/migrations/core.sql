CREATE SCHEMA oxi_go;
CREATE TABLE oxi_go.installation (
  singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
  version integer NOT NULL,
  objects text NOT NULL,
  staging text NOT NULL,
  archives text NOT NULL
);
CREATE TABLE oxi_go.policy_fence (singleton boolean PRIMARY KEY CHECK (singleton));
INSERT INTO oxi_go.policy_fence VALUES (true);
CREATE TABLE oxi_go.users (
  id uuid PRIMARY KEY,
  username text NOT NULL,
  email text NOT NULL,
  password bytea NOT NULL CHECK (octet_length(password)=48),
  role text NOT NULL CHECK (role IN ('owner','admin','user')),
  active boolean NOT NULL DEFAULT true,
  external boolean NOT NULL DEFAULT false
);
CREATE UNIQUE INDEX oxi_username ON oxi_go.users (lower(username));
CREATE UNIQUE INDEX oxi_email ON oxi_go.users (lower(email));
CREATE TABLE oxi_go.sessions (
  id uuid PRIMARY KEY,
  user_id uuid NOT NULL REFERENCES oxi_go.users,
  token bytea NOT NULL UNIQUE CHECK (octet_length(token)=32),
  refresh bytea NOT NULL UNIQUE CHECK (octet_length(refresh)=32),
  csrf bytea NOT NULL CHECK (octet_length(csrf)=32),
  scopes text[] NOT NULL,
  expires_at timestamptz NOT NULL,
  access_expires_at timestamptz NOT NULL,
  revoked boolean NOT NULL DEFAULT false
);
CREATE TABLE oxi_go.drives (
  id uuid PRIMARY KEY,
  root_id uuid NOT NULL UNIQUE,
  name text NOT NULL,
  kind text NOT NULL CHECK (kind IN ('personal','shared')),
  default_for uuid UNIQUE REFERENCES oxi_go.users,
  writable boolean NOT NULL DEFAULT true,
  downloadable boolean NOT NULL DEFAULT true,
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE oxi_go.objects (
  backend text NOT NULL,
  key uuid NOT NULL,
  size bigint NOT NULL CHECK (size>=0),
  sha256 bytea NOT NULL CHECK (octet_length(sha256)=32),
  deleting boolean NOT NULL DEFAULT false,
  PRIMARY KEY (backend,key)
);
CREATE TABLE oxi_go.nodes (
  id uuid PRIMARY KEY,
  drive_id uuid NOT NULL REFERENCES oxi_go.drives,
  parent_id uuid,
  kind text NOT NULL CHECK (kind IN ('file','folder')),
  name text COLLATE "C" NOT NULL,
  owner_id uuid NOT NULL REFERENCES oxi_go.users,
  current_version uuid,
  trashed boolean NOT NULL DEFAULT false,
  created_at timestamptz NOT NULL DEFAULT now(),
  modified_at timestamptz NOT NULL DEFAULT now(),
  UNIQUE (id, drive_id),
  FOREIGN KEY (parent_id,drive_id) REFERENCES oxi_go.nodes (id,drive_id),
  CHECK ((kind='file')=(current_version IS NOT NULL)),
  CHECK (parent_id IS NOT NULL OR kind='folder')
);
CREATE UNIQUE INDEX oxi_live_slot ON oxi_go.nodes(parent_id,name) WHERE NOT trashed;
CREATE UNIQUE INDEX oxi_drive_root ON oxi_go.nodes(drive_id) WHERE parent_id IS NULL;
ALTER TABLE oxi_go.drives ADD FOREIGN KEY (root_id,id) REFERENCES oxi_go.nodes(id,drive_id) DEFERRABLE INITIALLY DEFERRED;
CREATE TABLE oxi_go.versions (
  id uuid PRIMARY KEY,
  file_id uuid NOT NULL REFERENCES oxi_go.nodes,
  backend text NOT NULL,
  object_key uuid NOT NULL,
  mime text NOT NULL,
  UNIQUE (file_id,id),
  FOREIGN KEY (backend,object_key) REFERENCES oxi_go.objects
);
ALTER TABLE oxi_go.nodes ADD FOREIGN KEY (id,current_version) REFERENCES oxi_go.versions(file_id,id) DEFERRABLE INITIALLY DEFERRED;
CREATE INDEX oxi_version_object ON oxi_go.versions(backend,object_key);
CREATE TABLE oxi_go.object_pins (
  kind text NOT NULL CHECK (kind IN ('upload','archive','original')),
  holder uuid NOT NULL,
  backend text NOT NULL,
  object_key uuid NOT NULL,
  PRIMARY KEY (kind,holder,backend,object_key),
  FOREIGN KEY (backend,object_key) REFERENCES oxi_go.objects
);
CREATE INDEX oxi_pinned_object ON oxi_go.object_pins(backend,object_key);
CREATE TABLE oxi_go.user_quota (
  id uuid PRIMARY KEY REFERENCES oxi_go.users,
  used bigint NOT NULL DEFAULT 0,
  quota bigint NOT NULL DEFAULT 1099511627776,
  CHECK (used>=0 AND used<=quota)
);
CREATE TABLE oxi_go.drive_quota (
  id uuid PRIMARY KEY REFERENCES oxi_go.drives,
  used bigint NOT NULL DEFAULT 0,
  quota bigint NOT NULL DEFAULT 1099511627776,
  CHECK (used>=0 AND used<=quota)
);
CREATE TABLE oxi_go.groups (id uuid PRIMARY KEY);
CREATE TABLE oxi_go.members (
  user_id uuid REFERENCES oxi_go.users,
  group_id uuid REFERENCES oxi_go.groups,
  PRIMARY KEY (user_id,group_id)
);
CREATE TABLE oxi_go.grants (
  id uuid PRIMARY KEY,
  node_id uuid NOT NULL REFERENCES oxi_go.nodes,
  user_id uuid REFERENCES oxi_go.users,
  group_id uuid REFERENCES oxi_go.groups,
  level integer NOT NULL CHECK (level BETWEEN 1 AND 3),
  expires_at timestamptz,
  CHECK (num_nonnulls(user_id,group_id)=1)
);
CREATE UNIQUE INDEX oxi_user_grant ON oxi_go.grants(node_id,user_id) WHERE user_id IS NOT NULL;
CREATE UNIQUE INDEX oxi_group_grant ON oxi_go.grants(node_id,group_id) WHERE group_id IS NOT NULL;
CREATE INDEX oxi_user_grant_lookup ON oxi_go.grants(user_id,node_id) WHERE user_id IS NOT NULL;
CREATE INDEX oxi_group_grant_lookup ON oxi_go.grants(group_id,node_id) WHERE group_id IS NOT NULL;

CREATE FUNCTION oxi_go.permission(target uuid, actor uuid, drive uuid, original boolean)
RETURNS integer LANGUAGE sql STABLE SET search_path = pg_catalog AS $$
 WITH RECURSIVE lineage AS (
  SELECT id,parent_id,trashed FROM oxi_go.nodes WHERE id=target
  UNION ALL
  SELECT n.id,n.parent_id,n.trashed FROM oxi_go.nodes n JOIN lineage a ON a.parent_id=n.id
 ),
 levels AS (
  SELECT g.level FROM lineage a JOIN oxi_go.grants g ON g.node_id=a.id
  WHERE (g.user_id=actor OR EXISTS(SELECT FROM oxi_go.members m WHERE m.group_id=g.group_id AND m.user_id=actor))
    AND (g.expires_at IS NULL OR g.expires_at>statement_timestamp())
 )
 SELECT CASE WHEN original AND NOT downloadable OR EXISTS(SELECT FROM lineage WHERE trashed) THEN 0
             WHEN NOT writable THEN least(coalesce((SELECT max(level) FROM levels),0),1)
             ELSE coalesce((SELECT max(level) FROM levels),0) END
 FROM oxi_go.drives WHERE id=drive
$$;
