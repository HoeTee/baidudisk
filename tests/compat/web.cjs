const assert = require('node:assert/strict');
const { createHash } = require('node:crypto');
const fs = require('node:fs/promises');
const os = require('node:os');
const path = require('node:path');
const { chromium, firefox, webkit } = require(process.env.COMPAT_PLAYWRIGHT || 'playwright');

const { COMPAT_ORIGIN: origin, COMPAT_EVIDENCE: evidence, COMPAT_PROFILE: profile } = process.env;
const release = profile === 'release-0.10.1';
const go = profile === 'go';
const snapshotLargePath = process.env.COMPAT_SNAPSHOT_LARGE_PATH;
const sha256 = (bytes) => createHash('sha256').update(bytes).digest('hex');
const save = (name, value) => fs.writeFile(path.join(evidence, name), JSON.stringify(value, null, 2) + '\n');
const fileID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;
const names = ['alpha.txt', '中文.txt', 'large.bin'];

// Chromium alone understands --no-proxy-server, --host-resolver-rules and channel;
// Firefox and WebKit refuse unknown flags, so each engine gets only its own options.
async function launch(userData) {
  const engine = process.env.COMPAT_BROWSER || 'chromium';
  const shared = { headless: true, acceptDownloads: true, locale: 'en-US' };
  if (engine === 'chromium') {
    return chromium.launchPersistentContext(userData, {
      executablePath: process.env.COMPAT_CHROMIUM || undefined,
      ...(process.env.COMPAT_BROWSER_CHANNEL ? { channel: process.env.COMPAT_BROWSER_CHANNEL } : {}),
      serviceWorkers: go ? 'block' : 'allow', ...shared,
      args: ['--no-proxy-server', '--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1'],
    });
  }
  if (engine === 'firefox') {
    return firefox.launchPersistentContext(userData, { executablePath: process.env.COMPAT_FIREFOX || undefined, serviceWorkers: 'block', ...shared });
  }
  assert.equal(engine, 'webkit', `unsupported COMPAT_BROWSER: ${engine}`);
  return webkit.launchPersistentContext(userData, { executablePath: process.env.COMPAT_WEBKIT || undefined, serviceWorkers: 'block', ...shared });
}

async function run() {
  const inputs = JSON.parse(await fs.readFile(path.join(evidence, 'fixtures.json'), 'utf8'));
  const userData = await fs.mkdtemp(path.join(os.tmpdir(), 'browser-'));
  const context = await launch(userData);
  const page = context.pages()[0];
  page.setDefaultTimeout(75_000);
  const responses = [];
  const reports = [];
  const diagnostics = [];
  page.on('response', (response) => {
    const url = new URL(response.url());
    if (url.origin !== origin) return;
    responses.push({ method: response.request().method(), path: url.pathname, status: response.status() });
  });
  page.on('pageerror', (error) => reports.push({ case: 'pageerror', message: error.stack }));
  page.on('console', (message) => {
    if (/delta|worker/i.test(message.text()) && ['warning', 'error'].includes(message.type())) {
      diagnostics.push({ type: message.type(), message: message.text() });
    }
  });

  const json = async (response, expected) => {
    assert.equal(response.status(), expected, `${response.url()}: ${await response.text()}`);
    return response.json();
  };
  const observe = (method, pattern) => {
    const pending = page.waitForResponse((response) => {
      const url = new URL(response.url());
      return url.origin === origin && response.request().method() === method && pattern.test(url.pathname);
    });
    pending.catch(() => {});
    return pending;
  };
  const loginUser = release ? page.locator('#login-username') : page.getByTestId('login-username-input');
  const loginPassword = release ? page.locator('#login-password') : page.getByTestId('login-password-input');
  const loginSubmit = release ? page.locator('form button[type=submit]').first() : page.getByTestId('login-submit-btn');
  const picker = release ? page.locator('input[type=file][multiple]:not([webkitdirectory])').first()
    : page.getByTestId('files-upload-file-input');
  const submit = { username: 'compat', email: 'compat@example.test', password: 'CompatFixture-2026!' };

  try {
    const shell = await page.goto(origin + '/login', { waitUntil: 'commit' });
    assert.equal(shell.status(), 200);
    assert.match(shell.headers()['content-type'], /text\/html/);
    const initial = await json(await context.request.get(origin + '/api/config'), 200);
    assert.equal(initial.initialized, false, 'new database requires setup');
    if (go) assert.equal(initial.features.web_transfers, 'resumable-v1');
    const version = await json(await context.request.get(origin + '/api/version'), 200);
    assert.equal(version.version, process.env.COMPAT_BUILD);
    reports.push({ case: 'initial config and identity', initial, version, browser: await page.evaluate(() => navigator.userAgent), userData });
    const setup = await json(await context.request.post(origin + '/api/setup', {
      data: submit, headers: go ? { Origin: origin } : undefined,
    }), 201);
    assert.match(setup.id, fileID);
    const configured = await json(await context.request.get(origin + '/api/config'), 200);
    assert.equal(configured.initialized, true);
    reports.push({ case: 'setup', status: 201, user: setup.id, role: setup.role, initialized: configured.initialized });
    if (go) await page.evaluate(() => sessionStorage.removeItem('sw-reload-once'));
    await page.reload({ waitUntil: 'commit' });

    const auth = observe('POST', /^\/api\/auth\/login$/);
    const tree = observe('GET', /^\/api\/folders(?:\/[^/]+\/resources)?$/);
    await loginUser.fill(release ? submit.username : submit.email);
    await loginPassword.fill(submit.password);
    if (go) {
      // Cross the disabled worker's 5-second readiness timeout with the form populated.
      await page.waitForTimeout(5500);
      assert.equal(await loginUser.inputValue(), submit.email);
      assert.equal(await loginPassword.inputValue(), submit.password);
    }
    await loginSubmit.click();
    assert.equal((await auth).status(), 200);
    const listing = await tree;
    assert.equal(listing.status(), 200);
    assert.match(listing.headers()['content-type'], /json/);
    await picker.waitFor({ state: 'attached' });
    assert.match(new URL(page.url()).pathname, /^\/files(?:\/|$)/);
    reports.push({ case: 'login and file tree', loginStatus: 200, treeStatus: 200, tree: new URL(listing.url()).pathname, spa: page.url() });
    if (go) {
      const me = await json(await context.request.get(origin + '/api/auth/me'), 200);
      assert.equal(me.full.user.id, setup.id);
      const cookies = await context.cookies();
      const csrf = cookies.find(({ name }) => name === 'oxicloud_csrf');
      assert(csrf && !csrf.httpOnly);
      assert(cookies.some(({ name, httpOnly }) => name === 'oxicloud_session' && httpOnly));
      const refresh = (headers) => context.request.post(origin + '/api/auth/refresh', { headers });
      assert.equal((await refresh({ Origin: origin })).status(), 403);
      await json(await refresh({ Origin: origin, 'X-CSRF-Token': csrf.value }), 200);
      reports.push({ case: 'session binding', user: me.full.user.id, csrfRequired: true, refreshStatus: 200 });
    }

    const ids = {};
    for (const name of names) {
      const before = responses.length;
      const large = name === 'large.bin';
      const snapshotDelta = large && profile === 'snapshot' && snapshotLargePath === 'delta';
      const commitPattern = go ? /^\/api\/web\/uploads\/[^/]+\/complete$/ : snapshotDelta
        ? /^\/api\/files\/delta\/commit$/ : /^\/api\/files\/upload$/;
      const committed = observe('POST', commitPattern);
      await picker.setInputFiles(inputs[name].path);
      const response = await committed;
      const receipt = await json(response, go ? 200 : 201);
      const id = receipt.file_id ?? receipt.file?.id ?? receipt.id;
      assert.match(id, fileID);
      ids[name] = id;
      await page.getByText(name, { exact: true }).first().waitFor();
      const transfer = responses.slice(before).filter(({ path }) => /upload|delta/.test(path));
      if (go) {
        assert.match(receipt.version_id, fileID);
        assert.equal(receipt.sha256, inputs[name].sha256);
        assert.equal(receipt.size_bytes, inputs[name].bytes);
        assert(transfer.some((entry) => entry.path.endsWith('/upload-preflight') && entry.status === 200));
        assert(transfer.some((entry) => entry.path === '/api/web/uploads' && entry.status === 201));
        assert.equal(transfer.filter(({ method, path, status }) =>
          method === 'PUT' && /^\/api\/web\/uploads\/[^/]+\/parts\/\d+$/.test(path) && status === 200).length,
        large ? 2 : 1);
        assert(!transfer.some(({ path }) => path.startsWith('/api/files/')));
      }
      if (profile === 'snapshot') {
        assert(transfer.some((entry) => entry.path.endsWith('/upload-preflight') && entry.status === 200),
          'snapshot upload must run folder preflight');
      }
      if (snapshotDelta) {
        assert(transfer.some((entry) => entry.path === '/api/files/delta/negotiate' && entry.status === 200),
          'large snapshot upload must negotiate Delta');
        assert(transfer.some((entry) => entry.path === '/api/files/delta/chunks' && entry.status === 200),
          'large snapshot upload must send Delta chunks');
      }
      if (large && profile === 'snapshot' && snapshotLargePath === 'multipart-fallback') {
        assert(transfer.some((entry) => entry.path === '/workers/deltaWorker.js' && entry.status === 200),
          'snapshot fallback must follow a Delta worker request');
        assert(!transfer.some((entry) => entry.path === '/api/files/delta/commit' && entry.status < 300),
          'snapshot fallback must commit through multipart');
      }
      reports.push({ case: 'picker upload', name, id, transfer });
    }

    const original = (name) => origin + '/api/files/' + ids[name] + '?original=true';
    const a = await fs.readFile(inputs['alpha.txt'].path);
    const wire = async (label, headers, status, expected, contentRange = undefined) => {
      const response = await context.request.get(original('alpha.txt'), { headers, maxRedirects: 0 });
      const body = await response.body();
      const h = response.headers();
      reports.push({ case: label, status: response.status(), bytes: body.length, sha256: sha256(body),
        etag: h.etag, contentRange: h['content-range'], acceptRanges: h['accept-ranges'] });
      assert.equal(response.status(), status, label);
      assert.equal(h['content-range'], contentRange, label);
      if (expected !== undefined) assert.equal(sha256(body), sha256(expected), label);
      return h.etag;
    };
    const etag = await wire('full', {}, 200, a);
    assert.match(etag, /^".+"$/);
    await wire('single range', { Range: 'bytes=2-8' }, 206, a.subarray(2, 9), `bytes 2-8/${a.length}`);
    await wire('suffix range', { Range: 'bytes=-5' }, 206, a.subarray(-5), `bytes ${a.length - 5}-${a.length - 1}/${a.length}`);
    await wire('out of bounds', { Range: 'bytes=2048-4096' }, 416, undefined, `bytes */${a.length}`);
    await wire('not modified', { 'If-None-Match': etag }, 304, Buffer.alloc(0));
    await wire('matching If-Range', { Range: 'bytes=2-8', 'If-Range': etag }, 206, a.subarray(2, 9), `bytes 2-8/${a.length}`);
    await wire('stale If-Range', { Range: 'bytes=2-8', 'If-Range': '"obsolete-version"' },
      go ? 200 : 206, go ? a : a.subarray(2, 9), go ? undefined : `bytes 2-8/${a.length}`);

    // Upload completion opens the notification panel over the toolbar.
    await page.reload({ waitUntil: 'commit' });
    await page.getByText('alpha.txt', { exact: true }).first().waitFor();
    const selectAll = release ? page.getByRole('checkbox', { name: 'Select all' })
      : page.getByTestId('resource-list-select-all-checkbox');
    if (!(await selectAll.isVisible())) {
      const toggle = release ? page.getByRole('button', { name: /list view/i }) : page.getByTestId('display-mode-view-toggle-btn');
      await toggle.click();
    }
    const download = release ? page.getByRole('button', { name: 'Download', exact: true })
      : page.getByTestId('files-batch-download-btn');
    const firstRow = release ? page.getByText('alpha.txt', { exact: true }).locator('xpath=ancestor::*[.//input[@type="checkbox"]][1]')
      : page.getByTestId('alpha.txt');
    await firstRow.getByRole('checkbox').check();
    const single = page.waitForEvent('download');
    await download.click();
    const originalFile = await single;
    assert.equal(originalFile.suggestedFilename(), 'alpha.txt');
    const downloadUrl = new URL(originalFile.url());
    assert.equal(downloadUrl.origin, origin);
    assert.equal(downloadUrl.pathname, `/api/files/${ids['alpha.txt']}`);
    if (go) assert.equal(downloadUrl.searchParams.get('original'), 'true');
    const originalPath = path.join(evidence, 'original.txt');
    await originalFile.saveAs(originalPath);
    assert.equal(sha256(await fs.readFile(originalPath)), inputs['alpha.txt'].sha256);
    // Chromium's native download is not a Playwright page response.
    const sameUrl = await context.request.get(downloadUrl.href, { maxRedirects: 0 });
    assert.equal(sameUrl.status(), 200);
    assert.equal(sha256(await sameUrl.body()), inputs['alpha.txt'].sha256);
    reports.push({ case: 'native original download', name: originalFile.suggestedFilename(),
      url: downloadUrl.pathname + downloadUrl.search, httpProbeStatus: sameUrl.status(), sha256: inputs['alpha.txt'].sha256 });

    await selectAll.check();
    const archiveResponse = go ? null : observe('POST', /^\/api\/batch\/download$/);
    const archive = page.waitForEvent('download');
    await download.click();
    const zip = await archive;
    assert.match(zip.suggestedFilename(), /\.zip$/);
    await zip.saveAs(path.join(evidence, 'selection.zip'));
    const zipUrl = new URL(zip.url());
    if (go) {
      assert.equal(zipUrl.origin, origin);
      assert.match(zipUrl.pathname, /^\/api\/web\/archives\/[^/]+\/content$/);
    }
    const archiveResult = go ? await context.request.get(zipUrl.href, { maxRedirects: 0 }) : await archiveResponse;
    assert.equal(archiveResult.status(), 200);
    assert.match(archiveResult.headers()['content-type'], /application\/(?:zip|octet-stream)/);
    reports.push({ case: 'multi-select ZIP', status: 200, name: zip.suggestedFilename(), path: new URL(archiveResult.url()).pathname });

    const duplicateStart = responses.length;
    const conflictResponse = release ? observe('POST', /^\/api\/files\/upload$/) : null;
    await picker.setInputFiles(inputs['duplicate/alpha.txt'].path);
    if (release) {
      assert.equal((await conflictResponse).status(), 409);
      await page.getByText('An item with that name is already there.', { exact: true }).first().waitFor();
    } else {
      const dialog = page.getByTestId('upload-conflict-dialog');
      await dialog.waitFor();
      await page.getByTestId('upload-conflict-confirm').click();
      await dialog.waitFor({ state: 'hidden' });
    }
    await page.reload({ waitUntil: 'commit' });
    await page.getByText('alpha.txt', { exact: true }).waitFor();
    const same = await context.request.get(original('alpha.txt'), { maxRedirects: 0 });
    assert.equal(same.status(), 200);
    assert.equal(sha256(await same.body()), inputs['alpha.txt'].sha256);
    const duplicateTraffic = responses.slice(duplicateStart).filter(({ path }) => /upload|delta|\/content$/.test(path));
    assert(!duplicateTraffic.some(({ path, status }) =>
      /\/upload$|\/commit$|\/complete$|\/content$/.test(path) && status < 300),
      'default skip must leave the original in place without committing another file');
    reports.push({ case: release ? 'same-name HTTP conflict' : 'same-name default skip', originalStillMatches: true,
      id: ids['alpha.txt'], responses: duplicateTraffic });
    if (go) {
      const directory = path.join(evidence, 'folder-input');
      await fs.mkdir(path.join(directory, 'nested'), { recursive: true });
      await fs.copyFile(inputs[names[1]].path, path.join(directory, 'nested', names[1]));
      await fs.writeFile(path.join(directory, 'empty.txt'), '');
      const directoryStart = responses.length;
      const twoCommits = page.waitForEvent('response', {
        predicate(response) {
          const commits = responses.slice(directoryStart).filter(({ method, path, status }) =>
            method === 'POST' && /^\/api\/web\/uploads\/[^/]+\/complete$/.test(path) && status === 200);
          return commits.length === 2;
        },
      });
      twoCommits.catch(() => {});
      await page.getByTestId('files-upload-folder-input').setInputFiles(directory);
      await twoCommits;
      const directoryTraffic = responses.slice(directoryStart);
      assert.equal(directoryTraffic.filter(({ method, path, status }) =>
        method === 'POST' && path === '/api/folders' && status === 201).length, 2);
      const folder = page.getByTestId('folder-input');
      await folder.click({ button: 'right' });
      const folderZip = page.waitForEvent('download');
      folderZip.catch(() => {});
      await page.getByTestId('files-ctx-download-zip-item').click();
      const folderDownload = await folderZip;
      assert.match(new URL(folderDownload.url()).pathname, /^\/api\/web\/archives\/[^/]+\/content$/);
      await folderDownload.saveAs(path.join(evidence, 'folder.zip'));
      reports.push({ case: 'directory picker and native folder ZIP', transfer: directoryTraffic });
      const csrf = (await context.cookies()).find(({ name }) => name === 'oxicloud_csrf');
      const csrfHeaders = { Origin: origin, 'X-CSRF-Token': csrf.value };
      const logout = await context.request.post(origin + '/api/auth/logout', { headers: csrfHeaders });
      assert.equal(logout.status(), 204);
      assert.equal((await context.request.get(original('alpha.txt'))).status(), 401);
      reports.push({ case: 'logout revokes original access', status: 401 });
    }
  } catch (error) {
    reports.push({ case: 'failure', message: error.stack, url: page.url(),
      page: await page.locator('body').innerText({ timeout: 3000 }).catch(() => '') });
    await page.screenshot({ path: path.join(evidence, 'failure.png'), timeout: 3000 }).catch(() => {});
    throw error;
  } finally {
    await save('browser-report.json', { profile, snapshotLargePath: profile === 'snapshot' ? snapshotLargePath : null,
      reports, responses, diagnostics });
    await context.close();
  }
}

const suite = process.env.COMPAT_SUITE === 'v2' ? require('./v2.cjs')({ launch }) : run();
suite.catch((error) => {
  console.error(error);
  process.exitCode = 1;
});
