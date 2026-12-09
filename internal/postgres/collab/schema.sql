CREATE TABLE oxi_go.edit_stages (
    id uuid PRIMARY KEY,
    expires_at timestamptz NOT NULL
);
CREATE INDEX edit_stages_expiry ON oxi_go.edit_stages(expires_at);

CREATE TABLE oxi_go.collab_documents (
    id uuid PRIMARY KEY,
    file_id uuid NOT NULL REFERENCES oxi_go.nodes(id) ON DELETE CASCADE,
    version_id uuid NOT NULL REFERENCES oxi_go.versions(id) ON DELETE CASCADE,
    snapshot bytea NOT NULL,
    dirty boolean NOT NULL DEFAULT false,
    UNIQUE (file_id, version_id)
);

CREATE TABLE oxi_go.wopi_locks (
    file_id uuid PRIMARY KEY REFERENCES oxi_go.nodes(id) ON DELETE CASCADE,
    lock_id text NOT NULL,
    launch_id uuid NOT NULL,
    session_id uuid NOT NULL REFERENCES oxi_go.sessions(id) ON DELETE CASCADE,
    version_id uuid NOT NULL REFERENCES oxi_go.versions(id) ON DELETE CASCADE,
    expires_at timestamptz NOT NULL
);
