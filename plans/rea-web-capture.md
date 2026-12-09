# Capture browser transfer evidence for V1 and V2

Use this procedure on the exact Go build under acceptance. Keep the browser
transfer assertions, sanitized HTTP capture, and REA result together in that
acceptance run's evidence directory. See the [transfer acceptance matrix](web-transfer-research.md#可复查的验收矩阵).

## Identify the running candidate

1. Start the Go candidate with the verification stage's launcher and its own
   `http://127.0.0.1:<port>` listener, PostgreSQL database, object store, and staging directory.
   Use a fresh browser context and a disposable local test account. Block
   navigation and requests to other origins for the transfer probe. Keep
   Playwright tracing, network recording, storage export, and video disabled.
2. Record the expected integration SHA, the checkout SHA and dirty state, the
   exact executable path, its SHA-256, and its Go build information. Tie the PID
   or container identity to the loopback listener using the launcher record.
   Confirm the launcher selected Go and that the embedded or launcher-verified
   build SHA matches the integration SHA. A successful readiness probe alone
   cannot identify the executable. A missing executable or mismatched SHA
   fails the run.
3. Record the readiness status from that listener. Save a build marker from
   the response only if the candidate exposes one as a non-sensitive field.
   Record Node, Playwright, browser, and REA versions.

```powershell
git rev-parse HEAD
git status --short --branch
Get-FileHash -Algorithm SHA256 -LiteralPath $candidateExe
go version -m $candidateExe
curl.exe --fail --silent --show-error --output NUL --write-out '%{http_code}\n' "$base/ready"
if ($LASTEXITCODE -ne 0) { throw 'Candidate readiness failed' }
```

## Exercise the transfer and retain its metadata

1. After login, start observing before the browser action. Use the real file
   chooser or download control in the candidate UI. For an upload, assert the
   successful UI state and the committed listing or receipt. For a download,
   await Playwright's `download` event before reading the saved file. Hash the
   input and the original downloaded bytes, and assert equality. For ZIP cases,
   compare hashes of extracted entries. Record assertions independently of REA.
2. Prefer a connected REA scenario when its actions support the transfer and
   its output can be restricted to safe metadata at capture time. Check the
   active MCP catalog and installed command schema. On REA CLI 6.7.0, use
   Playwright for file selection. The installed scenario schema has click and
   wait actions but no file-input action. Do not enable body capture, header
   values, snapshots, or storage collection for authenticated transfers. Use the
   Playwright recorder below if live REA cannot establish redaction before
   output or cannot observe the selected action.
3. Export an allowlisted HAR from in-memory browser response events. Map an
   exact method and observed loopback pathname to a fixed public route alias.
   Use aliases for every dynamic path segment, including share and session IDs.
   For example, a candidate's `POST /api/web/uploads/<actual-id>/complete`
   becomes `POST /api/web/uploads/synthetic-id/complete`. Use the candidate
   routes and test selectors established by V1 or V2. Paths absent from the
   map are omitted. Never export a browser's raw HAR for later cleanup.

The recorder below is the implementation used by the E0 fixture. Save it as
`capture-transfer.cjs` next to your Playwright probe. Call
`captureTransfer(context, base, routes)` after login and before the first
transfer action. Call the returned function after the expected UI and response
assertions finish.

```javascript
const assert = require('node:assert/strict');

function captureTransfer(context, base, routes) {
  const origin = new URL(base).origin;
  assert.equal(new URL(origin).hostname, '127.0.0.1');
  const records = [];
  const observe = response => {
    const url = new URL(response.url());
    if (url.origin !== origin) return;
    const method = response.request().method();
    const alias = routes.get(method + ' ' + url.pathname);
    if (!alias) return;
    assert.match(method, /^(GET|HEAD|POST|PUT|DELETE)$/);
    assert.match(alias, /^\/[a-z0-9/-]+$/);
    records.push({
      method, url: origin + alias, status: response.status(),
      observedAt: new Date().toISOString(),
    });
  };
  context.on('response', observe);

  return () => {
    context.off('response', observe);
    assert.ok(records.length, 'no matching browser responses');
    const entries = records.map(({ method, url, status, observedAt }) => ({
      startedDateTime: observedAt,
      time: 0,
      request: {
        method, url, httpVersion: '', headers: [], queryString: [],
        cookies: [], headersSize: -1, bodySize: -1,
      },
      response: {
        status, statusText: '', httpVersion: '', headers: [], cookies: [],
        content: { size: -1, mimeType: '' }, redirectURL: '',
        headersSize: -1, bodySize: -1,
      },
      cache: {},
      timings: { send: -1, wait: -1, receive: -1 },
    }));
    return JSON.stringify({
      log: { version: '1.2', creator: { name: 'Playwright response events', version: '1' }, entries },
    }, null, 2);
  };
}

module.exports = { captureTransfer };
```

4. Verify the serialization in memory before writing it. Assert that only the
   supplied aliases appear as URLs and that each selected method, alias, and
   expected response status appears. Check for empty headers, cookies, query
   arrays, and redirect URLs. Check that request `postData` and response
   `content.text` are absent. Scan for the test credential, cookie, bearer
   token, share secret, and body canaries without logging their values. The
   recorder copies only constructed aliases, methods, statuses, and observation
   timestamps. Cookies and headers of any name, URL query values and fragments,
   and raw bodies never enter the HAR. Write only the validated serialization.
5. Keep the limits of the capture in the report. The HAR time is the time the
   browser reported a response, with wire timings, sizes, redirects, and version
   fields unavailable. The sample recorder retained the upload `201`. Chromium
   reported the attachment via the separate download event, with no matching
   Playwright response event. If the selected transfer has no response event,
   capture a browser upload or record the missing metadata alongside the
   executable download assertions.

## Analyze the sanitized HAR

In this shell, MCP tool discovery exposed no REA tools. The installed launcher
below reports REA 6.7.0 on Node 24.18.0. Use a connected
`inspect_web_network_capture` tool if available. The installed CLI accepts the
following arguments. Set `$harPath` and `$evidencePath` to absolute paths in the
acceptance run's evidence directory. Write UTF-8 JSON, since Windows PowerShell's default
redirection can produce UTF-16.

```powershell
$rea = 'C:/Users/lenovo/AppData/Local/npm-cache/_npx/a1722018f28f9df2/node_modules/rea-agents/scripts/rea.mjs'
node $rea --version
node $rea inspect-web-network-capture --help
$json = node $rea inspect-web-network-capture $harPath har --format json --full-output
if ($LASTEXITCODE -ne 0) { throw 'REA HAR inspection failed' }
$result = ($json -join "`n") | ConvertFrom-Json
if ($result.data.evidence_id -cnotmatch '^ev_[0-9a-f]{64}$') { throw 'Missing REA Evidence ID' }
if ($result.data.normalized_result.total_records -lt 1) { throw 'Empty REA result' }
[IO.File]::WriteAllText($evidencePath, ($json -join "`n"))
Get-FileHash -Algorithm SHA256 -LiteralPath $harPath,$evidencePath
$result.data.evidence_id
$result.data.normalized_result | Select-Object format,total_records,runtime_attribution
```

Record the Evidence ID, file hashes, tool version, observed routes and status
codes, and any missing observations. This REA adapter classifies the sample as
retained HAR producer evidence with runtime attribution `unknown`. Use the
launcher record to establish build identity and the browser assertions to
establish what the user saw and which bytes were saved. If REA inspection
fails, retain the validated HAR, tool diagnostic, browser assertions, and
hashes. Mark the REA step blocked and leave the Evidence ID absent.

## Trace the E0 inputs

E0 read the files in
`C:/Users/lenovo/AppData/Local/Temp/oxitrans-hobw745` offline.

- `baidu-web-rea.json` matched SHA-256
  `51D5E27FFF68AB9FF175B04FAA0875E792E95FFC90D18E226E2D3E6E8B9416C1`
  and Evidence ID
  `ev_a85822f33c6962a9a780758b48a81c6715338ec3547b9a3a730056f84209b755`.
  The recorded browser launched Chromium, navigated from `/disk/main` to
  `/login`, and stayed there after a wait. The login URL's redirect parameter
  points to the public entry. The scenario retained its final URL and zero
  network events, with header values and both bodies disabled. The record
  provides no HTTP response codes, redirect hops, or authenticated transfer
  observations.
- `release-http.json` reports `/ready` 200 and upload 201. Recreating the
  16,384-byte fixture reproduced the saved full and partial content digests.
  The record shows suffix 206, invalid range 416, matching conditional 304,
  and stale `If-Range` 206. It records one matching entry in the batch ZIP.
- `release-browser.json` records file-picker uploads of 12,345 and 9,437,184
  bytes with `POST /api/files/upload` 201 and byte equality on readback.
  Both summaries identify release `0.10.1`. The [research record](web-transfer-research.md#已做的运行验证)
  attributes the running image to
  `sha256:e51843bdb8967ca825bc9b14dd3a35519591b52d4f9beadedd86646129077cf6`.
  The summaries contain no image digest or Git build binding. The source
  reference `6b696fd0364cd749fc60d27057d0ad72d7c184d8` is independently pinned.

## Reproduce the E0 fixture

The evidence directory is
`C:/Users/lenovo/AppData/Local/Temp/oxicloud-go-run_0a299e3b35ac/E0`.
The sample binds an ephemeral loopback port and uses a fresh Playwright context
on Chromium 158.0.8127.89. It posts a 21-byte synthetic file through the file
chooser and saves it through the browser download manager. The fixture checks
the uploaded and saved SHA-256 against the input. Its test credentials and body
canaries were present on the loopback transfer and absent from the retained
HAR and REA output. The input and saved digest is
`548c5385caf14cf52fb4f15e9c4cb73d12d7585513a7ea7e1ec1473b316f17f4`.

```powershell
$e0 = 'C:/Users/lenovo/AppData/Local/Temp/oxicloud-go-run_0a299e3b35ac/E0'
$historical = 'C:/Users/lenovo/AppData/Local/Temp/oxitrans-hobw745'
node "$e0/verify-history.cjs" $historical
$env:E0_REA = $rea
$env:E0_PLAYWRIGHT = 'C:/Users/lenovo/AppData/Local/npm-cache/_npx/a1722018f28f9df2/node_modules/playwright-core'
$env:E0_CHROME = "$env:LOCALAPPDATA/Google/Chrome/Application/chrome.exe"
$replay = Join-Path $e0 ("replay-" + [guid]::NewGuid())
New-Item -ItemType Directory -Path $replay | Out-Null
Copy-Item -LiteralPath "$e0/capture-transfer.cjs","$e0/synthetic-loopback.cjs" -Destination $replay
node "$replay/synthetic-loopback.cjs"
```

Playwright Core 1.58.2 supplied the browser driver on this machine. The first
synthetic transfer produced
`ev_fd6e6d31b0c860d6b3805c30b0a9ea79124c576389485a694116f4d7cb65b159`.
Its files are `synthetic-transfer.har`, `synthetic-transfer.evidence.json`, and
`synthetic-browser-assertions.json`. A replay uses a different port and
timestamps, so expect a different Evidence ID. E0 exercised a synthetic Node
fixture. V1 and V2 must run the procedure against their own identified Go
candidates and collect the remaining acceptance assertions.

The live command `node $rea capture-browser-scenario $scenarioPath --format json --full-output`
also worked on the fixture's public loopback `/ready`. The first attempt
hit E0's 20-second client deadline. The retry used a 45-second deadline and
returned `ev_64016c9d3fe38a2284af170111487fb6e24a45ac6b100efe85b1c3ad8ab5293f`.
The retained files are `live-retry/synthetic-rea-scenario.json` and
`live-retry/synthetic-rea-ready.evidence.json`. They show a request, a 200
response, request completion, and termination of the REA-owned browser.
The scenario observed readiness only. Playwright supplied the transfer capture
and the separate UI and content assertions.
