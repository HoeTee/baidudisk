ALTER TABLE oxi_go.drives
  ADD COLUMN forbid_public_links boolean NOT NULL DEFAULT false,
  ADD COLUMN require_public_link_password boolean NOT NULL DEFAULT false,
  ADD COLUMN max_public_link_days integer CHECK (max_public_link_days > 0);

CREATE TABLE oxi_go.public_links (
  id uuid PRIMARY KEY,
  token text NOT NULL UNIQUE CHECK (length(token) BETWEEN 16 AND 128),
  item_id uuid NOT NULL,
  item_type text NOT NULL CHECK (item_type IN ('file', 'folder')),
  label text CHECK (octet_length(label) BETWEEN 1 AND 1024),
  drive_id uuid NOT NULL,
  creator_id uuid NOT NULL REFERENCES oxi_go.users,
  password_hash bytea,
  password_revision bigint NOT NULL DEFAULT 0,
  preview_only boolean NOT NULL DEFAULT false,
  created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
  expiry_set_at timestamptz NOT NULL DEFAULT clock_timestamp(),
  expires_at timestamptz,
  revoked_at timestamptz,
  access_count bigint NOT NULL DEFAULT 0 CHECK (access_count >= 0),
  max_downloads bigint CHECK (max_downloads BETWEEN 1 AND 4294967295),
  download_count bigint NOT NULL DEFAULT 0 CHECK (download_count >= 0)
);
CREATE INDEX public_links_owner ON oxi_go.public_links(creator_id, created_at DESC, id) WHERE revoked_at IS NULL;
CREATE INDEX public_links_owner_item ON oxi_go.public_links(creator_id, item_id, item_type) WHERE revoked_at IS NULL;

CREATE TABLE oxi_go.public_visits (
  id uuid PRIMARY KEY,
  link_id uuid NOT NULL REFERENCES oxi_go.public_links,
  browser_id uuid NOT NULL,
  password_revision bigint NOT NULL,
  expires_at timestamptz NOT NULL,
  UNIQUE (link_id, browser_id, password_revision)
);
CREATE INDEX public_visits_expiry ON oxi_go.public_visits(expires_at, id);

CREATE TABLE oxi_go.public_download_intents (
  id uuid PRIMARY KEY,
  session_id uuid NOT NULL REFERENCES oxi_go.public_visits ON DELETE CASCADE,
  client_key uuid,
  file_id uuid,
  version_id uuid,
  archive_id uuid,
  archive_digest bytea,
  expires_at timestamptz NOT NULL,
  admitted_at timestamptz,
  UNIQUE (session_id, client_key),
  CHECK ((file_id IS NOT NULL AND version_id IS NOT NULL AND archive_id IS NULL AND archive_digest IS NULL)
      OR (file_id IS NULL AND version_id IS NULL AND archive_id IS NOT NULL
          AND archive_digest IS NOT NULL AND octet_length(archive_digest) = 32))
);
CREATE INDEX public_download_intents_expiry ON oxi_go.public_download_intents(expires_at, id);
