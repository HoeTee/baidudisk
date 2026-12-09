# Upload integration

The upload module binds an upload to its authenticated owner, normalized destination and declared SHA-256. The owner can resume with any current eligible session. Create keys and receipts survive staging cleanup and service restart. A fresh operation key is required to send a different file or choose a different conflict policy.

## I1 composition

Register `pgupload.SchemaSQL` as an ordered, one-time migration after creating `oxi_go` and before readiness passes. Run it through the same migration transaction and ledger as the core schema. Upload tables deliberately keep the catalog, session, and registry behind transactional ports. Keep the pool, backend identity, limits, and staging root consistent for all workers on this host.

```go
import (
    pgupload "github.com/AtalayaLabs/OxiCloud/internal/postgres/upload"
    "github.com/AtalayaLabs/OxiCloud/internal/upload"
)

// core implements pgupload.Authority, pgupload.Catalog and pgupload.Preparations.
store, err := pgupload.New(pool, core, core, core, backendName, pgupload.DefaultLimits())
if err != nil {
    return err
}
uploads, err := upload.NewService(store, immutableObjectStore, paths.Staging, upload.DefaultConfig())
if err != nil {
    return err
}
register := func(mux *http.ServeMux) {
    upload.Register(mux, uploads, authenticateUpload)
}
// Pass register to server.Handler alongside base and download registrars.
```

`authenticateUpload` has signature `func(*http.Request, bool) (contract.Principal, error)`. Resolve the server-side cookie identity and validate Origin and session-bound CSRF when the boolean is true. Return a typed `*upload.Error` for stable HTTP outcomes and leave resource permission checks to the SQL authority adapter.

| Port | Contract in the caller's `pgx.Tx` |
| --- | --- |
| `Authority.LockLiveSession(context.Context, pgx.Tx, contract.Principal) (time.Time, error)` | Lock the session first. Verify identity, internal-user scope, expiry and revocation. Acquire the shared policy fence next and return the locked session's expiry. Revocation takes a conflicting lock on the same session row. |
| `Authority.AuthorizeUpload(context.Context, pgx.Tx, contract.Principal, upload.Declaration) error` | Read current folder write and applicable replacement grants with DB time and the policy fence already held. Perform no additional row locking. Return `ErrNotFound` for hidden targets and `ErrForbidden` for visible denials. |
| `Catalog.LockPublication(context.Context, pgx.Tx, contract.Principal, upload.Declaration) error` | Lock applicable quota accounts in stable kind/ID order, then parent and namespace, then applicable file rows in stable ID order. Respect these locks in every operation that can change those rows. Leave namespace conflict and version decisions to publication. |
| `Catalog.PublishUpload(context.Context, pgx.Tx, pgupload.Publication) (contract.PublishedFile, contract.VersionID, error)` | Under the preheld locks, enforce the unified file/folder slot, normalized name, conflict policy, expected replacement file/version, and nonnegative logical usage within both quotas. Preserve old version references, including on failed or identical-content replacement. Install a durable reference to the reserved generation before releasing its preparation. Return the file snapshot, the new version UUID and a typed domain error where applicable. |
| `Preparations.ReserveUploadObject(context.Context, pgx.Tx, upload.Attempt) error` | Register the exact server-assigned backend/key, size and digest as a preparation under the shared registry fence. Do not grant file access by digest or deduplicate physical keys based on claims. |
| `Preparations.ReleaseUploadObject(context.Context, pgx.Tx, upload.Attempt) error` | Release the preparation using the same registry fence. The core generation-fenced GC decides when an unreferenced generation may be deleted. Keep the preparation until this call or successful publication, including while an attempt is past its lease and its writer may still be active. |

The final transaction calls `LockLiveSession`, `LockPublication`, locks the upload and its attempt, validates the bound part manifest, calls `AuthorizeUpload` and checks expiry again with DB time. `PublishUpload`, durable receipt insertion and the committed state then succeed together or roll back together. The claim transaction acquires the authority fence, locks the upload, records the attempt, then calls `ReserveUploadObject`. Cleanup locks the upload and attempts before releasing preparations in backend/key order. All port callbacks use their supplied transaction for PostgreSQL operations and keep external I/O outside it.

Schedule `uploads.Sweep(ctx, 100)` at startup and periodically with a service-owned cancellable context. Retry and log errors. Staging capacity is released after physical staging cleanup. Expired or cancelled preparations become eligible for core GC after their writer fence is released. The uploader never deletes objects. The default limits are 8 MiB parts, 16 GiB per file, up to 2,048 parts per file, 32 GiB total staged reservation, 8,192 total part slots and 4,096 charged sessions. Set limits for available storage at deployment.

This local staging implementation coordinates processes through OS file locks on one shared local staging root. Each acknowledged index has one durable path under `uploads-v1/<session UUID>`. Each completion verifies staged SHA-256 and the exact byte length, then streams the same immutable parts into `ObjectStore.Put`. No assembly copy is stored. Independent staging roots against the same catalog require a distributed staging fence and are outside this implementation. Receipts, keys and terminal records are retained in PostgreSQL. A metadata retention policy beyond the advertised retry window is a separate operation.

## Reproduce the scoped agreement test

From the repository root in PowerShell, create a new disposable PostgreSQL container and let Docker choose its loopback port.

```powershell
docker run --detach --name oxicloud-u1-agreement --publish 127.0.0.1::5432 --env POSTGRES_USER=u1_fixture --env POSTGRES_PASSWORD=u1_local_synthetic --env POSTGRES_DB=u1_fixture postgres:18.2-alpine3.23
docker exec oxicloud-u1-agreement pg_isready -U u1_fixture -d u1_fixture
$u1Port = (docker port oxicloud-u1-agreement 5432/tcp).Split(':')[-1]
$env:OXICLOUD_U1_TEST_DATABASE_URL = "postgres://u1_fixture:u1_local_synthetic@127.0.0.1:$u1Port/u1_fixture?sslmode=disable"
go test -count=1 -v ./internal/postgres/upload -run '^TestPostgreSQLUploadAgreement$'
```

The test creates `oxi_go`, applies the embedded migration, and creates the separate fixture core schema using `fixture_test.sql`. Each actor gets a fresh session, folder, current upload and replacement grants, and separate drive and user quota rows. The test uses independent temporary staging and object directories and a new loopback HTTP listener per service. It sends a synthetic cookie and CSRF pair. PostgreSQL applies real quota and registry transactions. The immutable object fixture writes actual local files. To repeat the test, create a fresh database named with the `u1_fixture` prefix and point the environment variable at it.

This tests the upload module with transactional fixture adapters. V1 owns evidence for the I1 adapters, login, browser picker and resume, proxy behavior, original download and ZIP delivery on the integrated candidate.
