CREATE TABLE oxi_go.operation_events (
    event_id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    occurred_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    writer_xid xid8 NOT NULL DEFAULT pg_current_xact_id(),
    actor_kind text NOT NULL CHECK (actor_kind IN ('user', 'share')),
    actor_id uuid NOT NULL,
    actor_name text CHECK (octet_length(actor_name) <= 1024),
    action text NOT NULL CHECK (action IN (
        'upload_committed', 'content_replaced', 'version_restored',
        'moved', 'renamed', 'copied', 'trashed', 'restored', 'purged',
        'drive_created', 'drive_updated', 'drive_deleted', 'group_created', 'group_updated', 'group_deleted',
        'membership_changed', 'quota_changed', 'grant_changed', 'grant_revoked',
        'share_created', 'share_updated', 'share_revoked', 'download_started'
    )),
    drive_id uuid,
    target_kind text NOT NULL CHECK (target_kind IN ('file', 'folder', 'archive', 'drive', 'group', 'user', 'grant', 'share')),
    target_id uuid NOT NULL,
    target_name text CHECK (octet_length(target_name) <= 1024),
    operation_id uuid NOT NULL,
    parent_before_id uuid,
    parent_after_id uuid,
    file_id uuid,
    version_id uuid,
    fingerprint bytea NOT NULL CHECK (octet_length(fingerprint) = 32),
    UNIQUE (actor_kind, actor_id, action, operation_id, target_kind, target_id),
    CHECK (actor_kind <> 'share' OR (actor_name IS NULL AND action = 'download_started')),
    CHECK (target_kind NOT IN ('file', 'folder', 'grant', 'share', 'drive') OR drive_id IS NOT NULL),
    CHECK (target_kind <> 'drive' OR drive_id = target_id),
    CHECK (target_kind <> 'file' OR (file_id IS NOT NULL AND file_id = target_id)),
    CHECK (version_id IS NULL OR file_id IS NOT NULL),
    CHECK (action NOT IN ('upload_committed', 'content_replaced', 'version_restored') OR (target_kind = 'file' AND version_id IS NOT NULL)),
    CHECK (action <> 'download_started' OR (target_kind = 'file' AND version_id IS NOT NULL) OR target_kind = 'archive')
);

CREATE INDEX operation_events_order ON oxi_go.operation_events (occurred_at DESC, event_id DESC);
CREATE INDEX operation_events_actor ON oxi_go.operation_events (actor_kind, actor_id, occurred_at DESC, event_id DESC);
CREATE INDEX operation_events_action ON oxi_go.operation_events (action, occurred_at DESC, event_id DESC);
CREATE INDEX operation_events_drive ON oxi_go.operation_events (drive_id, occurred_at DESC, event_id DESC);
CREATE INDEX operation_events_changes ON oxi_go.operation_events (occurred_at DESC, event_id DESC) INCLUDE (file_id, actor_id)
    WHERE actor_kind = 'user' AND action IN ('upload_committed', 'content_replaced', 'version_restored');
CREATE INDEX operation_events_changes_actor ON oxi_go.operation_events (actor_id, occurred_at DESC, event_id DESC) INCLUDE (file_id)
    WHERE actor_kind = 'user' AND action IN ('upload_committed', 'content_replaced', 'version_restored');
