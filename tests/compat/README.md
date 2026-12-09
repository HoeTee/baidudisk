# Web compatibility

Run the same browser workflow against an explicit server artifact and a new PostgreSQL database. The launcher requires Docker, Bash, Python 3.11+, Node.js, and Playwright with Chromium. Set `PYTHON=python` in Git Bash when Windows exposes Python as `python.exe`. Use `--playwright /path/to/node_modules/playwright-core` and `--chromium /path/to/chrome` to select an installed module and browser. Without these flags Node resolves `playwright` next to the test and Playwright selects its Chromium.

```sh
git archive 6b696fd0364cd749fc60d27057d0ad72d7c184d8 | tar -x -C "$REFERENCE"
(cd "$REFERENCE/frontend" && npm ci && VITE_E2E=1 npm run build)
(cd "$REFERENCE" && SQLX_OFFLINE=true OXICLOUD_VERSION=rust-6b696fd0 \
  cargo build --locked --features dev --bin oxicloud)

bash tests/compat/run.sh --server reference --profile snapshot \
  --executable "$REFERENCE/target/debug/oxicloud" --static-dir "$REFERENCE/static-dist" \
  --source-sha 6b696fd0364cd749fc60d27057d0ad72d7c184d8 \
  --build-id rust-6b696fd0 --snapshot-large-path multipart-fallback --evidence "$EVIDENCE"

bash tests/compat/run.sh --server go --profile go --suite web-transfer \
  --executable "$GO_BIN" --static-dir "$SPA" \
  --source-sha "$GO_SHA" --build-id "$GO_BUILD_ID" --evidence "$EVIDENCE"
```

Use a new, empty directory for `REFERENCE`. Add `.exe` to the native executable path on Windows. Use an already built and approved image ID with `--image sha256:…` in place of the reference executable and SPA flags. Keep `--profile snapshot` for an image built from the pinned commit. The cached release research command uses `--profile release-0.10.1 --image sha256:e51843bdb8967ca825bc9b14dd3a35519591b52d4f9beadedd86646129077cf6`. The release profile expects multipart for the 9 MiB fixture and a 409 on a same-name picker upload.

The snapshot profile expects upload preflight and a same-name dialog with skip selected by default. It checks for a successful Delta commit by default. Use `--snapshot-large-path multipart-fallback` to reproduce an observed snapshot fallback. Chromium reported that the reference worker's Content Security Policy blocked WebAssembly. The fallback check requires the Delta worker request and a successful multipart commit, and still verifies the large object's bytes in the saved ZIP.

Each invocation gets its own network, PostgreSQL container and database, loopback origin, object directory, staging directory, temporary directory and Chromium profile. Docker allocates published ports for containers. For a native executable the launcher selects a free loopback port before spawning, and startup fails if the process exits or the HTTP identity differs. Image runs use an anonymous object volume and separate temporary filesystems for staging and `TMPDIR`. Native runs use directories under the run directory. Use an evidence directory outside the checkout. The launcher removes the containers and network it created and keeps the evidence. It uses the local PostgreSQL image `postgres:18.2-alpine3.23` by default. `--postgres-image` selects another local image.

## Go candidate

Build the native binary from a clean candidate checkout. Complete the frontend checks before the build so that they do not rewrite SvelteKit's generated bootstrap while Vite is building.

```sh
GO_SHA=$(git rev-parse HEAD)
GO_BUILD_ID="go-i1-${GO_SHA:0:12}"
go build -buildvcs=true -ldflags "-X main.version=$GO_BUILD_ID -X main.sourceSHA=$GO_SHA" -o "$GO_BIN" ./cmd/oxicloud
(cd frontend && npm ci && VITE_E2E=1 npm run build)
SPA="$PWD/static-dist"
```

The runner checks the binary's Go VCS revision and clean flag before allocating services. It verifies `/ready`, the reported source SHA and build ID, and the executable digest before browser traffic. Its evidence includes a SHA-256 manifest for the built SPA. Run the browser suite with the invocation above. It covers setup and password login, refresh with session-bound CSRF, picker uploads using resumable parts, receipt digests, same-name skip, Range and stale If-Range, native downloads, a nested folder picker with an empty file, selection and folder ZIPs, and logout.

For a separate V1 run, choose a unique name, a free loopback application port, and a new data directory outside the checkout. The example assumes a local PostgreSQL image, a Windows Git Bash shell using the native binary, or Bash on Linux using its native build. Set `OXICLOUD_PUBLIC_ORIGIN` to an explicit HTTPS origin when serving behind a TLS-terminating proxy. Direct HTTP mutations accept loopback origins.

```sh
docker run -d --name "$V1_PG" -p 127.0.0.1::5432 \
  -e POSTGRES_DB=v1_fixture_browser -e POSTGRES_USER=v1_fixture \
  -e POSTGRES_PASSWORD=v1_local_synthetic postgres:18.2-alpine3.23
PG_PORT=$(docker port "$V1_PG" 5432/tcp | cut -d: -f2)
docker exec "$V1_PG" pg_isready -U v1_fixture -d v1_fixture_browser

export DATABASE_URL="postgres://v1_fixture:v1_local_synthetic@127.0.0.1:$PG_PORT/v1_fixture_browser?sslmode=disable"
export OXICLOUD_SERVER_HOST=127.0.0.1 OXICLOUD_SERVER_PORT="$V1_HTTP_PORT"
export OXICLOUD_STORAGE_PATH="$V1_DATA/objects" OXICLOUD_STAGING_PATH="$V1_DATA/staging"
export OXICLOUD_ARCHIVE_PATH="$V1_DATA/archives" OXICLOUD_STATIC_PATH="$SPA"
export OXICLOUD_JWT_SECRET=v1_synthetic_launcher_value
"$GO_BIN"
```

Go takes no arguments. It applies the ordered migrations to an empty dedicated database before readiness. On restart use the same database and the same object, upload staging, and archive roots. Stop the first process before restarting. PostgreSQL catalogs containing legacy schemas or SQLx history are refused without applying Go migrations. Go serves the SPA only when `OXICLOUD_STATIC_PATH` is supplied. The archive root defaults to a sibling of the staging directory when omitted.

Create the initial operator in the browser setup screen, or use the following request against the isolated origin. Then use the real password login in the browser.

```sh
ORIGIN="http://127.0.0.1:$V1_HTTP_PORT"
curl --fail "$ORIGIN/api/version"
curl --fail "$ORIGIN/ready"
curl --fail "$ORIGIN/api/setup" -H "Origin: $ORIGIN" -H 'Content-Type: application/json' \
  -d '{"username":"v1","email":"v1@example.test","password":"GoCompat-Owner-Only!"}'
OXICLOUD_COMPAT_DB="$DATABASE_URL" go run ./tests/compat/go-fixture seed v1@example.test
```

The last command seeds a synthetic peer with email `go-peer@example.test` and password `GoCompat-Peer-Only!`, a personal drive for the peer and a shared drive for both users. It prints the IDs needed for the browser and SQL assertions. The fixture CLI is separate from the product executable. On a disposable loopback fixture database it accepts `revoke GRANT_UUID`, `restore GRANT_UUID`, `expire-upload UPLOAD_UUID`, `expire-archive ARCHIVE_UUID`, and `expire-access USER_UUID`. Grant updates take the PostgreSQL policy fence. Keep test accounts and infrastructure local. For loss of the first completion response, let the test proxy receive the completed upstream response before discarding the downstream response. Use one application process at a time for restart, with the same persistent storage roots.

Return HTTP 200 and JSON `{"status":"ok","db":"ok"}` from `GET /ready` after storage and database initialization, including a database query. Return 503 while the server cannot serve the database. Return HTTP 200 from `GET /api/version` with `version` equal to the build ID and `source_sha` equal to the full source commit. Embed both values at build time. The launcher verifies the executable SHA-256 before and after startup and queries both endpoints before sending browser traffic. Put the executable selected by the test on disk before invoking the launcher. A missing or non-executable file exits with status 2 before allocating any test resources.

The stale `If-Range` test expects a full 200 on Go and a 206 on the Rust profiles. The Go profile uses the R2 contract and checks the advertised transfer capability and part and final receipt responses before checking saved bytes. The Rust snapshot and release profiles remain comparison runs.

The run directory contains `commands.jsonl`, `identity.json`, `http-identity.json`, `resources.json`, `fixtures.json`, `workload.json`, server logs, `browser-report.json`, the saved original and ZIP, `zip-entries.json`, and `result.json`. Chromium records the URL and saved bytes for a native download. The HTTP probe checks the status and bytes at that URL. A failed check exits nonzero. Check the report for the last completed scenario if the run ends early. If Docker has exhausted its default address pools, check that a private subnet does not overlap host routes or Docker networks, then pass it with `--docker-subnet`.

## Transfer inputs and controls

The fixture generator uses constant bytes for both small originals and the different-content same-name input. It expands a fixed SHAKE-256 input to 9 MiB for the large object. The fixture manifest records each SHA-256 and byte count. Use the same seed with recorded sizes and indexes for any expanded load input.

| Control | Record alongside a baseline or candidate |
| --- | --- |
| Files | Bytes per file, number of files, name and folder distribution, selected ZIP entries, repeat content, and upload part size |
| Workload | Active browser contexts, active users, transfer concurrency per user, upload/download split, registered-user count, request interval, and warm or cold cache |
| Proxy | Direct or proxied, implementation and version, HTTP version and TLS, buffering and temporary path, body limit, idle and upstream timeouts, rate, latency and interruption point |
| Server | Artifact and SPA identity, CPU and memory limits, PostgreSQL image and pool size, object storage backend and encryption, data and staging filesystem |
| Observation | Elapsed time, browser request counts and bytes, client and server memory, staging high-water mark, object bytes read and written, status counts, and SHA-256 results |

The browser suite runs one user and one upload at a time over direct loopback. It establishes correctness and request paths. It has no performance threshold.

## Web route map at the Rust snapshot

The reference contracts are [OpenAPI](../../resources/gen/openapi.json), [AsyncAPI](../../resources/gen/asyncapi.json), the [registered HTTP routes](../../src/interfaces/api/routes.rs), and the [SvelteKit adapter](../../frontend/svelte.config.js).

| Web consumer | Route or contract | R0 coverage |
| --- | --- | --- |
| `routes/login/+page.svelte`, `lib/api/endpoints/auth.ts`, session store | `GET /api/config`, `POST /api/setup`, `POST /api/auth/login`, `GET /api/auth/me`, refresh and logout | Browser config and login, HTTP setup. OPAQUE, device flows, refresh and logout remain open. |
| `routes/files/[...path]/+page.svelte`, `lib/api/endpoints/folders.ts` | `GET /api/folders`, `GET /api/folders/{id}/resources`, folder metadata and ancestors | Open the personal file tree and observe its requests. Nested tree navigation and metadata errors remain open. |
| File picker, upload orchestration, `lib/api/endpoints/deltaUpload.ts` | Folder upload preflight, dedup by hash, `POST /api/files/upload`, Delta negotiate, chunks and commit, `PUT /api/files/{id}/content` | Picker, small and large upload, same-name default. Replacement race, keep-both, drop and folder selection remain open. |
| File selection bar and native download links | `GET /api/files/{id}`, `POST /api/batch/download`, `GET /api/folders/{id}/download` | Native original and multi-select ZIP with byte assertions. HTTP Range and validators. Directory ZIP and preview remain open. |
| File tree drive switcher, drive management and sharing dialogs | `/api/drives`, `/api/drives/{id}/members`, policies and quota, `/api/grants/*`, `/api/shares` | Mapped. Shared-drive traversal, grants, quotas, and administration remain open. |
| `routes/s/[token]/+page.svelte` and share-ring transport | `GET /api/s/{token}`, `POST /api/s/{token}/verify`, then ordinary authorized folder and file GETs | Mapped. Password challenge, expiry, revoke, and visitor Range remain open. |
| SvelteKit, i18n and theme loading | SPA `index.html` fallback for `/login`, `/files/…`, `/shared`, and `/s/…`. `/_app/*`, `/locales/*`, `/workers/*`, `/vendors/*`, `/service-worker.js` | The browser must load the real shell and boot. Asset cache behavior and other SPA entry points remain open. |
| API transport and error presentation | OpenAPI status and error bodies, including `error_type`. Policy is projected as `x-oxicloud-policy`. Keep API errors as API responses on paths where the SPA has no contract. | Transfer statuses and successful response bodies. Dedicated REST error-shape and authorization cases remain open. |
| Message bus, file tree, permission invalidation, notifications, jobs and collaborative editor | `/api/rt/ws` in AsyncAPI. `folder:{folderId}`, `user:{userId}:authz`, `user:{userId}:notifications`, `job:{jobName}`, `collab:{fileId}`. JSON-RPC subscriptions, `rt.event`, revocation and binary Yjs frames. | Mapped. Reconnect, event payloads, revocation and collaboration remain open. |
| Runtime probes | `GET /ready` and `GET /api/version` in the HTTP router | Both verified before browser traffic. |

This suite covers the R0 workflow (`--suite web-transfer`) as well as the full V2 cross-browser acceptance suite (`--suite v2`) and the 10,000-user scale benchmark (`tests/compat/bench_10k.py`).

## V2 cross-browser acceptance suite

Run the full V2 matrix (`T01–T12` plus `I0`, `N0`, `H0`, `A0`, `P0`, `P1`, `S0`, `S1`, `E0`, `O0`, zero skips) across Chromium, Firefox, and WebKit against a clean Go candidate binary and built SPA:

```sh
bash tests/compat/run.sh --server go --profile go --suite v2 --browser all \
  --executable "$GO_BIN" --static-dir "$SPA" \
  --source-sha "$GO_SHA" --build-id "$GO_BUILD_ID" \
  --playwright "$PLAYWRIGHT_CORE" --evidence "$EVIDENCE"
```

Use `--browser chromium|firefox|webkit|all` to select one engine or all three sequentially (each runs against an isolated PostgreSQL 18.2 database, storage directory, and Go process, writing per-browser `v2-report.json` and a combined `v2-summary.json`). Optional overrides: `--browser-channel msedge`, `--chromium`, `--firefox`, `--webkit`.

## 10,000-user scale benchmark

Seed 10,000 registered users (with personal drives, root folders, grants, quotas, and 50 files in the benchmark user's root folder) into a disposable PostgreSQL 18.2 container and measure steady-state latency and RSS against the native Go binary:

```sh
python tests/compat/bench_10k.py \
  --executable "$GO_BIN" \
  --evidence "$EVIDENCE/bench-10k" \
  --users 10000 --folder-files 50 --requests 200 --concurrency 8 \
  --max-p95-ms 150 --max-rss-mib 512
```

The harness emits `bench-10k-report.json` and `explain.txt` (`EXPLAIN (ANALYZE, BUFFERS)` for hot queries) and exits non-zero if `/api/folders/{id}/resources` P95 > 150 ms, `/api/auth/me` P95 > 150 ms, or Go RSS > 512 MiB.
