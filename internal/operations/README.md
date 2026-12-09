# Product operation records

Operation records answer who performed a successful product operation, what it affected, and when PostgreSQL recorded it. Browser administrators can query and export the ledger. Changes projects content touches for the caller's currently visible files.

## Recording a successful operation

Register `pgoperations.Schema` once after the shared `oxi_go` catalog migration and before opening the routes. Preserve the installation version and upgrade checks owned by the composition root. The event table is append-only. Its identifiers are historical values without catalog foreign keys, so deleting a drive, file, grant, or user preserves existing records. Start recording from the integrated release. Backfill requires a separately verified source of historical operations.

Use `pgoperations.Record(ctx, tx, operations.Append{…})` inside the transaction that publishes the product change. Take the existing session, policy, quota, node, transfer and object locks in their existing order. Call the recorder after the mutation has a concrete successful result and its relevant IDs. Any append or commit failure must prevent the mutation from reporting success. Continue to emit authorization and authentication denials through the existing structured audit paths. A failure, no-op, or rolled-back transaction contributes no ledger row.

The unique key is `(actor_kind, actor_id, action, operation_id, target_kind, target_id)`. Use the original, validated operation identity on retry. The producer hashes the normalized, nonsecret command semantics into a `Fingerprint`, with stable field order and explicit absent values. The recorder compares that fingerprint and the non-label metadata when the unique key already exists. An exact replay leaves the first row, timestamp and display labels in place. A semantic conflict returns `operations.ErrConflict`. Roll back the owning transaction and use the owner's `409 idempotency_conflict` mapping where appropriate. At PostgreSQL's default `READ COMMITTED`, a competing same-key insert can wait for the first writer. If the winner rolls back, the surviving transaction can insert. If a higher isolation level returns a serialization error, retry the entire owning transaction according to its existing policy. An uncertain commit is resolved by recovering the operation's durable receipt or admitted intent using the same operation identity.

Recorder deduplication is separate from product mutation idempotency. The operation owner still has to lock and check the receipt or apply an expected-version or equivalent guard before mutating. Preserve the normalized declaration and return the committed result on replay. A batch can use one operation UUID across distinct targets. If a group command changes multiple subjects of one group, give each successful membership item its own durable child command UUID. Retries must recover the same child IDs. When a scope spans a drive and a file, record the drive associated with the committed result. A cross-drive move fingerprints the source drive and source and destination folders even though the row's drive is the destination.

| Owner | Event fields and call site |
| --- | --- |
| Upload and replacement | `upload_committed` for a new head, `content_replaced` for a replacement, including a successful editor save. Use the upload session UUID for resumable publication. In the completion transaction, reuse its validated declaration or fingerprint and the published file, drive, parent and new version. Completion replay returns the stored receipt. |
| History | `version_restored` with the file and newly published version. Fingerprint the observed base and selected source version. Record after the authorized CAS and quota adjustment in the restore transaction. R3F reuses `PublishUpload` internally. Carry the action/owner at the call site so that restore writes only the history event. |
| File operations | `moved`, `renamed`, `copied`, `trashed`, `restored`, `purged`. Target the affected file or folder, with the new target on copy and parents before and after where applicable. Capture the identifiers before deleting catalog rows for permanent purge. Emit a row for each eligible successful batch item. |
| Teams and quotas | `drive_created`, `drive_updated`, `drive_deleted`, `group_created`, `group_updated`, `group_deleted`, `membership_changed`, `quota_changed`, `grant_changed`, `grant_revoked`. Record a real policy, quota, membership or grant change under the existing policy fence. A drive target uses its own drive ID. A group or user quota with no single owning drive leaves `drive_id` null. For an individual drive membership represented by a grant, use the durable grant UUID as target. |
| Shares | `share_created`, `share_updated`, `share_revoked`. Target the share's internal UUID and the shared drive, with the file UUID when applicable. Capture the scope before revocation. A committed expiry-setting change can be `share_updated`. Time passing on an existing setting does not create a mutation. For password rotation fingerprint a server-managed credential revision identifier and normalized nonsecret fields. |
| Original and ready ZIP | `download_started` with the authenticated user or internal public-share identity. Original targets use the pinned file version. ZIP targets use the ready archive ID. If a ZIP represents a single drive, include that drive. If its manifest spans drives, leave `drive_id` null and emit one event for the archive. |

Resolve actor, target and drive from the command and catalog. Pass optional display labels as snapshots of the catalog username or logical resource name and use only a basename for original files. Share visitors retain the internal share ID as `actor.kind="share"` with `actor.name=null`. Signed URLs, bearer tokens, cookie/header values, passwords and verifiers, file bytes, content digests, storage keys and filesystem paths stay outside the event DTO and display labels. Use a server-owned operation UUID from the idempotency receipt, upload session or authorized download intent. An ID supplied by a client for replay is still validated and bound to the authenticated command by its owner before establishing that durable operation identity.

For example, an upload adapter can call the recorder after publication and before the completion transaction returns. `uploadFingerprint` is the hash of the normalized semantic command, distinct from the file's content hash.

```go
event := operations.Append{
    Event: operations.Event{
        Actor: operations.Actor{Kind: operations.UserActor, ID: actorID, Name: &username},
        Action: operations.UploadCommitted,
        DriveID: &driveID,
        Target: operations.Target{Kind: operations.FileTarget, ID: fileID, Name: &fileName},
        OperationID: operations.OperationID(uploadSessionID),
        ParentAfterID: &parentID, FileID: &fileID, VersionID: &publishedVersionID,
    },
    Fingerprint: uploadFingerprint,
}
if err := pgoperations.Record(ctx, tx, event); err != nil {
    return err
}
```

For teams, call `Record` with `QuotaChanged`, a `DriveTarget` and the drive ID after the quota row is updated. For a history restore, call it with `VersionRestored` and the new version before committing the version/usage transaction. For later file and share owners, place it after the successful catalog write and before returning the mutation receipt. Set `ParentBeforeID` and `ParentAfterID` for moves, and use the internal `ShareTarget` ID for a share update or revoke.

### Delivery admission

Record after current original or archive authorization, successful open of the pinned object or ready ZIP, and final resolution of conditional and range requests. `AdmitsDownload(method, status)` admits a GET on the original or ready ZIP path when the selected status is 200 or 206. HEAD, 304, 416, preview, missing content, denial and failed preparation produce no `download_started` event. The adapter keeps the source pin, rechecks live authority under the admission transaction's policy fence and commits the event before sending the success headers or body. A failed recorder leaves the body unadmitted. A later socket or read failure leaves the admitted event intact.

Use an authenticated logical intent UUID bound to actor, target and fixed version or artifact when available. Retries and ranges for that representation reuse the UUID and semantic fingerprint. Otherwise assign a server request UUID for each qualifying request. Keep public-link count policy, personal Recent opens, previews and verified on-disk browser saves as distinct observations. Neither the admission nor HTTP response proves local saving.

## Browser admin HTTP contract

Mount with `operations.Register(mux, pgoperations.Store{Pool: pool}, adminGate, publicOrigin, cursorKey)`. Gate each request with the current internal browser session, `admin:ro` or broader admin scope, and the current owner or administrator role. Return `AdminAccess{UserID: id, Scope: ServerAdmin}` only for server-wide authority. Map missing or expired sessions to `ErrUnauthenticated` and other admission denials to `ErrForbidden`. The routes reject every other scope, including drive-scoped authority. `drive_id` filters rows within the admitted server-wide view. The integration gate should use the current user and session in a single live authority check. Use the configured public HTTPS origin in deployments with a reverse proxy. The routes reject cross-site Fetch Metadata and a mismatched Origin, permit native requests without an Origin, and send no CORS permission.

| Query parameter | Contract for both GET routes |
| --- | --- |
| `actor_kind` and `actor_id` | Supply both or omit both. Kind is `user` or `share`, with a canonical lowercase UUID. |
| `action` | One action from the recorder's action constants. |
| `drive_id` | One canonical lowercase drive UUID. A drive filter excludes rows without that drive. |
| `from`, `until` | Optional half-open bounds (`from <= occurred_at < until`). Use RFC 3339 with literal `Z` and at most six fractional digits. If supplied together, `from` must precede `until`. |
| `limit` | Positive integer. List defaults to 50 with a maximum of 200. CSV defaults to 1000 with a maximum of 1000. |
| `cursor`, `snapshot` | Omit both to start fresh. Use `cursor` alone to resume after the previous page. Use `snapshot` alone to start at the top of an existing view. Repeat the same filters. Page size may change. The signed tokens bind the administrator and filters and expire after 30 minutes. A stable, installation-specific 32-byte signing key must be shared by instances. Rotate it after switching to a restored PostgreSQL timeline or installation. |

Only the listed parameters are accepted. Empty and repeated parameters are invalid. `GET /api/admin/operations` returns `200 application/json` with `items`, `next_cursor` and `snapshot`. `items` is an array including when empty. `next_cursor` is null at the end. Event IDs are decimal strings on the wire to preserve bigint precision. Timestamps are UTC. Optional fields are `null`. One row has this shape.

```json
{
  "event_id": "42",
  "occurred_at": "2026-12-05T10:12:41.123456Z",
  "actor": {"kind": "user", "id": "f1be946c-7c46-4f70-8a42-da2eb168278b", "name": "operator"},
  "action": "download_started",
  "drive_id": null,
  "target": {"kind": "archive", "id": "1780a079-5e95-4783-8a60-92ba707fb51d", "name": null},
  "operation_id": "cca91c79-f824-45fa-856d-0ba640ec431e",
  "parent_before_id": null,
  "parent_after_id": null,
  "file_id": null,
  "version_id": null
}
```

`GET /api/admin/operations/export` returns `200 text/csv; charset=utf-8` as attachment `operations.csv`. It repeats the gate and applies the same filters and keyset. Export an existing list view by passing its `snapshot` with the same filters. CSV responses always carry `X-Operations-Snapshot`. They carry `X-Operations-Next-Cursor` only when more rows are available. Use that cursor on another authorized request and skip its repeated header when assembling pages. CSV columns follow their emitted header, including both actor and target names. Quotes, commas and embedded newlines are escaped by the CSV writer. Formula-like and control-prefixed label cells receive a leading apostrophe. Null values appear as empty fields.

Both routes send `Cache-Control: no-store`. Errors at the GET boundary return JSON with two fields, `error_type` and `message`.

| Status | `error_type` | `message` |
| --- | --- | --- |
| 400 | `invalid_request` | `Invalid operation query` |
| 401 | `unauthenticated` | `Sign in to continue` |
| 403 | `forbidden` | `Request forbidden` |
| 503 | `unavailable` | `Request temporarily unavailable` |

503 sends `Retry-After: 1`. Both routes reject HEAD with 405, `Allow: GET` and `method_not_allowed` / `Use GET`.

### Bounds and snapshot

PostgreSQL assigns `operation_events.event_id`, `occurred_at` and the top-level `writer_xid`. Pages use descending `(occurred_at,event_id)`, one lookahead row and a strict keyset inequality. One MVCC transaction snapshot captures the upper transaction bound and its in-flight XID set. Each subsequent read applies `pg_visible_in_snapshot(writer_xid, snapshot)` to its currently available committed rows. A transaction in flight when the first page captured the snapshot stays outside the view, even if it previously received a smaller event ID or earlier timestamp. Page requests hold no open transaction across HTTP. Read from the same primary installation, and retain rows for the life of any outstanding token. Tokens and query strings are size-bounded. If the DB snapshot cannot fit, the endpoint returns 503.

Queries bind filter values and use the global order index or an actor, action or drive prefix ordered by the same key. Combined filters can apply remaining predicates against the chosen index. Each read has a five-second request deadline and fetches at most the page size plus one row. The transaction caps PostgreSQL statements at four seconds and preserves any stricter setting. A selective combined filter can still scan more candidates than it returns. Supply time bounds for large exports. Add a compound index only with a real workload plan showing the need. No total-count query runs on the admin paths.

## Current Changes projection

Call `pgoperations.ChangesReader{BeginRead: coreStore.BeginRead}.Read(ctx, tx, principal, query)` in the integrated `/api/files/recent-changes` service. Supply the server-resolved principal and use the same session and policy transaction for batched current metadata hydration. The projection picks the latest upload, replacement or version restore for each `(file_id, modifier_id)` in a half-open window. It evaluates `oxi_go.permission` against the present node, drive and ancestry, drops hidden, trashed, missing files and missing actors, and computes modifier lane totals after visibility filtering. Only the scoped file ID, modifier ID, time and pagination data leave this seam. Rename, move, copy, trash and download admission do not count as content touches in this initial projection.

The route adapter maps `ChangeTouch.FileID` to current `FileDto`, `ModifierID` to `modifier_id`, `OccurredAt` to `changed_at`, and the modifier order's `LaneTotal` to `lane_total`. Use the existing public-user resolution for modifier display. Accept a limit of 1 to 200 and a time window of at most 90 days. Anchor the `from` and `until` values on page one and bind them, the caller, order and optional person filter to the adapter's opaque cursor. `changed_at` uses descending `(occurred_at,event_id)`. `modifier` groups visible files by actor, ordered by latest touch descending and actor ID ascending, with descending touch order within each lane. `ChangePage.Next` carries both lane and row position. Current access changes can remove rows or shift a lane across that position. The adapter owns the existing wire `days` defaults, cursor signing, capped whole-lane `per_lane` behavior and final DTO. Lane totals read eligible candidates across the window. The partial order and person indexes restrict the content touch scan, and the transaction-local statement timeout also covers subsequent hydration.

## Commit-coupled consumers

Event timestamps and identity values are allocated before commit. The admin snapshot guarantees a stable browse view and cannot serve as a durable delivery checkpoint. A worker that advances a timestamp or identity high-water mark can miss a transaction that commits late with an older value. Notifications need an outbox row written in the same mutation transaction or an equivalent committed WAL feed. For example, a future `AFTER INSERT` trigger can enqueue using `NEW.event_id`. It runs only when the recorder inserts a row and rolls back with that row. Poll an indexed set of unfinished outbox rows with bounded claims and retry or lease recovery, or checkpoint a commit-aware replication position after persisting effects. Acknowledge per delivery and make retries idempotent with an event ID plus consumer or recipient identity. Re-evaluate current recipient authority before materializing or delivering a private notification. WebSocket invalidations are hints and clients re-fetch authorized state after reconnect.
