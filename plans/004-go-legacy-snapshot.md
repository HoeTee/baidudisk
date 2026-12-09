# Verify a Go read against a Rust snapshot

L0 checks that the browser-only Go rewrite can keep existing file bytes, stable IDs, and read access. The probe reads one quiesced synthetic PostgreSQL database and its matching local object capture. C0 continues to refuse legacy databases at startup.

## Run the fixture

Run these commands from a clean local L0 checkout. Use Docker with the B0 image ID `sha256:5e28281587a25dcc43dc4404f43e5c61866c900598efafb1b519cbb9e921d56c` and `postgres:18.2-alpine3.23` available. Python 3 and the Go toolchain must be on PATH. The artifact directory must exist. Pass a new path for the fixture evidence.

```powershell
$candidate = git rev-parse HEAD
$env:GOOS = 'linux'
$env:GOARCH = 'amd64'
$env:CGO_ENABLED = '0'
go build -ldflags "-X main.sourceSHA=$candidate" -o "$artifact/oxicloud-legacy-probe" ./cmd/oxicloud-legacy-probe
Remove-Item Env:/GOOS, Env:/GOARCH, Env:/CGO_ENABLED
python cmd/oxicloud-legacy-probe/fixture.py "$artifact/evidence" --binary "$artifact/oxicloud-legacy-probe" --source-sha $candidate
```

The script creates and cleans up its own named containers and network. It uses synthetic users and keys. It keeps `snapshot.sql`, `objects.tar`, `fixture-manifest.json`, and `probe-input.json` in the evidence directory. The dump includes synthetic authentication material. The independent SQLx ledger check regenerates 130 SHA-384 values from the pinned Rust commit `6b696fd0364cd749fc60d27057d0ad72d7c184d8`. The probe checks their ordered SHA-256 and the database capture identifier before reading application rows.

The fixture uploads files through Rust. The small plaintext and encrypted fixtures begin as one-piece manifests. While Rust is stopped, the script removes only those two manifest rows, leaving their existing blob rows and file IDs intact. It replaces the synthetic historical plaintext object's ciphertext with its exact uploaded bytes at the same BLAKE3 locator. The fixture suppresses startup and scheduled jobs so `backend_rechunk` does not convert the objects back into manifests. Rust restarts, reads both transformed whole objects, and logs a BLAKE3 rescue for the historical plaintext. The 9 MiB file keeps its Rust-generated ordered manifest. The script stops Rust again to freeze the source before the Go checks.

The dedicated login has SELECT on the enumerated source tables. The probe refuses privileged roles and starts each run in a read-only repeatable-read transaction. The checker also attempts a no-row UPDATE in a read-write transaction and expects an ACL denial. Docker mounts the original object volume read-only for Go. An isolated temporary filesystem holds verified plaintext, and the script checks that every invocation leaves it empty. Two successful runs must return identical JSON and leave the source SQL dump and object archive byte-identical.

## Use the encrypted original for D1

Read the `encrypted` row from `fixture-manifest.json` and extract `objects.tar` into a dedicated source directory. The local locator is `.blobs/10/10748b2436625a30754f9c815a6977aae5dda7beab643825ddb31494521d6ce2.blob`. The synthetic AES-256 key is the sequence of bytes 0 through 31. Its fingerprint is `630dcd2966c43366`.

Pass the captured object root, a disjoint writable spool directory, the layout with the row's BLAKE3 and size, and the synthetic keyring to `internal/legacy.NewReader`. Use `layout.Ref()` as the pinned reference for the frozen `contract.ObjectReader` interface. The whole original has 65,553 bytes. Send `Range: bytes=65533-65547` and compare the 15 returned bytes and their SHA-256 with `span-encrypted` in `rust-bytes.json`. The fixture's manifest example also covers a 42-byte range that crosses the first chunk boundary. Use the SHA-256 values in the generated fixture, together with the HTTP status and Content-Range, for T10.

Treat the fixture objects as immutable for the full read lifetime. The probe verifies every piece and the complete BLAKE3 before it returns a stream, then seeks within the verified spool. The probe caps one piece at 64 MiB and one original at 1 GiB. Allow for one full original and its verification work per open when evaluating T10. The production download service needs its own concurrency and spool budget.

## R4 gates

The probe verifies original Argon2id registrations by username and email. It issues no sessions. OPAQUE login, the matching Rust ServerSetup, OIDC issuer/subject login, external identity flows, and credential import remain upgrade gates. Headerless ciphertext and zero-fingerprint OXCPT have decoding paths. The pinned reference fixture covers headerless plaintext and AES-GCM v1 with a nonzero fingerprint. Remote and multi-entry stores, nonlocal mounts, counted, passworded, or folder shares, and reactivation of legacy sessions need separate upgrade evidence.

Complete the destination import and verify duplicate-free retries before a production run. Rehearse backup restoration, verify authorization and trash with the full migration inventory, then gate cutover on matching bytes and a tested recovery path for post-cutover writes.
