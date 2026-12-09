CREATE TABLE oxi_go.upload_budget (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    bytes bigint NOT NULL DEFAULT 0 CHECK (bytes >= 0),
    part_slots bigint NOT NULL DEFAULT 0 CHECK (part_slots >= 0),
    sessions bigint NOT NULL DEFAULT 0 CHECK (sessions >= 0)
);
INSERT INTO oxi_go.upload_budget DEFAULT VALUES;

CREATE TABLE oxi_go.upload_sessions (
    id uuid PRIMARY KEY,
    owner_id uuid NOT NULL,
    operation_key uuid NOT NULL,
    fingerprint bytea NOT NULL CHECK (octet_length(fingerprint) = 32),
    folder_id uuid NOT NULL,
    name text NOT NULL CHECK (octet_length(name) BETWEEN 1 AND 255),
    size_bytes bigint NOT NULL CHECK (size_bytes BETWEEN 0 AND 9007199254740991),
    sha256 bytea NOT NULL CHECK (octet_length(sha256) = 32),
    part_size bigint NOT NULL CHECK (part_size BETWEEN 1 AND 9007199254740991),
    part_count bigint GENERATED ALWAYS AS (
        CASE WHEN size_bytes = 0 THEN 0 ELSE 1 + (size_bytes - 1) / part_size END
    ) STORED CHECK (part_count BETWEEN 0 AND 131072),
    conflict text NOT NULL CHECK (conflict IN ('fail', 'keep_both', 'replace')),
    file_id uuid,
    base_version uuid,
    expires_at timestamptz NOT NULL,
    state text NOT NULL DEFAULT 'uploading'
        CHECK (state IN ('uploading', 'committing', 'committed', 'cancelled', 'expired')),
    attempt_token uuid,
    staging_released boolean NOT NULL DEFAULT false,
    UNIQUE (owner_id, operation_key),
    CHECK ((conflict = 'replace' AND file_id IS NOT NULL AND base_version IS NOT NULL)
        OR (conflict <> 'replace' AND file_id IS NULL AND base_version IS NULL)),
    CHECK ((state = 'committing') = (attempt_token IS NOT NULL)),
    CHECK (NOT staging_released OR state IN ('committed', 'cancelled', 'expired'))
);
CREATE INDEX upload_expiry ON oxi_go.upload_sessions (expires_at, id) WHERE NOT staging_released;
CREATE INDEX upload_staging_cleanup ON oxi_go.upload_sessions (id)
    WHERE NOT staging_released AND state IN ('committed', 'cancelled', 'expired');

CREATE TABLE oxi_go.upload_parts (
    upload_id uuid NOT NULL REFERENCES oxi_go.upload_sessions (id),
    part_index bigint NOT NULL CHECK (part_index >= 0),
    size_bytes bigint NOT NULL CHECK (size_bytes > 0),
    sha256 bytea NOT NULL CHECK (octet_length(sha256) = 32),
    PRIMARY KEY (upload_id, part_index)
);

CREATE TABLE oxi_go.upload_attempts (
    upload_id uuid NOT NULL REFERENCES oxi_go.upload_sessions (id),
    token uuid NOT NULL,
    backend text NOT NULL CHECK (backend <> ''),
    object_key text NOT NULL CHECK (object_key <> ''),
    lease_until timestamptz NOT NULL,
    released boolean NOT NULL DEFAULT false,
    PRIMARY KEY (upload_id, token),
    UNIQUE (backend, object_key)
);
ALTER TABLE oxi_go.upload_sessions ADD CONSTRAINT current_upload_attempt
    FOREIGN KEY (id, attempt_token) REFERENCES oxi_go.upload_attempts (upload_id, token);
CREATE INDEX upload_preparation_cleanup ON oxi_go.upload_attempts (lease_until, upload_id)
    WHERE NOT released;
CREATE INDEX upload_preparations_by_upload ON oxi_go.upload_attempts (upload_id, backend, object_key)
    WHERE NOT released;

CREATE TABLE oxi_go.upload_receipts (
    upload_id uuid PRIMARY KEY REFERENCES oxi_go.upload_sessions (id),
    snapshot jsonb NOT NULL CHECK (jsonb_typeof(snapshot) = 'object')
);
