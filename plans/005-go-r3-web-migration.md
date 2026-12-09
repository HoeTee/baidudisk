# 005 Deliver the remaining Go Web team-drive workflows

R3 carries forward browser sign-in, team access, file management, media, and collaboration on the Go process and PostgreSQL. Use the existing SvelteKit SPA. Keep the R2 publication and download contracts as acceptance tests while adding history, revocation, and operation records.

## Verify the inputs

| Input | Exact local revision or artifact |
| --- | --- |
| V1-accepted Go and SvelteKit parent | `f235b74ec9a6c8b7a67aedac35c568a39d0efd49` |
| B0 launcher and selected route inventory | `32ff352877f0d49de930a5919f71210226947d93`, B0 `route-inventory.json` |
| Rust source for parity | `6b696fd0364cd749fc60d27057d0ad72d7c184d8` |
| Committed OpenAPI and SDK blobs at the Go parent | `043cd0d34ce11f617354ea6c88e1820c48c20d38` and `657f3737653ebcee9f07d3b038eee7b97be691e8` |
| AsyncAPI at the Rust reference | `d8c4836fce70bbf7e0e2e26201269ef31835efa0` |
| Accepted test evidence | `V1-retry1/report.md` under `C:/Users/lenovo/AppData/Local/Temp/oxicloud-go-run_0a299e3b35ac` |

The local scan resolves 252 SDK exports to 252 OpenAPI method/path pairs. The OpenAPI blob is identical to the pinned Rust blob. The Go API and root register 25 unique method patterns, including five upload, three archive, and two identity or readiness routes. Count the original and archive routes once across the delegating and delegated muxes. The route register below records both sources, because the SDK misses actual mounts and the mount list by itself does not identify browser use. [OpenAPI](../resources/gen/openapi.json), [AsyncAPI](../resources/gen/asyncapi.json), [SDK](../frontend/src/lib/api/generated/openapi/sdk.gen.ts), [SDK types](../frontend/src/lib/api/generated/openapi/types.gen.ts), [Go composition](../cmd/oxicloud/main.go), [root dispatch](../internal/server/http.go), [base registration](../internal/webbase/http.go).

Reproduce the scan from the repository root with `python C:/Users/lenovo/AppData/Local/Temp/oxicloud-go-run_0a299e3b35ac/R3M/inventory.py`. The R3M evidence contains exact SDK import callsites, direct path candidates, Rust router declarations, config defaults, and response and policy details. Direct literals can be comments, aliases, or use another HTTP verb. Resolve those against the referenced caller and mount before treating them as requirements. Go's GET patterns also serve HEAD. The API fallback on the accepted parent returns JSON 404 for unmatched operations, including cases that the SPA route alone appears to support. Paths outside `/api` need root-level mount review before SPA fallback.

## Preserve the browser product boundary

Use [001 scope, R3 and R4](001-go-rewrite.md) and [002 F3 and F4](002-enterprise-drive-features.md) to choose what to retain. Keep Web account and profile, team and file management, Files, Favorites, Recent, Changes, Photos, Music, sharing, notifications and text editing, and Office through WOPI when enabled. Keep the system-directory lookup needed to select recipients even if the Contacts workspace is unavailable. The separate Calendar and Contacts workspace pages belong to the broader Rust suite outside the team-drive scope in 001. Keep those pages out of Go navigation and gate direct entry. Retain geo and biometric photo switches separately from the library. Match installed capabilities and leave biometric processing opt-in.

WebDAV, CalDAV, CardDAV, Nextcloud login and `/device` activation or app-password UI provision non-Web clients. Keep them available on the original Rust instance during the usage inventory described in 001. Preserve admin browser session listing and revocation. Keep the own-session operations as parity references until a shipped SPA consumer is identified. Treat PWA assets, browser config, same-origin reads, and required editor callbacks as product dependencies. Existing Rust plugin installation and job-specific controls apply only if the Go deployment explicitly supplies that subsystem. Keep operator status and supported cleanup jobs visible. Advertise supported storage types only. Web access to optional external storage needs the storage adapter, current permissions and provider-specific acceptance before enablement.

Use one upload protocol for Files, profile-independent file attachments such as Music covers where applicable, document creation, and file replace actions exposed in the SPA. Profile image upload keeps its dedicated account DTO. Svelte callers of Rust multipart, chunked, Delta, dedup-by-hash, and old ZIP entries must select the R2 adapters on Go. Opt-in duplicate discovery is a separate metadata capability and needs a permission-filtered design before advertisement. The user-visible legacy UI flow is the compatibility target. [001 R2](001-go-rewrite.md#r2-先交付-web-文件传输), [003 transport contract](003-go-web-contract.md#http-conventions), [Files API](../frontend/src/lib/api/endpoints/files.ts), [Web transfer adapter](../frontend/src/lib/upload/webTransfers.ts).

## Wire the batches in order

The first two lanes can continue independently at the V1 parent. Other file seams below are proposed allocations for later dispatch. The R3 integration owner owns shared changes and verifies route collisions, DTO generation, advertised configuration, registration order, and replays on each joined SHA.

| Batch and dependency | Exclusive files and work | Schema and route integration supplied to the integration owner |
| --- | --- | --- |
| R3F now | New `internal/history/**`, `internal/postgres/core/history*.go`, `internal/postgres/history/**`. Keep the worker's listing, historical original, and conditional restore agreement. Integration owns the Files History action. | Query current and retained versions by file and content version. Authorize on the live node. Pin the source generation. Restore creates a new version, CASes the observed head, and applies one quota delta. Destructive pruning waits for proven retention and backup reachability. |
| R3T now | New `internal/team/**`, `internal/postgres/core/team*.go`, `internal/postgres/team/**`. Keep the worker's route decorators and membership or quota agreement. Integration owns final settings entry points. | Reuse users, drives, nodes, grants, group membership and both quota accounts. Add missing group metadata, effective membership and role semantics only through reviewed lane SQL. Reuse current `GET /api/drives`. |
| R3N after R3F and R3T contracts | `internal/fileops/{http,service}.go`, `internal/postgres/fileops/{store,schema}.go` and lane SQL/tests. | Rename/move/copy/batch/trash. Add trash provenance and restore metadata, subtree visibility support, and hard-purge intent where needed. Index visible parent, drive, and trash queries. Use existing version refs. |
| R3Q after R3N contract | `internal/library/{http,service}.go`, `internal/postgres/library/{store,schema}.go` and lane SQL/tests. | Search and suggestions with an indexed metadata and content query, personal favorites and recent relations keyed by actor and node, stable pagination. Use a bounded index per enabled deployment. Never reuse a pre-revocation hit as authority. |
| R3U after R3T contract | `internal/identity/{http,service}.go`, `internal/postgres/identity/{store,schema}.go` and lane SQL/tests. | Profile, forced password change, sessions, account lifecycle, optional OPAQUE/OIDC/magic-link/DPoP. Add credential, binding and challenge state as needed. Browser refresh/revoke races share the existing session lock. |
| R3P after R3F and R3N contracts | `internal/media/{http,service}.go`, `internal/postgres/media/{store,schema}.go` and lane SQL/tests. | Dedicated preview representation, thumbnails by source version/variant, photos and optional geo/people, playlists/tracks/shares/audio metadata. Protect derivative references and apply file authorization before redirects or cache validators. |
| R3S after R3T plus R3N and R3P contracts | `internal/sharing/{http,service}.go`, `internal/postgres/sharing/{store,schema}.go` and lane SQL/tests. | Owner link management, token/password state, scoped visitor sessions, and optional logical download intents and counts. Coordinate public filtering, ordinary route dispatch, and archive recheck with integration. |
| R3A contract before R3N/R3S publication changes | `internal/operations/{http,service}.go`, `internal/postgres/operations/{store,schema}.go` and lane SQL/tests. | One append-only operation schema, read/export, and Changes projection. R3A authors event definitions and migration. Existing shared write sites receive adapters through integration. |
| R3E after R3A and R3T contracts | `internal/realtime/{http,service}.go`, `internal/notifications/{http,service}.go`, `internal/postgres/notifications/{store,schema}.go` and lane SQL/tests. | Private notification inbox plus one-use tickets, topic guards and post-commit invalidation. Use the pinned AsyncAPI frames and proven worker fallback. |
| R3C after R3E plus R3F publication contract | `internal/collab/{http,service}.go`, `internal/wopi/{http,service}.go`, `internal/postgres/collab/{store,schema}.go` and lane SQL/tests. | Durable document and lock state as required by the editor protocol. Reuse conditional file publication to write versions. Register `/wopi` explicitly at the root when enabled. |
| R3O after the batch contracts | `internal/operationsadmin/{http,service}.go` and `internal/postgres/operationsadmin/{store,schema}.go` plus lane-native cleanup tests. | Store supported settings and jobs with run ID, state, heartbeats, failure reason and recoverable cursor. Separate lightweight deployment diagnostics from R4 migration controls. |

Keep shared ownership with the integration owner for `cmd/oxicloud/main.go`, `internal/server/**`, `internal/webbase/http.go`, existing `internal/postgres/core/**`, transfer publication and download authorization, `internal/contract/**`, `internal/postgres/migrations/{migrations.go,core.sql}`, frontend routes and menus, generated specifications and SDK, build/dependency files, and shared verification runners. Register reviewed lane DDL once under `oxi_go`; schema version 1 currently admits first installation or the supported Go layout only. Add an explicit reviewed upgrade from the R2 Go schema with transaction and rollback tests. Keep legacy catalog import outside startup. [Go migration admission](../internal/postgres/migrations/migrations.go), [C0 and I1 ownership](003-go-web-contract.md#ownership-and-v1-entry-points).

### Preserve the C0 transaction order

1. Lock the session, then `oxi_go.policy_fence`. Read current authority and DB time after acquisition. Use the exclusive fence for membership, grants, policies and inherited-access changes, including a move that changes ancestry.
2. Lock quota accounts by kind and ID. Then lock destination namespace and node rows by ID, transfer state, and object registry generations in that order. Charge live and recoverable trash bytes until purge. Charge one delta on replacement or restore and a new full logical charge on copy. For cross-drive tree mutations validate both sides and reconcile quota attribution in one supported atomic operation. Keep unsupported cross-drive cases explicitly denied until the lane proves the resulting tree, ACLs and counts.
3. Enforce NFC, one live name slot across files and folders, same-drive parent IDs, no cycles, stable IDs on rename/move, and fresh IDs on copy. Restore of a trashed tree reacquires namespace and current access. Cover a file versus folder conflict, occupancy after trash, ancestor trash visibility, retry and concurrent restore.
4. Keep each current and retained version, preparing archive, ready artifact and active read reachable. Pin exact object generation before handing a stream to HTTP. Record relational reachability or retention release before any GC claim. Recheck references under the registry fence and verify missing bytes explicitly. Stop a job with a recoverable cursor on partial failure. [C0 model and locks](003-go-web-contract.md#model-and-publication), [Go schema](../internal/postgres/migrations/core.sql), [registry adapter](../internal/postgres/core/registry.go).

### Define one operation record for successful work

R3A proposes `oxi_go.operation_events` with server-assigned event ID, DB `occurred_at`, validated actor kind/ID, stable action enum, drive ID, target kind/ID, optional parent-before/after, optional file/version IDs, and an operation ID. Store only the fields needed for the query or the authorized projection. Keep acting user and share identity distinct. Exclude plaintext bearer tokens, passwords, content, and filesystem paths. Preserve operational denial logging and its stable `event` and `reason` keys on the audit channel.

Use an in-transaction append with a unique `(actor_key, action, operation_id, target_kind, target_id)` key. Use the existing upload session UUID and completion commit for `upload_committed`. For other retryable writes, reuse the operation key and fingerprint within the committing transaction. Emit one row per successful batch item. Record `moved`, `renamed`, `copied`, `trashed`, `restored`, `purged`, `version_restored`, `share_created`, `share_updated`, `share_revoked`, `grant_changed`, `grant_revoked`, `membership_changed`, and `quota_changed` at commit. Include `content_replaced` for successful editor saves. Rollback, retry, no-op replays and denied mutations add zero duplicate successes.

Define `download_started` as an authorized original or ready-archive delivery admitted to send a body. Use an authenticated logical download ID when available and otherwise an individual qualifying request ID. Exclude HEAD, 304 and 416. Keep preview as a separate action if recorded. An admitted response can fail before a browser saves it. F4 operation records, public-link counts, personal Recent opens and browser save completion each have their own predicates.

Propose admin `GET /api/admin/operations` and `GET /api/admin/operations/export`. Take UTC half-open time bounds, actor, action and drive filters, bounded limit and an opaque keyset cursor over descending `(occurred_at, event_id)`. Index that key and supported filter combinations. Include the same snapshot upper bound in the cursor and export. Return JSON `items` and `next_cursor`, or bounded streamed CSV after the same role and scope check. Neutralize spreadsheet formulas in text columns. A normal member receives 403 for both, and any future drive-scoped viewer must pass that drive's current permission. Test cross-drive exclusion, stable pagination with concurrent appends, replay deduplication and escaping.

For `GET /api/files/recent-changes`, project the latest eligible file touches and hydrate current visible files and actor DTOs. Filter by current file grants before returning counts or rows. Match its file/actor/date grouping and cursor shape. Folder, grant and collaboration consumers use authorized post-commit invalidations from the same mutation. Publish through a durable outbox or an equivalent commit-coupled delivery mechanism with a resumable cursor. Treat WS messages as hints, re-fetch the authorized API on reconnect, and make duplication harmless. Keep private notification state in the inbox. An event ID is a deduplication key for downstream notification enqueue, never a substitute for recipient policy. [Changes caller](../frontend/src/routes/changes/+page.svelte), [Recent caller](../frontend/src/routes/recent/+page.svelte), [message bus](../docs/architecture/message-bus-and-notifications.md).

## Verify enabled, disabled and default states

Rust defaults below describe the pinned source, and Go V1 config advertises `web_transfers: "resumable-v1"`, password enabled, all listed optional flags false, and OPAQUE off. R3 records the effective deployment default at V2. Enable a capability only after its browser route and direct API both pass. Start each test with a fresh browser profile and assert config, menu, direct URL, raw HTTP, and reload. Verify a disabled guard with an authenticated actor who succeeds with the flag on. [Go config handler](../internal/webbase/http.go), [Rust config input](../src/common/config.rs), [SPA capability consumer](../frontend/src/lib/stores/serverConfig.svelte.ts), [navigation gates](../frontend/src/lib/components/AppShell.svelte).

| Setting | Pinned behavior and enabled/disabled inputs |
| --- | --- |
| Password, registration, OPAQUE | Password and magic link are normal Rust auth-method inputs, subject to usable config. Go V1 has password only. Test initial setup exactly once, login, negative credentials, forced change, refresh, logout and revoked session. Exercise registration closed/open and domain restriction. For `OXICLOUD_AUTH_OPAQUE_MODE` use `off`, `migrate`, and `opaque_only`; use the original synthetic `ServerSetup` and reject incorrect record/setup. |
| OIDC, magic link, external accounts | OIDC opt-in via `OXICLOUD_OIDC_ENABLED` plus provider config and auth methods. Test local IdP authorize, callback/exchange, linked subject, login, account link/unlink and backchannel logout. Email method needs a usable mail transport and eligibility. Test synthetic mailbox redemption, replay/expiry, invite and upgrade. Verify external access to one grant, and explicit denials for internal-only entry points. |
| DPoP and session elevation | Go V1 has no DPoP. Verify Rust `OXICLOUD_DPOP_MODE` off/opportunistic/required against actual Go support, including tab-local proof, binding, replay, refresh, and worker fallback. Cookie auth remains same-origin and session-bound CSRF for mutations. Check password-change pending against allowed self-service routes and denied ordinary actions. |
| Search, trash and recent changes | Rust defaults on for `OXICLOUD_ENABLE_SEARCH`, `OXICLOUD_ENABLE_TRASH`, `OXICLOUD_ENABLE_RECENT_CHANGES`. Content indexing uses separate `OXICLOUD_ENABLE_CONTENT_SEARCH`. Favorites and personal Recent are independent. Test trash disabled deletion behavior with synthetic files and a clear UI consequence. Verify no trash endpoint mutates when disabled. |
| Sharing and separate share permissions | Rust defaults on for `OXICLOUD_ENABLE_FILE_SHARING`. Check both `file_sharing` and `sharing` flags read by different SPA consumers, plus per-drive link/download/share policy. The Rust grant router mounts independently of the public-link service. Keep existing explicit grants and their authorized management available when links are disabled. Test disabled access against a previously issued visitor cookie and a previously ready archive. |
| Photos, places, faces and video thumbnails | Rust defaults photos, places and video thumbnails on, with video requiring available tooling. Faces are opt-in. Use `OXICLOUD_ENABLE_PHOTOS`, `OXICLOUD_ENABLE_PLACES`, `OXICLOUD_ENABLE_FACES`, and `OXICLOUD_ENABLE_VIDEO_THUMBNAILS`. Check thumbnail generation separately from inline originals and verify no geo or face payload when its switch is off. |
| Music and external mounts | Rust music defaults on and external mounts off. Check `OXICLOUD_ENABLE_MUSIC` and `OXICLOUD_ENABLE_EXTERNAL_MOUNTS` with playlist and local provider fixtures. Ensure the basic Files tree still works without either feature. |
| Realtime and text editing | Rust bus, Markdown/text collaboration and SharedWorker bus default on. Check `OXICLOUD_MESSAGEBUS_ENABLE`, `OXICLOUD_ENABLE_MARKDOWN_COLLAB`, and `OXICLOUD_ENABLE_SHARED_WORKER_BUS`. Collab requires bus. SharedWorker false uses per-tab transport. Test denied ticket/upgrade when disabled. Test Notifications via HTTP independently of whether push works. |
| Office | `OXICLOUD_WOPI_ENABLED` is opt-in. Run WOPI off and on with local editor discovery and advertised extensions. Reject callbacks with expired or revoked token. An enabled but unavailable editor reports visible failure. |
| Deployment overrides | Archive expiry, object/staging limits, read-only status and proxy caps apply independently of navigation flags. Exercise no static artifact, valid static artifact, nested route refresh, base-path behavior if deployed, upload body/timeouts, DB down and upstream storage down. Keep unsupported config explicit. |

## Run the contracts and accept the integrated browser

Build and identify the clean candidate before testing. Use `go build -buildvcs=true -ldflags "-X main.version=<build> -X main.sourceSHA=<sha>" -o <binary> ./cmd/oxicloud`, `go version -m <binary>`, `go vet ./...`, and `go test -count=1 ./...`. Build the SPA from that SHA with `npm ci`, `npm run check` and `npm run build` in `frontend`. Verify `GET /ready`, `GET /api/version`, live process and asset identity. Run the [compatibility launcher](../tests/compat/README.md) for the accepted transport suite, then extended scenarios against the same runtime. Extend the shared runner through integration. Treat a skipped required case or missing browser binary as failure. Record Linux and target-platform results, Chromium, Firefox and WebKit, and native browser save where required. Use isolated PostgreSQL and storage roots per scenario. Preserve sanitized traces, request and response statuses, output hashes and SQL invariants.

| Input set | Executable scenarios and required observations |
| --- | --- |
| I0 identity and boot | Start clean with no user, owner, admin, internal member, external user, and second unrelated identity. Exercise exact setup/login/profile, user invitation, role and grant denials with matching successes, session/cookie expiry, revoked refresh, and each enabled provider. Use `login.spec.ts`, `session-refresh.spec.ts`, `profile-password.spec.ts`, `dpop-multi-tab.spec.ts` under `tests/e2e/spa`. Record stable error envelopes and navigation. |
| N0 files and personal indexes | Seed two drives, equal filenames of both node kinds, nested folders, one hidden sibling, content-only phrase and zero-byte file. From Files move/copy/rename/delete, select batches, restore and purge synthetic entries. Verify identity, name slots, old bytes, quota transaction, and partial failure. Query Search, Favorites, Recent and Changes as both users before and after revocation. Use `move.spec.ts`, `batch.spec.ts`, `trash.spec.ts`, `search.spec.ts`, `favorites.spec.ts`, and `recent.spec.ts`. |
| H0 history and publication | Upload v1, replace v2, list/download, restore v1 as v3, and race stale v2 restore with a concurrent writer. Read all three hashes, verify one quota delta and current ETag, test trashed and hidden file denial, and run registry reachability under an active historical read. Include WOPI/text-produced versions when enabled. |
| A0 team and operations | Create shared drive and group, add internal and external members as policy permits, change quotas, alter grants/roles, remove member and immediately test upload completion, archive replay, historical read, WS and search. Query and export filtered operation rows as admin and reject a member. Retry lost upload response and repeat a download Range under one logical intent. Verify recorded outcomes and redaction. Use `groups.spec.ts`, `admin.spec.ts` and `share-grant-modal.spec.ts`. Any required asset handoff previews exact resources, then commits resumable progress and rechecks ownership. Rust server-owner transfer is a separate operation. |
| P0 media and T08 | Use deterministic PNG, PDF, short audio and seekable video plus a Chinese original name. Assert viewer actually renders or plays, supported derivative MIME, inline disposition, cache keys for distinct source versions, protected cache behavior and denial on revoke. Independently save the original with the native download event and compare SHA-256. Use `pdf-preview.spec.ts`, `photos.spec.ts`, and `music.spec.ts`. |
| P1 media and T10 | Start a throttled old-version original, replace content, and seek the video at known offsets before and after replacement. Collect real Range/If-Range statuses and spans, native saved old/new SHA-256, media playback position, and pin lifetime. Use a local generation, an object adapter fixture and the frozen encrypted L0 case. Keep the 15-byte `bytes 65533-65547/65553` SHA-256 `07142c6044da0bfb2faf7c583a9c41df0b4e45c9a38e807e88389cf873142b1a` as the fixture oracle. Measure amplification per backend separately. A tested L0 adapter does not prove product legacy admission. [L0 inputs](004-go-legacy-snapshot.md#use-the-encrypted-original-for-d1). |
| S0 ready ZIP and T11 | Prepare directory and multi-select ZIP with nested Chinese names, empty content and a child visible through a separate group. Compare names and entry hashes, fixed ZIP bytes on retry, and failure with missing source or interrupted preparation. After Ready revoke only the child via the actual team/share UI. Send full GET, Range, conditional GET and HEAD with the old cookie and validator. Require no bytes or revealing 304, while a previously pinned admitted response follows its snapshot. Verify expiry and workspace release, then retest valid fresh authorization. |
| S1 public link and T12 | Create password-protected file and folder links, a preview-only policy where enabled, and a link with max two logical downloads. Test wrong/correct password, two links in one cookie ring, traversal to a sibling ID, preview, download, public folder ZIP, current revocation, expiry, Range retry and a different logical transfer. Check representative HEAD and 304. Assert preview and failed requests do not consume a download, two distinct admitted intents count twice, and post-revocation validators cannot reveal bytes. Use `public-share.spec.ts` and [Rust count cases](../tests/api/share_download_limits.hurl) as parity inputs. |
| E0 realtime and WOPI | Two authorized browser profiles share a folder and a text file. Verify private, correctly scoped notification lists, subscription grants, reconnect, duplicate delivery, text save, and revocation while connected. Use `message-bus-folder-fanout.spec.ts`, `message-bus-reconnect.spec.ts`, `message-bus-collab-shared.spec.ts` and both SharedWorker paths. With local editor discovery, exercise launch, file info, GET bytes, WOPI lock/refresh/unlock and save. Verify CAS, failed save after revocation, new history version, and current file SHA-256. |
| O0 packaging and cleanup | Run a packaged Linux build behind a representative proxy and target-platform native download. Rehearse DB loss, storage failure, restarted sweeps, object deletion retry, missing bytes, job pause/resume, and stale pin protection. Include seeded ~10k registered users independently of the active concurrency fixture. Record resource use, bytes, latencies and errors with the workload and commands. [Current release matrix](../.github/workflows/release-binaries.yml). |

Pin T01 through T07 and T09 as regression cases. T01 uses picker, directory and drop including quota partial failure. T02 tests skip, keep-both, and concurrent last-writer CAS. T03 verifies part acknowledgement and reconnection without resending confirmed bytes. T04 restarts Go and rejects the wrong tail on reselect. T05 drops the first response after DB commit and asserts identical receipt after restart, one version and one quota delta. T06 exercises cancel, live expiry/revocation, and attempt cleanup. T07 replays the terminal null cursor, one refreshed/reloaded row and no renderer error alongside quota races and throttled/object/DB failures. T09 covers full, single/suffix/unsatisfiable ranges, authorized 304, and stale If-Range returning current full 200. Keep the existing R2 originals and archive checks in T08/T10/T11. Record the V2 witness and the named browser verdicts against the exact integrated build. [T01 to T12 oracle](web-transfer-research.md#可复查的验收矩阵), [V1 scripts and contract](003-go-web-contract.md#ownership-and-v1-entry-points), [browser suites](../tests/e2e/spa).

## Gate R4 on a separate recovery rehearsal

- [ ] Inventory Rust clients and actual configured auth, online editing, object backends, encryption, and share policies. Resolve external protocol dependencies before planned cutover.
- [ ] Quiesce the synthetic Rust writers and maintenance. Capture the SQLx ledger, database, storage manifests, and matching keys together. Use the read-only L0 path to reconcile file IDs, drive topology, chunk coverage, immutable bytes, principals, links, trash and effective permissions. Verify wrong key, absent object, and damaged manifest fail. [Legacy fixture](004-go-legacy-snapshot.md), [backup boundary](../docs/plan/backup-and-restore.md).
- [ ] Restore into a new dedicated Go database and disjoint roots through the separately owned explicit workflow. Reconcile versions, retained refs and active/archived objects, quota accounts, access grants, expiry and logical share counts. Re-run against the same snapshot and verify no duplicate files, grants or events. Check old password modes with synthetic Argon2 and supported OPAQUE/OIDC inputs. Require browser relogin as needed.
- [ ] Rehearse Go backup restore with history and new writes. Observe that GC retains historical, trash, pinned, and archive-referenced generations. Exercise controlled expiry after choosing default history retention and any charge for history storage. Expose a failed read as incomplete recovery, and protect the original snapshot.
- [ ] Rehearse the final quiesce and manifest verification, then give one candidate sole write authority. After new Go writes, demonstrate safe rollback only with proven compatible read or tested migration back. Keep an auditable forward recovery path for writes outside that verified rollback interval. Store elapsed time, errors, SHA-256 samples, object reconciliation and highest recoverable commit. [001 R4](001-go-rewrite.md#r4-演练恢复后切换).

## Route register

Each row starts with an HTTP method and path. `I0`, `N0`, `H0`, `A0`, `P0`, `P1`, `S0`, `S1`, `E0`, and `O0` name the fixture scenarios above. Lane ownership determines the feature gate in the capability matrix. The Rust gate lists elevated roles, visitor/public principal and route scopes where declared. Resource checks still apply inside each service. `live` means a Go registration exists, with narrower semantics called out below. A source labeled SDK lacks a confirmed literal or direct SDK import in the scan; retain the operation as a reference and confirm its actual caller before widening runtime coverage. `gap` means the Go parent has no registration. The OpenAPI register includes operations useful for parity and marks unused or excluded strata. Confirm exact wire fields and parameters in the linked Typescript types and the raw inventory. Scope disambiguation and non-SDK routes follow the register.

<!-- generated-route-register -->

### Boot and common reads

| Method and path | Browser source | Request → success DTO | Rust route gate | Go parent / owner / input |
| --- | --- | --- | --- | --- |
| `GET /api/config` | [serverConfig.svelte.ts](../frontend/src/lib/stores/serverConfig.svelte.ts) | `200 ServerConfigDto` | `public` | live / I0 |
| `GET /api/files/{id}` | [files.ts](../frontend/src/lib/api/endpoints/files.ts) (path) | `200 application/octet-stream / 206 application/octet-stream / 304 empty` | `visitor, files:ro` | live / I0 |
| `GET /api/folders` | [folders.ts](../frontend/src/lib/api/endpoints/folders.ts) (path) | `200 array, FolderDto` | `user, files:ro` | live / I0 |
| `GET /api/folders/{id}` | [folders.ts](../frontend/src/lib/api/endpoints/folders.ts) (path) | `200 FolderDto` | `visitor, files:ro` | live / I0 |
| `GET /api/folders/{id}/ancestors` | [folders.ts](../frontend/src/lib/api/endpoints/folders.ts) (path) | `200 FolderAncestorsDto` | `visitor, files:ro` | live / I0 |
| `GET /api/folders/{id}/resources` | [folders.ts](../frontend/src/lib/api/endpoints/folders.ts) (path) | `200 CursorListResponse_FolderResourceItemDto` | `visitor, files:ro` | live / I0 |
| `POST /api/folders/{id}/upload-preflight` | [folders.ts](../frontend/src/lib/api/endpoints/folders.ts) (path) | `UploadPreflightRequest` → `200 UploadPreflightResponse` | `user, files:rw` | live / I0 |
| `POST /api/setup` | [auth.ts](../frontend/src/lib/api/endpoints/auth.ts) | `SetupAdminDto` → `201 PublicUserDto` | `public` | live / I0 |
| `GET /api/status` | [root SPA](../frontend/src/routes/+layout.svelte) (path) | `200 HeaderPayload` | `user` | live / I0 |

### Browser identity

| Method and path | Browser source | Request → success DTO | Rust route gate | Go parent / owner / input |
| --- | --- | --- | --- | --- |
| `GET /api/admin/sessions` | [admin.ts](../frontend/src/lib/api/endpoints/admin.ts) (path) | `200 object` | `user, admin, admin:ro` | gap / R3U / I0 |
| `DELETE /api/admin/sessions/{id}` | [admin.ts](../frontend/src/lib/api/endpoints/admin.ts) (path) | `200 object` | `user, admin, admin:rw` | gap / R3U / I0 |
| `GET /api/admin/settings/oidc` | [admin.ts](../frontend/src/lib/api/endpoints/admin.ts) (path) | `200 OidcSettingsDto` | `user, admin, admin:ro` | gap / R3U / I0 |
| `PUT /api/admin/settings/oidc` | [admin.ts](../frontend/src/lib/api/endpoints/admin.ts) (path) | `SaveOidcSettingsDto` → `200 object` | `user, admin, admin:rw` | gap / R3U / I0 |
| `PUT /api/admin/settings/registration` | [admin.ts](../frontend/src/lib/api/endpoints/admin.ts) (path) | `200 object` | `user, admin, admin:rw` | gap / R3U / I0 |
| `PUT /api/auth/change-password` | [profile.ts](../frontend/src/lib/api/endpoints/profile.ts) | `ChangePasswordDto` → `200 object` | `user, security:rw` | gap / R3U / I0 |
| `POST /api/auth/dpop/bind` | [auth.ts](../frontend/src/lib/api/endpoints/auth.ts) | `DpopBindDto` → `200 object` | `user` | gap / R3U / I0 |
| `POST /api/auth/login` | [auth.ts](../frontend/src/lib/api/endpoints/auth.ts) | `LoginDto` → `200 AuthResponseDto` | `public` | live / I0 |
| `POST /api/auth/logout` | [auth.ts](../frontend/src/lib/api/endpoints/auth.ts) | `object` → `200 object` | `user` | live / I0 |
| `POST /api/auth/magic-link/send` | [auth.ts](../frontend/src/lib/api/endpoints/auth.ts) | `SendMagicLinkDto` → `200 object` | `public` | gap / R3U / I0 |
| `GET /api/auth/me` | [auth.ts](../frontend/src/lib/api/endpoints/auth.ts) | `200 SelfUserDto` | `user, account:ro` | live / I0 |
| `PUT /api/auth/me/image` | [profile.ts](../frontend/src/lib/api/endpoints/profile.ts) | `UpdateUserImageDto` → `200 empty` | `user, account:rw` | gap / R3U / I0 |
| `PATCH /api/auth/me/profile` | [profile.ts](../frontend/src/lib/api/endpoints/profile.ts) | `UpdateProfileDto` → `200 SelfUserDto` | `user, account:rw` | gap / R3U / I0 |
| `GET /api/auth/oidc/authorize` | SDK | `302 empty` | `public` | gap / R3U / I0 |
| `POST /api/auth/oidc/backchannel-logout` | SDK | `200 object` | `public` | gap / R3U / I0 |
| `GET /api/auth/oidc/callback` | [auth.ts](../frontend/src/lib/api/endpoints/auth.ts) (path) | `302 empty` | `public` | gap / R3U / I0 |
| `POST /api/auth/oidc/exchange` | [auth.ts](../frontend/src/lib/api/endpoints/auth.ts) | `OidcExchangeDto` → `200 AuthResponseDto` | `public` | gap / R3U / I0 |
| `POST /api/auth/oidc/link/start` | [auth.ts](../frontend/src/lib/api/endpoints/auth.ts) | `200 application/json` | `user, security:rw` | gap / R3U / I0 |
| `POST /api/auth/oidc/unlink` | [auth.ts](../frontend/src/lib/api/endpoints/auth.ts) | `200 object` | `user, security:rw` | gap / R3U / I0 |
| `POST /api/auth/opaque/login/ke1` | [opaque.ts](../frontend/src/lib/api/endpoints/opaque.ts) (path) | `OpaqueLoginKe1Dto` → `200 OpaqueLoginKe1Response` | `public` | gap / R3U / I0 |
| `POST /api/auth/opaque/login/ke3` | [opaque.ts](../frontend/src/lib/api/endpoints/opaque.ts) (path) | `OpaqueLoginKe3Dto` → `200 AuthResponseDto` | `public` | gap / R3U / I0 |
| `POST /api/auth/opaque/login/lookup` | [opaque.ts](../frontend/src/lib/api/endpoints/opaque.ts) (path) | `OpaqueLookupDto` → `200 OpaqueLookupResponse` | `public` | gap / R3U / I0 |
| `GET /api/auth/opaque/params` | [opaque.ts](../frontend/src/lib/api/endpoints/opaque.ts) (path) | `200 OpaqueParamsResponse` | `public` | gap / R3U / I0 |
| `POST /api/auth/opaque/register/finish` | [opaque.ts](../frontend/src/lib/api/endpoints/opaque.ts) (path) | `OpaqueRegisterFinishDto` → `204 empty` | `user, security:rw` | gap / R3U / I0 |
| `POST /api/auth/opaque/register/start` | [opaque.ts](../frontend/src/lib/api/endpoints/opaque.ts) (path) | `OpaqueRegisterStartDto` → `200 OpaqueRegisterStartResponse` | `user, security:rw` | gap / R3U / I0 |
| `POST /api/auth/refresh` | [auth.ts](../frontend/src/lib/api/endpoints/auth.ts) | `object` → `200 AuthResponseDto` | `public` | live / I0 |
| `POST /api/auth/register` | [auth.ts](../frontend/src/lib/api/endpoints/auth.ts) | `RegisterDto` → `200 object / 201 PublicUserDto` | `public` | gap / R3U / I0 |
| `GET /api/auth/sessions` | SDK | `200 object` | `user, security:ro` | gap / R3U / I0 |
| `DELETE /api/auth/sessions/{id}` | SDK | `200 object` | `user, security:rw` | gap / R3U / I0 |
| `POST /api/auth/upgrade-to-internal` | [auth.ts](../frontend/src/lib/api/endpoints/auth.ts) | `UpgradeToInternalDto` → `200 SelfUserDto` | `user, security:rw` | gap / R3U / I0 |

### Team and account administration

| Method and path | Browser source | Request → success DTO | Rust route gate | Go parent / owner / input |
| --- | --- | --- | --- | --- |
| `GET /api/admin/drive-policies/defaults/{kind}` | [admin.ts](../frontend/src/lib/api/endpoints/admin.ts) (path) | `200 DrivePolicies` | `user, admin, admin:ro` | gap / R3T / A0 |
| `PUT /api/admin/drive-policies/defaults/{kind}` | [admin.ts](../frontend/src/lib/api/endpoints/admin.ts) (path) | `200 object` | `user, admin, admin:rw` | gap / R3T / A0 |
| `GET /api/admin/drive-policies/drift` | [admin.ts](../frontend/src/lib/api/endpoints/admin.ts) (path) | `200 array, WeakerDriveDto` | `user, admin, admin:ro` | gap / R3T / A0 |
| `GET /api/admin/drives` | [admin.ts](../frontend/src/lib/api/endpoints/admin.ts) (path) | `200 array, DriveDto` | `user, admin, admin:ro` | gap / R3T / A0 |
| `DELETE /api/admin/drives/{id}` | [admin.ts](../frontend/src/lib/api/endpoints/admin.ts) (path) | `204 empty` | `user, admin, admin:rw` | gap / R3T / A0 |
| `GET /api/admin/drives/{id}/members` | [admin.ts](../frontend/src/lib/api/endpoints/admin.ts) (path) | `200 array, GrantDto` | `user, admin, admin:ro` | gap / R3T / A0 |
| `POST /api/admin/drives/{id}/members` | [admin.ts](../frontend/src/lib/api/endpoints/admin.ts) (path) | `AdminAddDriveMemberDto` → `201 GrantDto` | `user, admin, admin:rw` | gap / R3T / A0 |
| `DELETE /api/admin/drives/{id}/members/{kind}/{sid}` | SDK | `204 empty` | `user, admin, admin:rw` | gap / R3T / A0 |
| `PATCH /api/admin/drives/{id}/members/{kind}/{sid}` | SDK | `AdminUpdateDriveMemberDto` → `200 GrantDto` | `user, admin, admin:rw` | gap / R3T / A0 |
| `POST /api/admin/transfer-ownership` | [admin.ts](../frontend/src/lib/api/endpoints/admin.ts) (path) | `TransferOwnershipDto` → `200 object` | `user, owner, admin:rw` | gap / R3U / A0 |
| `GET /api/admin/users` | [admin.ts](../frontend/src/lib/api/endpoints/admin.ts) (path) | `200 AdminUsersPageResponse` | `user, admin, admin:ro` | gap / R3T / A0 |
| `POST /api/admin/users` | [admin.ts](../frontend/src/lib/api/endpoints/admin.ts) (path) | `AdminCreateUserDto` → `201 FullUserDto` | `user, admin, admin:rw` | gap / R3U / A0 |
| `GET /api/admin/users/{id}` | [admin.ts](../frontend/src/lib/api/endpoints/admin.ts) (path) | `200 FullUserDto` | `user, admin, admin:ro` | gap / R3T / A0 |
| `DELETE /api/admin/users/{id}` | [admin.ts](../frontend/src/lib/api/endpoints/admin.ts) (path) | `200 object` | `user, admin, admin:rw` | gap / R3U / A0 |
| `PUT /api/admin/users/{id}/active` | [admin.ts](../frontend/src/lib/api/endpoints/admin.ts) (path) | `UpdateUserActiveDto` → `200 object` | `user, admin, admin:rw` | gap / R3U / A0 |
| `PUT /api/admin/users/{id}/password` | [admin.ts](../frontend/src/lib/api/endpoints/admin.ts) (path) | `AdminResetPasswordDto` → `200 object` | `user, admin, admin:rw` | gap / R3U / A0 |
| `POST /api/admin/users/{id}/promote-to-internal` | [admin.ts](../frontend/src/lib/api/endpoints/admin.ts) (path) | `200 PublicUserDto` | `user, admin, admin:rw` | gap / R3U / A0 |
| `PUT /api/admin/users/{id}/quota` | [admin.ts](../frontend/src/lib/api/endpoints/admin.ts) (path) | `UpdateUserQuotaDto` → `200 object` | `user, admin, admin:rw` | gap / R3T / A0 |
| `PUT /api/admin/users/{id}/role` | [admin.ts](../frontend/src/lib/api/endpoints/admin.ts) (path) | `UpdateUserRoleDto` → `200 object` | `user, admin, admin:rw` | gap / R3U / A0 |
| `GET /api/drives` | [admin.ts](../frontend/src/lib/api/endpoints/admin.ts) (path) | `200 array, DriveDto` | `user, files:ro` | live / A0 |
| `DELETE /api/drives/{id}` | [drives.ts](../frontend/src/lib/api/endpoints/drives.ts) (path) | `204 empty` | `user, files:rw` | gap / R3T / A0 |
| `GET /api/drives/{id}/members` | [drives.ts](../frontend/src/lib/api/endpoints/drives.ts) (path) | `200 array, GrantDto` | `user, files:ro, sharing:ro` | gap / R3T / A0 |
| `POST /api/drives/{id}/members` | [drives.ts](../frontend/src/lib/api/endpoints/drives.ts) (path) | `AddDriveMemberDto` → `201 GrantDto` | `user, files:rw, sharing:rw` | gap / R3T / A0 |
| `DELETE /api/drives/{id}/members/{kind}/{sid}` | SDK | `204 empty` | `user, files:rw` | gap / R3T / A0 |
| `PATCH /api/drives/{id}/members/{kind}/{sid}` | SDK | `UpdateDriveMemberDto` → `200 GrantDto` | `user, files:rw` | gap / R3T / A0 |
| `PATCH /api/drives/{id}/policies` | [drives.ts](../frontend/src/lib/api/endpoints/drives.ts) (path) | `UpdateDrivePoliciesDto` → `200 object` | `user, files:rw` | gap / R3T / A0 |
| `PATCH /api/drives/{id}/quota` | [admin.ts](../frontend/src/lib/api/endpoints/admin.ts) (path) | `UpdateDriveQuotaDto` → `200 object` | `user, files:rw` | gap / R3T / A0 |
| `GET /api/grants` | [grants.ts](../frontend/src/lib/api/endpoints/grants.ts) (path) | `200 array, GrantDto` | `user, sharing:ro` | gap / R3T / A0 |
| `POST /api/grants` | [grants.ts](../frontend/src/lib/api/endpoints/grants.ts) (path) | `CreateGrantDto` → `201 CreateGrantResponseDto` | `user, sharing:rw` | gap / R3T / A0 |
| `PUT /api/grants/role` | [grants.ts](../frontend/src/lib/api/endpoints/grants.ts) (path) | `UpdateGrantRoleDto` → `200 array, GrantDto` | `user, sharing:rw` | gap / R3T / A0 |
| `DELETE /api/grants/{id}` | [grants.ts](../frontend/src/lib/api/endpoints/grants.ts) (path) | `204 empty` | `user, sharing:rw` | gap / R3T / A0 |
| `GET /api/groups` | [groups.ts](../frontend/src/lib/api/endpoints/groups.ts) (path) | `200 GroupListDto` | `user, admin:ro` | gap / R3T / A0 |
| `POST /api/groups` | [groups.ts](../frontend/src/lib/api/endpoints/groups.ts) (path) | `CreateGroupRequest` → `201 GroupDto` | `user, admin:rw` | gap / R3T / A0 |
| `GET /api/groups/search` | [recipients.ts](../frontend/src/lib/api/endpoints/recipients.ts) (path) | `200 array, GroupDto` | `user, sharing:ro` | gap / R3T / A0 |
| `GET /api/groups/{id}` | [groups.ts](../frontend/src/lib/api/endpoints/groups.ts) (path) | `200 GroupDto` | `user, admin:ro` | gap / R3T / A0 |
| `DELETE /api/groups/{id}` | [groups.ts](../frontend/src/lib/api/endpoints/groups.ts) (path) | `204 empty` | `user, admin:rw` | gap / R3T / A0 |
| `PATCH /api/groups/{id}` | [groups.ts](../frontend/src/lib/api/endpoints/groups.ts) (path) | `UpdateGroupRequest` → `200 GroupDto` | `user, admin:rw` | gap / R3T / A0 |
| `GET /api/groups/{id}/effective-members` | SDK | `200 array` | `user, admin:ro` | gap / R3T / A0 |
| `GET /api/groups/{id}/members` | [groups.ts](../frontend/src/lib/api/endpoints/groups.ts) (path) | `200 array, GroupMemberDto` | `user, admin:ro` | gap / R3T / A0 |
| `POST /api/groups/{id}/members` | [groups.ts](../frontend/src/lib/api/endpoints/groups.ts) (path) | `AddSubjectGroupMemberRequest` → `201 object` | `user, admin:rw` | gap / R3T / A0 |
| `DELETE /api/groups/{id}/members/group/{gid}` | [groups.ts](../frontend/src/lib/api/endpoints/groups.ts) (path) | `204 empty` | `user, admin:rw` | gap / R3T / A0 |
| `DELETE /api/groups/{id}/members/user/{uid}` | [groups.ts](../frontend/src/lib/api/endpoints/groups.ts) (path) | `204 empty` | `user, admin:rw` | gap / R3T / A0 |
| `GET /api/users/{id}` | [users.ts](../frontend/src/lib/api/endpoints/users.ts) (path) | `200 PublicUserDto` | `user, sharing:ro` | gap / R3T / A0 |

### Shared resources and public links

| Method and path | Browser source | Request → success DTO | Rust route gate | Go parent / owner / input |
| --- | --- | --- | --- | --- |
| `GET /api/grants/incoming` | SDK | `200 array, GrantDto` | `user, sharing:ro` | gap / R3S / S1 |
| `GET /api/grants/incoming/resources` | [grants.ts](../frontend/src/lib/api/endpoints/grants.ts) (path) | `200 CursorListResponse_SharedWithMeItemDto` | `user, sharing:ro` | gap / R3S / S1 |
| `GET /api/grants/outgoing` | SDK | `200 array, GrantDto` | `user, sharing:ro` | gap / R3S / S1 |
| `GET /api/grants/outgoing/resources` | [grants.ts](../frontend/src/lib/api/endpoints/grants.ts) (path) | `200 CursorListResponse_OutgoingResourceItemDto` | `user, sharing:ro` | gap / R3S / S1 |
| `GET /api/s/{token}` | [share.ts](../frontend/src/lib/api/endpoints/share.ts) (path) | `200 ShareDto` | `public` | gap / R3S / S1 |
| `POST /api/s/{token}/verify` | [share.ts](../frontend/src/lib/api/endpoints/share.ts) (path) | `VerifyPasswordRequest` → `200 ShareDto` | `public` | gap / R3S / S1 |
| `GET /api/shares` | [shares.ts](../frontend/src/lib/api/endpoints/shares.ts) (path) | `200 array, ShareDto` | `user, sharing:ro` | gap / R3S / S1 |
| `POST /api/shares` | [shares.ts](../frontend/src/lib/api/endpoints/shares.ts) (path) | `CreateShareDto` → `201 ShareDto` | `user, sharing:rw` | gap / R3S / S1 |
| `GET /api/shares/{id}` | [shares.ts](../frontend/src/lib/api/endpoints/shares.ts) (path) | `200 ShareDto` | `user, sharing:ro` | gap / R3S / S1 |
| `PUT /api/shares/{id}` | [shares.ts](../frontend/src/lib/api/endpoints/shares.ts) (path) | `UpdateShareDto` → `200 ShareDto` | `user, sharing:rw` | gap / R3S / S1 |
| `DELETE /api/shares/{id}` | [shares.ts](../frontend/src/lib/api/endpoints/shares.ts) (path) | `204 empty` | `user, sharing:rw` | gap / R3S / S1 |

### File and trash operations

| Method and path | Browser source | Request → success DTO | Rust route gate | Go parent / owner / input |
| --- | --- | --- | --- | --- |
| `POST /api/batch/files/copy` | [batch.ts](../frontend/src/lib/api/endpoints/batch.ts) (path) | `BatchFileOperationRequest` → `200 object / 206 object` | `user, files:rw` | gap / R3N / N0 |
| `POST /api/batch/files/delete` | SDK | `BatchFileOperationRequest` → `200 object / 206 object` | `user, files:rw` | gap / R3N / N0 |
| `POST /api/batch/files/get` | SDK | `BatchFileOperationRequest` → `200 object / 206 object` | `user, files:rw` | gap / R3N / N0 |
| `POST /api/batch/files/move` | SDK | `BatchFileOperationRequest` → `200 object / 206 object` | `user, files:rw` | gap / R3N / N0 |
| `POST /api/batch/folders/copy` | [batch.ts](../frontend/src/lib/api/endpoints/batch.ts) (path) | `BatchFolderOperationRequest` → `200 object / 206 object` | `user, files:rw` | gap / R3N / N0 |
| `POST /api/batch/folders/create` | SDK | `BatchCreateFoldersRequest` → `201 object / 206 object` | `user, files:rw` | gap / R3N / N0 |
| `POST /api/batch/folders/delete` | SDK | `BatchFolderOperationRequest` → `200 object / 206 object` | `user, files:rw` | gap / R3N / N0 |
| `POST /api/batch/folders/get` | SDK | `BatchFolderOperationRequest` → `200 object / 206 object` | `user, files:rw` | gap / R3N / N0 |
| `POST /api/batch/folders/move` | SDK | `BatchFolderOperationRequest` → `200 object / 206 object` | `user, files:rw` | gap / R3N / N0 |
| `POST /api/batch/trash` | [photos.ts](../frontend/src/lib/api/endpoints/photos.ts) (path) | `BatchTrashRequest` → `200 object / 206 object` | `user, files:rw` | gap / R3N / N0 |
| `GET /api/files` | [files.ts](../frontend/src/lib/api/endpoints/files.ts) (path) | `200 array, FileDto / 304 empty` | `user, files:ro` | gap / R3N / N0 |
| `DELETE /api/files/{id}` | [files.ts](../frontend/src/lib/api/endpoints/files.ts) (path) | `204 empty` | `user, files:rw` | gap / R3N / N0 |
| `PUT /api/files/{id}/move` | [files.ts](../frontend/src/lib/api/endpoints/files.ts) (path) | `MoveFilePayload` → `200 FileDto` | `user, files:rw` | gap / R3N / N0 |
| `PUT /api/files/{id}/rename` | [files.ts](../frontend/src/lib/api/endpoints/files.ts) (path) | `200 FileDto` | `user, files:rw` | gap / R3N / N0 |
| `POST /api/folders` | [folders.ts](../frontend/src/lib/api/endpoints/folders.ts) (path) | `CreateFolderDto` → `201 FolderDto` | `user, files:rw` | live / N0 |
| `DELETE /api/folders/{id}` | [folders.ts](../frontend/src/lib/api/endpoints/folders.ts) (path) | `204 empty` | `user, files:rw` | gap / R3N / N0 |
| `PUT /api/folders/{id}/move` | [folders.ts](../frontend/src/lib/api/endpoints/folders.ts) (path) | `MoveFolderDto` → `200 FolderDto` | `user, files:rw` | gap / R3N / N0 |
| `PUT /api/folders/{id}/rename` | [folders.ts](../frontend/src/lib/api/endpoints/folders.ts) (path) | `RenameFolderDto` → `200 FolderDto` | `user, files:rw` | gap / R3N / N0 |
| `DELETE /api/trash/drive/{drive_id}` | [trash.ts](../frontend/src/lib/api/endpoints/trash.ts) (path) | `200 object` | `user, files:rw` | gap / R3N / N0 |
| `DELETE /api/trash/empty` | [trash.ts](../frontend/src/lib/api/endpoints/trash.ts) (path) | `200 object` | `user, files:rw` | gap / R3N / N0 |
| `DELETE /api/trash/files/{id}` | SDK | `200 object` | `user, files:rw` | gap / R3N / N0 |
| `DELETE /api/trash/folders/{id}` | SDK | `200 object` | `user, files:rw` | gap / R3N / N0 |
| `GET /api/trash/resources` | [trash.ts](../frontend/src/lib/api/endpoints/trash.ts) (path) | `200 CursorListResponse_TrashResourceItemDto` | `user, files:ro` | gap / R3N / N0 |
| `DELETE /api/trash/{id}` | [trash.ts](../frontend/src/lib/api/endpoints/trash.ts) (path) | `200 object` | `user, files:rw` | gap / R3N / N0 |
| `POST /api/trash/{id}/restore` | [trash.ts](../frontend/src/lib/api/endpoints/trash.ts) (path) | `200 object` | `user, files:rw` | gap / R3N / N0 |

### Search, Favorites and Recent

| Method and path | Browser source | Request → success DTO | Rust route gate | Go parent / owner / input |
| --- | --- | --- | --- | --- |
| `DELETE /api/admin/search/cache` | [search.ts](../frontend/src/lib/api/endpoints/search.ts) (path) | `200 object` | `user, admin, admin:rw` | gap / R3Q / N0 |
| `POST /api/favorites/batch` | [/files/[...path]](../frontend/src/routes/files/%5B...path%5D/+page.svelte) (path) | `BatchFavoritesRequest` → `200 BatchFavoritesResult` | `user, files:rw` | gap / R3Q / N0 |
| `GET /api/favorites/resources` | [favorites.ts](../frontend/src/lib/api/endpoints/favorites.ts) (path) | `200 CursorListResponse_FavoritesResourceItemDto` | `user, files:ro` | gap / R3Q / N0 |
| `POST /api/favorites/{item_type}/{item_id}` | [favorites.ts](../frontend/src/lib/api/endpoints/favorites.ts) (path) | `201 object` | `user, files:rw` | gap / R3Q / N0 |
| `DELETE /api/favorites/{item_type}/{item_id}` | [favorites.ts](../frontend/src/lib/api/endpoints/favorites.ts) (path) | `200 object` | `user, files:rw` | gap / R3Q / N0 |
| `DELETE /api/recent/clear` | [/recent](../frontend/src/routes/recent/+page.svelte) | `200 object` | `user, files:rw` | gap / R3Q / N0 |
| `GET /api/recent/resources` | [/recent](../frontend/src/routes/recent/+page.svelte) | `200 CursorListResponse_RecentResourceItemDto` | `user, files:ro` | gap / R3Q / N0 |
| `POST /api/recent/{item_type}/{item_id}` | SDK | `200 object` | `user, files:rw` | gap / R3Q / N0 |
| `DELETE /api/recent/{item_type}/{item_id}` | [/recent](../frontend/src/routes/recent/+page.svelte) | `200 object` | `user, files:rw` | gap / R3Q / N0 |
| `GET /api/search` | [search.ts](../frontend/src/lib/api/endpoints/search.ts) (path) | `200 SearchResourcesDto` | `user` | gap / R3Q / N0 |
| `GET /api/search/suggest` | [search.ts](../frontend/src/lib/api/endpoints/search.ts) (path) | `200 SearchSuggestionsDto` | `user` | gap / R3Q / N0 |

### Changes

| Method and path | Browser source | Request → success DTO | Rust route gate | Go parent / owner / input |
| --- | --- | --- | --- | --- |
| `GET /api/files/recent-changes` | [/changes](../frontend/src/routes/changes/+page.svelte) | `200 CursorListResponse_FileChangeItemDto` | `user, internal, files:ro` | gap / R3A / N0 |

### Preview, photo and music

| Method and path | Browser source | Request → success DTO | Rust route gate | Go parent / owner / input |
| --- | --- | --- | --- | --- |
| `GET /api/files/{id}/metadata` | [photos.ts](../frontend/src/lib/api/endpoints/photos.ts) (path) | `200 FileContentMetadataDto` | `visitor, files:ro` | gap / R3P / P0/P1 |
| `GET /api/files/{id}/thumbnail/{size}` | [files.ts](../frontend/src/lib/api/endpoints/files.ts) (path) | `200 image/webp / 204 empty / 304 empty` | `visitor, files:ro` | gap / R3P / P0/P1 |
| `PUT /api/files/{id}/thumbnail/{size}` | [files.ts](../frontend/src/lib/api/endpoints/files.ts) (path) | `201 object` | `user, files:rw` | gap / R3P / P0/P1 |
| `GET /api/people` | [people.ts](../frontend/src/lib/api/endpoints/people.ts) (path) | `200 array, PersonDto` | `user, faces:ro` | gap / R3P / P0/P1 |
| `DELETE /api/people/data` | SDK | `204 empty` | `user, faces:rw` | gap / R3P / P0/P1 |
| `GET /api/people/faces/{file_id}` | SDK | `200 array, FaceBoxDto` | `user, faces:ro` | gap / R3P / P0/P1 |
| `POST /api/people/merge` | SDK | `MergePeopleRequest` → `204 empty` | `user, faces:rw` | gap / R3P / P0/P1 |
| `POST /api/people/recluster` | SDK | `200 application/json` | `user, faces:rw` | gap / R3P / P0/P1 |
| `PATCH /api/people/{id}` | [people.ts](../frontend/src/lib/api/endpoints/people.ts) (path) | `RenamePersonRequest` → `204 empty` | `user, faces:rw` | gap / R3P / P0/P1 |
| `GET /api/people/{id}/photos` | [people.ts](../frontend/src/lib/api/endpoints/people.ts) (path) | `200 array` | `user, faces:ro` | gap / R3P / P0/P1 |
| `GET /api/photos/geo` | [photos.ts](../frontend/src/lib/api/endpoints/photos.ts) (path) | `200 array, GeoCluster` | `user, files:ro` | gap / R3P / P0/P1 |
| `GET /api/photos/resources` | [photos.ts](../frontend/src/lib/api/endpoints/photos.ts) (path) | `200 CursorListResponse_PhotoResourceItemDto` | `user, files:ro` | gap / R3P / P0/P1 |
| `GET /api/playlists` | [music.ts](../frontend/src/lib/api/endpoints/music.ts) (path) | `200 array, PlaylistDto` | `user, files:ro` | gap / R3P / P0/P1 |
| `POST /api/playlists` | [music.ts](../frontend/src/lib/api/endpoints/music.ts) (path) | `CreatePlaylistDto` → `201 PlaylistDto` | `user, internal, files:rw` | gap / R3P / P0/P1 |
| `GET /api/playlists/audio-metadata/{file_id}` | SDK | `200 AudioMetadataDto` | `user, files:ro` | gap / R3P / P0/P1 |
| `GET /api/playlists/{playlist_id}` | [music.ts](../frontend/src/lib/api/endpoints/music.ts) (path) | `200 PlaylistDto` | `user, files:ro` | gap / R3P / P0/P1 |
| `PUT /api/playlists/{playlist_id}` | [music.ts](../frontend/src/lib/api/endpoints/music.ts) (path) | `UpdatePlaylistDto` → `200 PlaylistDto` | `user, files:rw` | gap / R3P / P0/P1 |
| `DELETE /api/playlists/{playlist_id}` | [music.ts](../frontend/src/lib/api/endpoints/music.ts) (path) | `204 empty` | `user, files:rw` | gap / R3P / P0/P1 |
| `PUT /api/playlists/{playlist_id}/reorder` | [music.ts](../frontend/src/lib/api/endpoints/music.ts) (path) | `ReorderTracksDto` → `204 empty` | `user, files:rw` | gap / R3P / P0/P1 |
| `POST /api/playlists/{playlist_id}/share` | [music.ts](../frontend/src/lib/api/endpoints/music.ts) (path) | `SharePlaylistDto` → `204 empty` | `user, files:rw, sharing:rw` | gap / R3P / P0/P1 |
| `DELETE /api/playlists/{playlist_id}/share/{user_id}` | [music.ts](../frontend/src/lib/api/endpoints/music.ts) (path) | `204 empty` | `user, files:rw, sharing:rw` | gap / R3P / P0/P1 |
| `GET /api/playlists/{playlist_id}/shares` | [music.ts](../frontend/src/lib/api/endpoints/music.ts) (path) | `200 array, PlaylistShareInfoDto` | `user, files:ro, sharing:ro` | gap / R3P / P0/P1 |
| `GET /api/playlists/{playlist_id}/tracks` | [music.ts](../frontend/src/lib/api/endpoints/music.ts) (path) | `200 array, PlaylistItemDto` | `user, files:ro` | gap / R3P / P0/P1 |
| `POST /api/playlists/{playlist_id}/tracks` | [music.ts](../frontend/src/lib/api/endpoints/music.ts) (path) | `AddTracksDto` → `201 array, PlaylistItemDto` | `user, files:rw` | gap / R3P / P0/P1 |
| `DELETE /api/playlists/{playlist_id}/tracks/{file_id}` | [music.ts](../frontend/src/lib/api/endpoints/music.ts) (path) | `204 empty` | `user, files:rw` | gap / R3P / P0/P1 |

### Notifications

| Method and path | Browser source | Request → success DTO | Rust route gate | Go parent / owner / input |
| --- | --- | --- | --- | --- |
| `POST /api/grants/{id}/notify` | [grants.ts](../frontend/src/lib/api/endpoints/grants.ts) (path) | `200 NotifyOutcomeSetDto / 204 empty` | `user, sharing:rw` | gap / R3E / E0 |
| `GET /api/notifications` | [AppShell.svelte](../frontend/src/lib/components/AppShell.svelte) (path) | `200 NotificationListResponseDto` | `user, account:ro` | gap / R3E / E0 |
| `POST /api/notifications/read-all` | [notifications.ts](../frontend/src/lib/api/endpoints/notifications.ts) (path) | `200 MarkAllReadResponseDto` | `user, account:rw` | gap / R3E / E0 |
| `GET /api/notifications/unread` | [notifications.ts](../frontend/src/lib/api/endpoints/notifications.ts) (path) | `200 UnreadCountDto` | `user, account:ro` | gap / R3E / E0 |
| `DELETE /api/notifications/{id}` | [notifications.ts](../frontend/src/lib/api/endpoints/notifications.ts) (path) | `204 empty` | `user, account:rw` | gap / R3E / E0 |
| `POST /api/notifications/{id}/read` | [notifications.ts](../frontend/src/lib/api/endpoints/notifications.ts) (path) | `204 empty` | `user, account:rw` | gap / R3E / E0 |

### Office discovery

| Method and path | Browser source | Request → success DTO | Rust route gate | Go parent / owner / input |
| --- | --- | --- | --- | --- |
| `GET /api/wopi/editor-url` | [wopi.ts](../frontend/src/lib/api/endpoints/wopi.ts) (path) | `200 EditorUrlResponse` | `user, files:ro` | gap / R3C / E0 |

### Operator settings and cleanup

| Method and path | Browser source | Request → success DTO | Rust route gate | Go parent / owner / input |
| --- | --- | --- | --- | --- |
| `GET /api/admin/banners` | [admin.ts](../frontend/src/lib/api/endpoints/admin.ts) (path) | `200 array, OpsBanner` | `user, admin, admin:ro` | gap / R3O / O0 |
| `POST /api/admin/banners` | [admin.ts](../frontend/src/lib/api/endpoints/admin.ts) (path) | `OpsBannerInput` → `201 OpsBanner` | `user, admin, admin:rw` | gap / R3O / O0 |
| `PUT /api/admin/banners/{id}` | [admin.ts](../frontend/src/lib/api/endpoints/admin.ts) (path) | `OpsBannerInput` → `200 OpsBanner` | `user, admin, admin:rw` | gap / R3O / O0 |
| `DELETE /api/admin/banners/{id}` | [admin.ts](../frontend/src/lib/api/endpoints/admin.ts) (path) | `204 empty` | `user, admin, admin:rw` | gap / R3O / O0 |
| `GET /api/admin/dashboard` | [admin.ts](../frontend/src/lib/api/endpoints/admin.ts) (path) | `200 DashboardStatsDto` | `user, admin, admin:ro` | gap / R3O / O0 |
| `GET /api/admin/jobs` | [adminJobs.ts](../frontend/src/lib/api/endpoints/adminJobs.ts) (path) | `200 array, JobSummary` | `user, admin, admin:ro` | gap / R3O / O0 |
| `POST /api/admin/jobs/{name}/cancel` | [adminJobs.ts](../frontend/src/lib/api/endpoints/adminJobs.ts) (path) | `200 object` | `user, admin, admin:rw` | gap / R3O / O0 |
| `POST /api/admin/jobs/{name}/pause` | [adminJobs.ts](../frontend/src/lib/api/endpoints/adminJobs.ts) (path) | `200 object` | `user, admin, admin:rw` | gap / R3O / O0 |
| `GET /api/admin/jobs/{name}/runs` | [adminJobs.ts](../frontend/src/lib/api/endpoints/adminJobs.ts) (path) | `200 object` | `user, admin, admin:ro` | gap / R3O / O0 |
| `GET /api/admin/jobs/{name}/runs/{id}` | SDK | `200 object` | `user, admin, admin:ro` | gap / R3O / O0 |
| `GET /api/admin/jobs/{name}/runs/{id}/findings` | [adminJobs.ts](../frontend/src/lib/api/endpoints/adminJobs.ts) (path) | `200 object` | `user, admin, admin:ro` | gap / R3O / O0 |
| `POST /api/admin/jobs/{name}/trigger` | SDK | `200 object` | `user, admin, admin:rw` | gap / R3O / O0 |
| `GET /api/admin/notify/info` | [admin.ts](../frontend/src/lib/api/endpoints/admin.ts) (path) | `200 NotifyInfoDto` | `user, admin, admin:ro` | gap / R3O / O0 |
| `GET /api/admin/settings/appearance` | [admin.ts](../frontend/src/lib/api/endpoints/admin.ts) (path) | `200 AppearanceDto` | `user, admin, admin:ro` | gap / R3O / O0 |
| `PUT /api/admin/settings/appearance` | [admin.ts](../frontend/src/lib/api/endpoints/admin.ts) (path) | `SelectThemeDto` → `200 AppearanceDto` | `user, admin, admin:rw` | gap / R3O / O0 |
| `POST /api/admin/settings/appearance/reload` | [admin.ts](../frontend/src/lib/api/endpoints/admin.ts) (path) | `200 AppearanceDto` | `user, admin, admin:rw` | gap / R3O / O0 |
| `GET /api/admin/settings/storage` | [admin.ts](../frontend/src/lib/api/endpoints/admin.ts) (path) | `200 StorageSettingsDto` | `user, admin, admin:ro` | gap / R3O / O0 |
| `PUT /api/admin/settings/storage` | [admin.ts](../frontend/src/lib/api/endpoints/admin.ts) (path) | `SaveStorageSettingsDto` → `200 object` | `user, admin, admin:rw` | gap / R3O / O0 |
| `POST /api/admin/settings/storage/generate-key` | [admin.ts](../frontend/src/lib/api/endpoints/admin.ts) (path) | `200 object` | `user, admin, admin:rw` | gap / R3O / O0 |
| `GET /api/admin/smtp/info` | [admin.ts](../frontend/src/lib/api/endpoints/admin.ts) (path) | `200 SmtpInfoDto` | `user, admin, admin:ro` | gap / R3O / O0 |
| `POST /api/admin/smtp/test` | [admin.ts](../frontend/src/lib/api/endpoints/admin.ts) (path) | `SendSmtpTestDto` → `200 SmtpTestResultDto` | `user, admin, admin:rw` | gap / R3O / O0 |
| `GET /api/admin/webhook/info` | [admin.ts](../frontend/src/lib/api/endpoints/admin.ts) (path) | `200 WebhookInfoDto` | `user, admin, admin:ro` | gap / R3O / O0 |
| `POST /api/admin/webhook/test` | [admin.ts](../frontend/src/lib/api/endpoints/admin.ts) (path) | `200 WebhookTestResultDto` | `user, admin, admin:rw` | gap / R3O / O0 |
| `GET /api/i18n/locales` | SDK | `200 array, LocaleDto` | `public` | gap / R3O / O0 |
| `GET /api/i18n/locales/{locale_code}` | SDK | `200 object` | `public` | gap / R3O / O0 |
| `GET /api/i18n/translate` | SDK | `200 TranslationResponseDto` | `public` | gap / R3O / O0 |

### Rust transfer paths with Go adapters

| Method and path | Browser source | Request → success DTO | Rust route gate | Go parent / owner / input |
| --- | --- | --- | --- | --- |
| `GET /api/admin/dedup/check/{hash}` | SDK | `200 HashCheckAdminResponse` | `user, admin, admin:ro` | gap / R3 integration / T01–T11 |
| `POST /api/admin/dedup/recalculate` | SDK | `200 DedupStatsResponse` | `user, admin, admin:rw` | gap / R3 integration / T01–T11 |
| `GET /api/admin/dedup/stats` | SDK | `200 DedupStatsResponse` | `user, admin, admin:ro` | gap / R3 integration / T01–T11 |
| `GET /api/batch/download` | [files.ts](../frontend/src/lib/api/endpoints/files.ts) (path) | `200 application/zip` | `user, files:ro` | gap / R3 integration / T01–T11 |
| `POST /api/batch/download` | [files.ts](../frontend/src/lib/api/endpoints/files.ts) (path) | `BatchDownloadRequest` → `200 application/zip` | `user, files:rw` | gap / R3 integration / T01–T11 |
| `GET /api/dedup/blob/{hash}` | SDK | `200 application/octet-stream` | `user, files:ro` | gap / R3 integration / T01–T11 |
| `POST /api/dedup/check-batch` | [deltaUpload.ts](../frontend/src/lib/api/endpoints/deltaUpload.ts) (path) | `HashBatchRequest` → `200 HashBatchResponse` | `user, files:rw` | gap / R3 integration / T01–T11 |
| `GET /api/dedup/check/{hash}` | [dedup.ts](../frontend/src/lib/api/endpoints/dedup.ts) (path) | `200 HashCheckResponse` | `user, files:ro` | gap / R3 integration / T01–T11 |
| `POST /api/files/by-hash` | [deltaUpload.ts](../frontend/src/lib/api/endpoints/deltaUpload.ts) (path) | `CreateFileByHashRequest` → `200 FileDto / 201 FileDto` | `user, files:rw` | gap / R3 integration / T01–T11 |
| `PUT /api/files/delta/chunks` | [hooks.client.ts](../frontend/src/hooks.client.ts) (path) | `200 DeltaChunksResponse` | `user, files:rw` | gap / R3 integration / T01–T11 |
| `POST /api/files/delta/commit` | SDK | `DeltaCommitRequest` → `200 FileDto / 201 FileDto` | `user, files:rw` | gap / R3 integration / T01–T11 |
| `POST /api/files/delta/download` | SDK | `DeltaDownloadRequest` → `200 application/octet-stream` | `user, files:rw` | gap / R3 integration / T01–T11 |
| `POST /api/files/delta/negotiate` | SDK | `DeltaNegotiateRequest` → `200 DeltaNegotiateResponse` | `user, files:rw` | gap / R3 integration / T01–T11 |
| `POST /api/files/upload` | [files.ts](../frontend/src/lib/api/endpoints/files.ts) (path) | `201 FileDto` | `user, files:rw` | gap / R3 integration / T01–T11 |
| `PUT /api/files/{id}/content` | [files.ts](../frontend/src/lib/api/endpoints/files.ts) (path) | `200 FileDto` | `user, files:rw` | gap / R3 integration / T01–T11 |
| `GET /api/files/{id}/manifest` | SDK | `200 DeltaManifestResponse / 304 empty` | `user, files:ro` | gap / R3 integration / T01–T11 |
| `GET /api/folders/{id}/download` | [folders.ts](../frontend/src/lib/api/endpoints/folders.ts) (path) | `200 application/zip` | `visitor, files:ro` | gap / R3 integration / T01–T11 |
| `POST /api/uploads` | SDK | `CreateUploadRequest` → `201 CreateUploadResponseDto` | `user, files:rw` | gap / R3 integration / T01–T11 |
| `DELETE /api/uploads/{upload_id}` | SDK | `204 empty` | `user, files:rw` | gap / R3 integration / T01–T11 |
| `HEAD /api/uploads/{upload_id}` | SDK | `200 UploadStatusResponseDto` | `user, files:ro` | gap / R3 integration / T01–T11 |
| `PATCH /api/uploads/{upload_id}` | SDK | `200 ChunkUploadResponseDto` | `user, files:rw` | gap / R3 integration / T01–T11 |
| `POST /api/uploads/{upload_id}/complete` | SDK | `CompleteUploadRequest` → `201 CompleteUploadResponse` | `user, files:rw` | gap / R3 integration / T01–T11 |

### Recipient directory

| Method and path | Browser source | Request → success DTO | Rust route gate | Go parent / owner / input |
| --- | --- | --- | --- | --- |
| `GET /api/address-books/{book_id}/contacts` | [contacts.ts](../frontend/src/lib/api/endpoints/contacts.ts) (path) | `200 array, ContactDto` | `user, contacts:ro` | gap / R3T or R3U / A0 |

### Suite or protocol operations outside 001

| Method and path | Browser source | Request → success DTO | Rust route gate | Go parent / owner / input |
| --- | --- | --- | --- | --- |
| `GET /api/address-books` | [contacts.ts](../frontend/src/lib/api/endpoints/contacts.ts) (path) | `200 array, AddressBookResponse` | `user, contacts:ro` | gap / Rust only / - |
| `POST /api/address-books` | [contacts.ts](../frontend/src/lib/api/endpoints/contacts.ts) (path) | `CreateAddressBookRequest` → `201 AddressBookResponse` | `user, internal, contacts:rw` | gap / Rust only / - |
| `PUT /api/address-books/{book_id}` | SDK | `UpdateAddressBookRequest` → `200 AddressBookResponse` | `user, contacts:rw` | gap / Rust only / - |
| `DELETE /api/address-books/{book_id}` | SDK | `204 empty` | `user, contacts:rw` | gap / Rust only / - |
| `POST /api/address-books/{book_id}/contacts` | [contacts.ts](../frontend/src/lib/api/endpoints/contacts.ts) (path) | `CreateContactRequest` → `201 ContactDto` | `user, contacts:rw` | gap / Rust only / - |
| `GET /api/address-books/{book_id}/contacts/{contact_id}` | SDK | `200 ContactDto` | `user, contacts:ro` | gap / Rust only / - |
| `PUT /api/address-books/{book_id}/contacts/{contact_id}` | SDK | `UpdateContactRequest` → `200 ContactDto` | `user, contacts:rw` | gap / Rust only / - |
| `DELETE /api/address-books/{book_id}/contacts/{contact_id}` | SDK | `204 empty` | `user, contacts:rw` | gap / Rust only / - |
| `GET /api/address-books/{book_id}/groups` | SDK | `200 array, ContactGroupDto` | `user, contacts:ro` | gap / Rust only / - |
| `POST /api/address-books/{book_id}/groups` | SDK | `ContactGroupNameRequest` → `201 ContactGroupDto` | `user, contacts:rw` | gap / Rust only / - |
| `GET /api/address-books/{book_id}/groups/{group_id}` | SDK | `200 ContactGroupDto` | `user, contacts:ro` | gap / Rust only / - |
| `PUT /api/address-books/{book_id}/groups/{group_id}` | SDK | `ContactGroupNameRequest` → `200 ContactGroupDto` | `user, contacts:rw` | gap / Rust only / - |
| `DELETE /api/address-books/{book_id}/groups/{group_id}` | SDK | `204 empty` | `user, contacts:rw` | gap / Rust only / - |
| `GET /api/address-books/{book_id}/groups/{group_id}/contacts` | SDK | `200 array, ContactDto` | `user, contacts:ro` | gap / Rust only / - |
| `POST /api/address-books/{book_id}/groups/{group_id}/contacts` | SDK | `AddContactToGroupRequest` → `204 empty` | `user, contacts:rw` | gap / Rust only / - |
| `DELETE /api/address-books/{book_id}/groups/{group_id}/contacts/{contact_id}` | SDK | `204 empty` | `user, contacts:rw` | gap / Rust only / - |
| `GET /api/auth/app-passwords` | [profile.ts](../frontend/src/lib/api/endpoints/profile.ts) | `200 AppPasswordListResponseDto` | `user, security:ro` | gap / Rust only / - |
| `POST /api/auth/app-passwords` | [profile.ts](../frontend/src/lib/api/endpoints/profile.ts) | `CreateAppPasswordRequestDto` → `200 AppPasswordCreatedResponseDto` | `user, security:rw` | gap / Rust only / - |
| `DELETE /api/auth/app-passwords/{id}` | [profile.ts](../frontend/src/lib/api/endpoints/profile.ts) | `200 AppPasswordRevokeResponseDto` | `user, security:rw` | gap / Rust only / - |
| `POST /api/auth/device/authorize` | SDK | `DeviceAuthorizeRequestDto` → `200 DeviceAuthorizeResponseDto` | `public` | gap / Rust only / - |
| `GET /api/auth/device/devices` | SDK | `200 array, DeviceInfoDto` | `user, security:ro` | gap / Rust only / - |
| `DELETE /api/auth/device/devices/{id}` | SDK | `204 empty` | `user, security:rw` | gap / Rust only / - |
| `POST /api/auth/device/token` | SDK | `DeviceTokenRequestDto` → `200 DeviceTokenSuccessDto` | `public` | gap / Rust only / - |
| `GET /api/auth/device/verify` | [/device](../frontend/src/routes/device/+page.svelte) | `200 DeviceVerifyInfoDto` | `user, security:ro` | gap / Rust only / - |
| `POST /api/auth/device/verify` | [/device](../frontend/src/routes/device/+page.svelte) | `DeviceVerifyRequestDto` → `200 DeviceVerifyActionResponseDto` | `user, security:rw` | gap / Rust only / - |
| `GET /api/calendars` | [calendars.ts](../frontend/src/lib/api/endpoints/calendars.ts) (path) | `200 array, CalendarResponse` | `user, calendar:ro` | gap / Rust only / - |
| `POST /api/calendars` | [calendars.ts](../frontend/src/lib/api/endpoints/calendars.ts) (path) | `CreateCalendarRequest` → `201 CalendarResponse` | `user, calendar:rw` | gap / Rust only / - |
| `PUT /api/calendars/{calendar_id}` | [calendars.ts](../frontend/src/lib/api/endpoints/calendars.ts) (path) | `UpdateCalendarRequest` → `200 CalendarResponse` | `user, calendar:rw` | gap / Rust only / - |
| `DELETE /api/calendars/{calendar_id}` | [calendars.ts](../frontend/src/lib/api/endpoints/calendars.ts) (path) | `204 empty` | `user, calendar:rw` | gap / Rust only / - |
| `GET /api/calendars/{calendar_id}/events` | [calendars.ts](../frontend/src/lib/api/endpoints/calendars.ts) (path) | `200 array, CalendarEventResponse` | `user, calendar:ro` | gap / Rust only / - |
| `POST /api/calendars/{calendar_id}/events` | [calendars.ts](../frontend/src/lib/api/endpoints/calendars.ts) (path) | `SaveEventRequest` → `201 CalendarEventResponse` | `user, calendar:rw` | gap / Rust only / - |
| `PUT /api/calendars/{calendar_id}/events/{event_id}` | [calendars.ts](../frontend/src/lib/api/endpoints/calendars.ts) (path) | `SaveEventRequest` → `200 CalendarEventResponse` | `user, calendar:rw` | gap / Rust only / - |
| `DELETE /api/calendars/{calendar_id}/events/{event_id}` | [calendars.ts](../frontend/src/lib/api/endpoints/calendars.ts) (path) | `204 empty` | `user, calendar:rw` | gap / Rust only / - |

### Migration and legacy storage controls

| Method and path | Browser source | Request → success DTO | Rust route gate | Go parent / owner / input |
| --- | --- | --- | --- | --- |
| `POST /api/admin/storage/entries/{name}/rotate` | [admin.ts](../frontend/src/lib/api/endpoints/admin.ts) (path) | `202 empty` | `user, admin, admin:rw` | gap / R4 / O0 |
| `GET /api/admin/storage/migration` | [admin.ts](../frontend/src/lib/api/endpoints/admin.ts) (path) | `200 MigrationStateDto` | `user, admin, admin:ro` | gap / R4 / O0 |
| `POST /api/admin/storage/migration/pause` | SDK | `200 object` | `user, admin, admin:rw` | gap / R4 / O0 |
| `POST /api/admin/storage/migration/resume` | SDK | `200 object` | `user, admin, admin:rw` | gap / R4 / O0 |
| `POST /api/admin/storage/migration/start` | SDK | `StartMigrationDto` → `200 object` | `user, admin, admin:rw` | gap / R4 / O0 |
| `GET /api/admin/storage/write-lock` | [admin.ts](../frontend/src/lib/api/endpoints/admin.ts) (path) | `200 BackendWriteLockStatusDto` | `user, admin, admin:ro` | gap / R4 / O0 |
| `POST /api/admin/storage/write-lock` | [admin.ts](../frontend/src/lib/api/endpoints/admin.ts) (path) | `AcquireExternalLockDto` → `200 BackendWriteLockStatusDto` | `user, admin, admin:rw` | gap / R4 / O0 |
| `DELETE /api/admin/storage/write-lock` | [admin.ts](../frontend/src/lib/api/endpoints/admin.ts) (path) | `200 BackendWriteLockStatusDto` | `user, admin, admin:rw` | gap / R4 / O0 |

<!-- end-generated-route-register -->
### Connect route families to the UI

| Browser entry | Route family and required behavior |
| --- | --- |
| Login, Upgrade, Account and Profile | Password and magic-link submission already share the login page. OIDC authorization is a browser navigation, its callback and logout are provider traffic. Admin session management lists and revokes actual sessions. Own-session routes exist in the SDK and the Rust router. The scan did not establish a shipped self-session UI. The setup status comes from config. [Login page](../frontend/src/routes/login/+page.svelte), [auth caller](../frontend/src/lib/api/endpoints/auth.ts), [profile caller](../frontend/src/lib/api/endpoints/profile.ts). |
| Files list, Favorites, Recent and toolbar | Rename and move use the per-kind wrapper. Bulk copy submits separate file and folder requests. Trash restoration and permanent deletion use the trash entry ID. Favorite state is private and list pages rely on typed file/folder unions and nullable cursor. Treat SDK-only batch calls as API reference until selected UI use is verified. [Files page](../frontend/src/routes/files/%5B...path%5D/+page.svelte), [trash caller](../frontend/src/lib/api/endpoints/trash.ts), [batch caller](../frontend/src/lib/api/endpoints/batch.ts). |
| Search and Changes | Suggestions use the query prefix and full results carry type, order, filters and pagination. R3Q applies live visibility to both. Changes uses peer activity and cursor grouping. Search's admin cache action requires admin even when ordinary search is enabled. [Search caller](../frontend/src/lib/api/endpoints/search.ts), [Changes](../frontend/src/routes/changes/+page.svelte). |
| Admin, Groups and drive configuration | Users, Drives, Sessions, and Groups load separate collections. Drive detail, policy/quota dialogs and recipients mix route scope, current resource membership and admin override. Match member delete/patch URLs assembled by the caller and keep list/update DTOs compatible. Test the same quota through an actual transfer. [Admin caller](../frontend/src/lib/api/endpoints/admin.ts), [drive caller](../frontend/src/lib/api/endpoints/drives.ts), [drive configuration](../frontend/src/routes/config/drive/%5Buuid%5D/+page.svelte). |
| Shared and Shared with me | Incoming and outgoing resource list DTOs include the grant and allowed file/folder/drive row. Keep single-resource copy-link, update and revoke actions and current metadata for intact targets. Raw grant list SDK operations remain parity evidence. [Shared page](../frontend/src/routes/shared/+page.svelte), [incoming page](../frontend/src/routes/shared-with-me/+page.svelte). |
| Photos, Music and player | Thumbnail and metadata callers use file IDs. Photos geo adds a bounding box and zoom. Music playlist membership, track order, share and audio metadata are separate from file stream authorization. Treat legacy cover multipart as an R2 adapter gap. [Photo callers](../frontend/src/lib/api/endpoints/photos.ts), [music callers](../frontend/src/lib/api/endpoints/music.ts), [player store](../frontend/src/lib/stores/player.svelte.ts). |
| Notifications and Editing | The inbox lists, counts unread, marks a single item or all, and deletes a notification. WebSocket provides a private refetch hint and the text editing data plane. Launch Office through the WOPI host page. [Inbox caller](../frontend/src/lib/api/endpoints/notifications.ts), [collaboration page](../frontend/src/routes/collab/%5BfileId%5D/+page.svelte). |
| Operations and deployment | Appearance panel and settings call operator routes conditionally. Confirm version/health, flags, job failures, supported provider settings, and static assets. Locale bundles are served as assets for common UI work; legacy translation API rows are parity reference. [Admin jobs](../frontend/src/lib/api/endpoints/adminJobs.ts), [SPA entry](../frontend/src/app.html). |

### Registrations and proposed routes outside OpenAPI

| Method and path | Browser action and contract | Go parent and owner |
| --- | --- | --- |
| `GET, HEAD /ready` | Deployment readiness. 200 or 503 JSON `status,db`, DB probe with deadline. Test healthy and interrupted PG. | Live, integration/O0. |
| `GET, HEAD /api/version` | About and candidate identity. Public `version,source_sha`. | Live, integration/O0. |
| `GET /health`, `GET /metrics` | Rust liveness, and optional metrics on its own listener. Use operator-scoped deployment access and configured listener only. | Gap, R3O. |
| `GET, HEAD /themes/active.css` | Theme stylesheet boot request. Serve CSS, correct content type and validator, with valid default asset when customization is disabled. | V1 recorded a boot diagnostic. R3O/integration. |
| `GET, HEAD /_app/*`, `/locales/*`, `/vendors/*`, `/workers/*`, `/service-worker.js`, `/manifest.webmanifest` and SPA deep links | Public static/SPA requests. Verify the served manifest and worker source, asset HEAD/cache, actual locale and theme, bad asset 404, and no SPA HTML for API errors. | Conditional on supplied SPA artifact. Integration/O0. |
| `POST /api/web/uploads` | Declare `folder_id,name,size_bytes,sha256,conflict`, UUID Idempotency-Key, replacement fields if needed. 201 or replay 200 with status. Cookie/CSRF, live target grant and limits. | Live T01/T02. |
| `PUT /api/web/uploads/{id}/parts/{index}` | Raw body and `X-Part-SHA256`; 200 durable part receipt. Actor/session owner and current target authorization. | Live T03/T07. |
| `GET /api/web/uploads/{id}` | 200 confirmed parts, missing ranges, state or receipt. Owner and current authorization. | Live T03/T04/T05. |
| `POST /api/web/uploads/{id}/complete` | 200 immutable receipt after final grant, fence, quota and version CAS. | Live T02/T05/T06/T07. |
| `DELETE /api/web/uploads/{id}` | Idempotent cancellation or committed outcome for owner, CSRF. | Live T06. |
| `POST /api/web/archives` | Bounded `file_ids` and `folder_ids`, JSON `ArchiveStatus` with immutable manifest. Actor/visitor rules and current original access per entry. Cookie user only at V1. | Live private, integration and R3S for public/S0/S1. |
| `GET /api/web/archives/{id}` | Owner/visitor-bound status DTO with pending, ready, failed or expired semantics. Conceal unknown or no-longer-authorized manifest. | Live private, integration and R3S/S0. |
| `GET, HEAD /api/web/archives/{id}/content` | Native ZIP and stable validators. Recheck every manifest item before any headers that disclose artifact existence. | Live private, integration and R3S/S0. |
| `POST /api/drives` | Create in Admin or Files drive management. Rust has a route outside the spec. Use `CreateDriveDto` with shared kind, name, owner and quota. Expect 201 `DriveDto` after current owner/creator policy, then fetch members and quota. Secondary personal drive creation stays unsupported. | Gap, R3T/A0. |
| `POST /api/admin/settings/oidc/test`, `POST /api/admin/settings/storage/test` | Admin form validates configured synthetic provider or storage settings. Preserve result/error DTOs from `admin.ts`. Never expose configured secret values. | Gap, R3U or R3O/O0. |
| `GET, POST /api/admin/external-mounts`, `DELETE /api/admin/external-mounts/{id}` | Conditional admin inventory, create and remove with `ExternalMount` data in the SPA. Gate ordinary file browsing and download on the same provider and permission checks. | Gap, R3O/O0. |
| `GET, POST /api/admin/plugins`, `DELETE /api/admin/plugins/{id}`, `PUT /api/admin/plugins/{id}/enabled` | Rust optional plugin controls. Plain Go advertises no plugin subsystem. Hide these controls and deny direct requests in the target package. | Gap, R3O verifies deployment flags/O0. |
| `GET, DELETE /api/admin/plugins/{id}/logs`, `GET /api/admin/plugins/{id}/logs/stream`, `GET, PUT /api/admin/plugins/{id}/retention` | Rust optional admin-only logging, SSE and retention controls. Same plugin capability. | Gap, R3O/O0. |
| `GET /magic/v1/{token}`, `POST /magic/v1/{token}/resend` | Browser email redemption and resend. Require enabled method, rate limit and single-use TTL, issue correct session on redemption, preserve redirects and avoid revealing existence. | Gap, R3U/I0. |
| `POST /api/rt/ticket` | Session plus CSRF and configured DPoP. Opaque one-use ticket with TTL, carrying the caller's current scope. Visitor excluded. | Gap, R3E/E0. |
| `GET /api/rt/ws` | Origin-checked 101 through `oxi.ticket.<uuid>` subprotocol. Validate topic- and frame-level access. Revoke subscription on access loss. | Gap, R3E/E0. |
| `GET /wopi/supported-extensions`, `GET /wopi/edit/{file_id}` | Discovery returns string array. Host page returns HTML with appropriate CSP and current token/resource policy. | Gap, R3C/E0. |
| `GET /wopi/files/{file_id}`, `POST /wopi/files/{file_id}` | CheckFileInfo JSON; lock operations using WOPI headers. Validate callback credential, file binding, lock and live grant. | Gap, R3C/E0. |
| `GET, POST /wopi/files/{file_id}/contents` | Immutable original bytes or conditional body save, editor lock and permission recheck. History and quota participate in commit. | Gap, R3C/E0. |
| History list, original and restore | R3F's issued HTTP contract is authoritative. Expected actions are list versions, GET/HEAD original bound to file plus version, and conditional POST restore against observed head. Add DTOs only after reconciling R3F's exact registration; the accepted parent offers none. | Gap, R3F/H0. |
| `GET /api/admin/operations`, `GET /api/admin/operations/export` | Proposed R3A routes. Owner enters actor/time/action/drive filters, reads cursor page or saves authorized CSV. | Gap, R3A/A0. |
| `GET, HEAD /api/web/files/{id}/preview` | Proposed R3P representation. Update the SPA inline helper and select it for viewer and media streams. Accept only formats with safe renderable representations. | Gap, R3P/P0/P1. |
| `POST /api/s/{token}/downloads` | Proposed R3S intent for enabled logical counting. Takes chosen resource or archive selection and a caller-generated UUID key, returns a short-lived scoped same-origin URL. | Gap, R3S/S1. |

The existing `GET /api/files/{id}` chooses metadata only on `metadata=true` and otherwise returns an attachment. The SPA's `inline=true` helper currently shares that path. Keep the original byte contract and move inline consumers to the preview representation. The Rust EXIF/metadata route at `GET /api/files/{id}/metadata` has a different response. R3P owns version-bound thumbs, safe MIME and file authorization for both derivative and native responses. Inspect audio/cover requests, thumbnails written by browsers and metadata/reporting side effects before retiring fallback code. [Go selector](../internal/webbase/http.go), [Go byte response](../internal/download/http.go), [SPA file URL helpers](../frontend/src/lib/api/endpoints/files.ts), [photo metadata caller](../frontend/src/lib/api/endpoints/photos.ts).

The SPA currently suppresses the viewer when a capped link is exhausted and preflights some native downloads through link metadata. Update both branches with the T12 distinction between preview access and a new original intent. Confirm a valid old intent still supports Range retry, even after the cap. The Rust public page exchanges `/api/s/{token}` or password verification for a share cookie, then uses ordinary folder/file paths and `?share=<link-id>`. Its success object carries `id, item_id, item_type, item_name, max_downloads, download_count`. Handle password-required 401 with `requiresPassword`, unknown 404, and authorized known expiry 410. Recheck the exact active link, destination subtree, representation and operation under the public-link policy at request time. A share ID selects from the authorized ring and cannot create authority. Preserve access when the same person opens two independent links. Authenticated users keep their own normal authority when browsing outside a link. Require current share/download grant for repeated GET, conditional GET, HEAD, 206 and ready ZIP, including child file grants. For optional counts, bind the intent to actor/visitor, link, selection and immutable version or archive. Serialize one first admitted qualifying GET with link policy and budget in PostgreSQL. Reuse the intent on browser Range/retry, including after exhaustion caused by that same intent, subject to current grant and expiry. Use current policy checks before evaluating validators. Preserve old counters and limits on import, and verify the behavior of migrated links explicitly before switching counting semantics. [Public page](../frontend/src/routes/s/%5Btoken%5D/+page.svelte), [public client DTO](../frontend/src/lib/api/endpoints/share.ts), [share owner client](../frontend/src/lib/api/endpoints/shares.ts).

Retain ordinary folder/file/resource permission checks for signed-in shares. Member visibility is independent of listing administrator role. For group CRUD require admin where the Rust role declarations do, while group search and the system recipient directory keep their ordinary caller policies. Use current resource visibility in profile lookups to avoid external user enumeration. Distinguish group guest status, drive membership, effective inherited role, grant expiry, link authority and browser session scope. R3T owns the first core; R3S owns share link and incoming/outgoing page adapters after those core signatures are stable. [Grant caller](../frontend/src/lib/api/endpoints/grants.ts), [group caller](../frontend/src/lib/api/endpoints/groups.ts), [recipient resolver](../frontend/src/lib/api/endpoints/recipients.ts), [Rust policy declaration](../src/interfaces/api/routes.rs).

Keep realtime frames aligned with AsyncAPI, including folder invalidation, job events, user authorization, private notifications and collab. A ticket must be bound to the issuing session and consumed once. Recheck `folder:{folderId}` and `collab:{fileId}` against live resource access, same-user channels against identity, and `job:{jobName}` against operator role. Read-only clients cannot send editor writes. Reconfirm permissions when an editor publishes after socket reconnect or a grant change. [AsyncAPI definition](../resources/gen/asyncapi.json), [bus client](../frontend/src/lib/message-bus/client.svelte.ts), [WOPI caller](../frontend/src/lib/api/endpoints/wopi.ts).

### Known gaps at the accepted Go parent

- Config, status, file metadata, and drive/folder DTOs cover the V1 path. Compare their fields and gates to every new SPA consumer as batches land. Rust `GET /api/status` has the full authenticated status payload. Go currently emits `readonly: false`. The Rust `visitor` flags in the register describe intended configured parity and do not attest Go cookie-ring support.
- Some SDK routes have no browser import call or appear only in direct handlers, declaration comments or fallback helpers. Check action reachability through the mounted page. The unversioned generated spec has gaps including drive creation, realtime and asset routes. Use handler registration and actual wire responses to verify any change in contract.
- Older comments retain `/api/auth/status`, `/api/auth/oidc/providers`, and the retired bespoke `/api/admin/jobs/runs/purge`. Use config and the registered job protocol. Embedded themes, root mounts and base-path installs need a packaged-build check.
- The accepted package has no Go feature implementation for history, browser preview, public visitor authorization, WebSocket/WOPI, or R4 migration. Scoped transfer tests exercise modules and real PostgreSQL. V1 supplies full R2 process evidence. V2 still requires a fresh integrated browser result for each selected entry and flag, including Firefox and WebKit.

### Plan 006 关闭与 V2/R4 验收回填（2026-12-08）

上述 R3 后续缺口、Go 发行切换与 V2/R4 上线门槛已由 Plan 006（PR-1 至 PR-5）全部关闭：
- **PR-1 (`0157fe9f`)**：修复关闭 WOPI 点击 Office 文件误报 `/api/wopi/*` 404；
- **PR-2 (`3318be71` / `b9e53c3b`)**：补齐授权列表（incoming/outgoing）、共享盘删除/策略控制面（v12 迁移）与群组删除路由；
- **PR-3 (`8fd1a445`)**：补齐 002 F1 主动暂停/继续、F4 离职资产移交（v13 迁移）与仅上传收集箱；
- **PR-4 (`15794608` / `edf20b03`)**：切换 `Dockerfile`（Go 1.26，镜像 `67.1 MB`，冷启动 `0.657 s`）、Compose/WOPI 联调、发行 CI 及独立监听 `/metrics`；
- **PR-5**：交付 `cmd/oxicloud-legacy-import` 离线幂等导入与 R4 切换/备份恢复/GC 演练，通过 **V2 三浏览器（Chromium 151 / Firefox 152 / WebKit 26.5）`63/63 PASS`（零跳过）** 及 **10,000 注册用户压测**（`/api/folders/{id}/resources` P95 `30.37 ms`、`/api/auth/me` P95 `13.41 ms`、RSS `151.09 MiB`）。
- **延后至 `plans/007+`**：S3/Azure 对象存储后端、`places`/`faces`/`video_thumbnails` 媒体增强、压缩包在线浏览、图片 OCR。
