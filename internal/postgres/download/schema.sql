CREATE TABLE oxi_go.archive_jobs (
    id uuid PRIMARY KEY,
    owner_id uuid NOT NULL,
    idempotency_key uuid NOT NULL,
    fingerprint bytea NOT NULL CHECK (octet_length(fingerprint) = 32),
    principal jsonb NOT NULL,
    manifest jsonb NOT NULL,
    state text NOT NULL CHECK (state IN ('queued', 'preparing', 'ready', 'failed', 'expired')),
    expires_at timestamptz NOT NULL,
    reserved_bytes bigint NOT NULL CHECK (reserved_bytes > 0),
    artifact_size bigint,
    artifact_sha256 bytea,
    sources_held boolean NOT NULL DEFAULT true,
    cleaned boolean NOT NULL DEFAULT false,
    UNIQUE (owner_id, idempotency_key),
    CHECK ((state = 'ready') = (artifact_size IS NOT NULL)),
    CHECK ((artifact_size IS NULL) = (artifact_sha256 IS NULL)),
    CHECK (artifact_size BETWEEN 22 AND reserved_bytes),
    CHECK (octet_length(artifact_sha256) = 32),
    CHECK (NOT cleaned OR (NOT sources_held AND state IN ('failed', 'expired')))
);

CREATE INDEX archive_jobs_pending ON oxi_go.archive_jobs (expires_at, id)
    WHERE state = 'queued';
CREATE INDEX archive_jobs_workspace ON oxi_go.archive_jobs (expires_at, id)
    WHERE NOT cleaned;
