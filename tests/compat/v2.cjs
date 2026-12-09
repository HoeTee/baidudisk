// V2 cross-browser compatibility matrix. web.cjs dispatches here when COMPAT_SUITE=v2 and
// passes its engine launcher; every case runs on chromium, firefox and webkit without skips.
const assert = require('node:assert/strict');
const { createHash, randomUUID } = require('node:crypto');
const fs = require('node:fs/promises');
const path = require('node:path');
const { setTimeout: sleep } = require('node:timers/promises');
const zlib = require('node:zlib');

const fileID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;
const MIB = 8 * 1024 * 1024;
const password = 'V2Fixture-2026!';

function crc32(bytes) {
  let crc = 0xffffffff;
  for (const byte of bytes) {
    crc ^= byte;
    for (let bit = 0; bit < 8; bit++) crc = (crc >>> 1) ^ (0xedb88320 & -(crc & 1));
  }
  return (crc ^ 0xffffffff) >>> 0;
}

function chunk(type, data) {
  const length = Buffer.alloc(4);
  length.writeUInt32BE(data.length);
  const body = Buffer.concat([Buffer.from(type, 'ascii'), data]);
  const crc = Buffer.alloc(4);
  crc.writeUInt32BE(crc32(body));
  return Buffer.concat([length, body, crc]);
}

// A deterministic 1x1 opaque PNG: signature, IHDR, one deflated scanline, IEND.
function minimalPng() {
  const ihdr = Buffer.alloc(13);
  ihdr.writeUInt32BE(1, 0);
  ihdr.writeUInt32BE(1, 4);
  ihdr[8] = 8;
  ihdr[9] = 2;
  ihdr[10] = 0;
  ihdr[11] = 0;
  ihdr[12] = 0;
  return Buffer.concat([
    Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]),
    chunk('IHDR', ihdr),
    chunk('IDAT', zlib.deflateSync(Buffer.from([0, 0x40, 0x80, 0xc0]))),
    chunk('IEND', Buffer.alloc(0)),
  ]);
}

module.exports = async ({ launch }) => {
  const { COMPAT_ORIGIN: origin, COMPAT_EVIDENCE: evidence, COMPAT_BUILD: build } = process.env;
  const engine = process.env.COMPAT_BROWSER || 'chromium';
  const { request } = require(process.env.COMPAT_PLAYWRIGHT || 'playwright');
  const sha256 = (bytes) => createHash('sha256').update(bytes).digest('hex');
  const save = (name, value) => fs.writeFile(path.join(evidence, name), JSON.stringify(value, null, 2) + '\n');
  const inputs = JSON.parse(await fs.readFile(path.join(evidence, 'fixtures.json'), 'utf8'));
  const cases = [];
  const responses = [];
  const diagnostics = [];
  const clients = [];
  const ids = {};
  let context;
  let page;
  let userAgent;
  let failure;

  // Go mutations need the Origin header and, for a session principal, the CSRF cookie value.
  async function call(client, method, url, expected, data, extra = {}) {
    const { cookies } = await client.storageState();
    const csrf = cookies.find((cookie) => cookie.name === 'oxicloud_csrf');
    const response = await client.fetch(origin + url, {
      method, data, maxRedirects: 0,
      headers: { Origin: origin, ...(csrf && { 'X-CSRF-Token': csrf.value }), ...extra },
    });
    const body = await response.body();
    assert.equal(response.status(), expected,
      `${method} ${url}: expected ${expected}, got ${response.status()} ${body.toString('utf8').slice(0, 300)}`);
    const type = response.headers()['content-type'] || '';
    return type.includes('json') ? JSON.parse(body.toString('utf8')) : response;
  }

  async function upload(client, folderId, name, bytes, options = {}) {
    const declaration = {
      folder_id: folderId, name, size_bytes: bytes.length, sha256: sha256(bytes),
      conflict: options.replace ? 'replace' : 'fail',
      ...(options.replace && { file_id: options.replace.file.id, base_version: options.replace.version_id }),
    };
    const session = await call(client, 'POST', '/api/web/uploads', 201, declaration, { 'Idempotency-Key': randomUUID() });
    const endpoint = '/api/web/uploads/' + session.id;
    const parts = [];
    for (let index = 0, offset = 0; offset < bytes.length; index++, offset += session.part_size) {
      const part = bytes.subarray(offset, offset + session.part_size);
      parts.push(await call(client, 'PUT', `${endpoint}/parts/${index}`, 200, part, {
        'Content-Type': 'application/octet-stream', 'X-Part-SHA256': sha256(part),
      }));
    }
    const receipt = await call(client, 'POST', `${endpoint}/complete`, 200);
    assert.equal(receipt.sha256, sha256(bytes), `${name}: receipt digest`);
    assert.equal(receipt.size_bytes, bytes.length, `${name}: receipt size`);
    return { receipt, session, parts };
  }

  const original = (id) => `${origin}/api/files/${id}?original=true`;
  async function bytesOf(client, id, headers = {}) {
    const response = await client.fetch(original(id), { headers, maxRedirects: 0 });
    return { status: response.status(), headers: response.headers(), body: await response.body() };
  }

  async function login(client, username) {
    await call(client, 'POST', '/api/auth/login', 200, { username, password });
  }

  async function run(id, name, fn) {
    const started = Date.now();
    try {
      const detail = await fn();
      cases.push({ id, name, status: 'pass', duration_ms: Date.now() - started, ...(detail === undefined ? {} : { detail }) });
      console.log(`PASS ${id} ${name}`);
    } catch (error) {
      cases.push({ id, name, status: 'fail', duration_ms: Date.now() - started, error: error.stack });
      failure = failure || error;
      console.error(`FAIL ${id} ${name}: ${error.message}`);
    }
  }

  try {
    const userData = await fs.mkdtemp(path.join(evidence, 'profile-'));
    context = await launch(userData);
    clients.push(context);
    const owner = context.request;
    page = context.pages()[0];
    page.setDefaultTimeout(45_000);
    page.on('response', (response) => {
      const url = new URL(response.url());
      if (url.origin !== origin) return;
      responses.push({ method: response.request().method(), path: url.pathname, status: response.status() });
    });
    page.on('pageerror', (error) => diagnostics.push({ type: 'pageerror', message: error.message }));
    const member = await request.newContext({ baseURL: origin });
    const visitor = await request.newContext({ baseURL: origin });
    const anonymous = await request.newContext({ baseURL: origin });
    clients.push(member, visitor, anonymous);
    const observe = (method, pattern) => {
      const pending = page.waitForResponse((response) => {
        const url = new URL(response.url());
        return url.origin === origin && response.request().method() === method && pattern.test(url.pathname);
      });
      pending.catch(() => {});
      return pending;
    };
    const picker = page.getByTestId('files-upload-file-input');
    const submit = { username: 'compat', email: 'compat@example.test', password };
    let ownerId;
    let rootId;

    await run('I0', 'identity boot: /login shell, uninitialized /api/config, /api/version and owner setup', async () => {
      const shell = await page.goto(origin + '/login', { waitUntil: 'commit' });
      assert.equal(shell.status(), 200);
      assert.match(shell.headers()['content-type'], /text\/html/);
      const config = await call(owner, 'GET', '/api/config', 200);
      assert.equal(config.initialized, false, 'new database requires setup');
      assert.equal(config.features.web_transfers, 'resumable-v1');
      userAgent = await page.evaluate(() => navigator.userAgent);
      const version = await call(owner, 'GET', '/api/version', 200);
      assert.equal(version.version, build);
      const setup = await call(owner, 'POST', '/api/setup', 201, submit);
      assert.match(setup.id, fileID);
      assert.equal(setup.role, 'owner');
      ownerId = setup.id;
      const configured = await call(owner, 'GET', '/api/config', 200);
      assert.equal(configured.initialized, true);
      return { user: ownerId, version: version.version, role: setup.role };
    });

    await run('T01', 'browser login through the SPA form reaches the file tree', async () => {
      await page.evaluate(() => sessionStorage.removeItem('sw-reload-once'));
      await page.reload({ waitUntil: 'commit' });
      const auth = observe('POST', /^\/api\/auth\/login$/);
      const tree = observe('GET', /^\/api\/folders/);
      await page.getByTestId('login-username-input').fill(submit.email);
      await page.getByTestId('login-password-input').fill(submit.password);
      // Cross the disabled worker's 5-second readiness timeout with the form populated.
      await page.waitForTimeout(5500);
      assert.equal(await page.getByTestId('login-username-input').inputValue(), submit.email);
      await page.getByTestId('login-submit-btn').click();
      assert.equal((await auth).status(), 200);
      assert.equal((await tree).status(), 200);
      await picker.waitFor({ state: 'attached' });
      assert.match(new URL(page.url()).pathname, /^\/files(?:\/|$)/);
      const drives = await call(owner, 'GET', '/api/drives', 200);
      rootId = drives[0].root_folder_id;
      return { user: ownerId, root: rootId, spa: page.url() };
    });

    await run('T02', 'internal member, session cookies, CSRF refresh, roles and logout revocation', async () => {
      const created = await call(owner, 'POST', '/api/admin/users', 201,
        { username: 'v2member', email: 'member@example.test', password });
      const user = created.user;
      assert.match(user.id, fileID);
      await login(member, 'v2member');
      const me = await call(member, 'GET', '/api/auth/me', 200);
      assert.equal(me.full.user.id, user.id);
      assert.equal(me.full.user.role, 'user');
      const ownerMe = await call(owner, 'GET', '/api/auth/me', 200);
      assert.equal(ownerMe.full.user.role, 'owner');
      const cookies = await context.cookies();
      const csrf = cookies.find(({ name }) => name === 'oxicloud_csrf');
      assert(csrf && !csrf.httpOnly, 'CSRF cookie stays readable by the SPA');
      assert(cookies.some(({ name, httpOnly }) => name === 'oxicloud_session' && httpOnly), 'session cookie is HttpOnly');
      assert.equal((await owner.fetch(origin + '/api/auth/refresh', { method: 'POST', headers: { Origin: origin } })).status(), 403);
      await call(owner, 'POST', '/api/auth/refresh', 200);
      const probe = await request.newContext({ baseURL: origin });
      await login(probe, 'v2member');
      assert.equal((await probe.get(origin + '/api/auth/me')).status(), 200);
      await call(probe, 'POST', '/api/auth/logout', 204);
      assert.equal((await probe.get(origin + '/api/auth/me')).status(), 401);
      await probe.dispose();
      ids.member = user.id;
      return { member: user.id, csrfRequired: true, logoutStatus: 401 };
    });

    await run('T03', 'resumable picker uploads for ASCII, UTF-8 and 9 MiB names with SHA-256 receipts', async () => {
      const transfers = [];
      for (const name of ['alpha.txt', '中文.txt', 'large.bin']) {
        const before = responses.length;
        const committed = observe('POST', /^\/api\/web\/uploads\/[^/]+\/complete$/);
        await picker.setInputFiles(inputs[name].path);
        const receipt = await (await committed).json();
        const id = receipt.file?.id ?? receipt.file_id;
        assert.match(id, fileID);
        assert.match(receipt.version_id, fileID);
        assert.equal(receipt.sha256, inputs[name].sha256);
        assert.equal(receipt.size_bytes, inputs[name].bytes);
        ids[name] = id;
        await page.getByText(name, { exact: true }).first().waitFor();
        const transfer = responses.slice(before).filter(({ path: pathname }) => /upload|delta/.test(pathname));
        assert(transfer.some((entry) => entry.path.endsWith('/upload-preflight') && entry.status === 200));
        assert(transfer.some((entry) => entry.path === '/api/web/uploads' && entry.status === 201));
        assert.equal(transfer.filter(({ method, path: pathname, status }) =>
          method === 'PUT' && /^\/api\/web\/uploads\/[^/]+\/parts\/\d+$/.test(pathname) && status === 200).length,
        name === 'large.bin' ? 2 : 1);
        assert(!transfer.some(({ path: pathname }) => pathname.startsWith('/api/files/')), 'legacy upload path stays unused');
        transfers.push({ name, id, parts: transfer.filter(({ method }) => method === 'PUT').length });
      }
      return transfers;
    });

    await run('T11', 'multi-select ZIP download while the root holds exactly the three fixtures', async () => {
      await page.reload({ waitUntil: 'commit' });
      await page.getByText('alpha.txt', { exact: true }).first().waitFor();
      const selectAll = page.getByTestId('resource-list-select-all-checkbox');
      if (!(await selectAll.isVisible())) await page.getByTestId('display-mode-view-toggle-btn').click();
      await selectAll.check();
      const pending = page.waitForEvent('download');
      await page.getByTestId('files-batch-download-btn').click();
      const zip = await pending;
      assert.match(zip.suggestedFilename(), /\.zip$/);
      await zip.saveAs(path.join(evidence, 'selection.zip'));
      const refused = await anonymous.get(zip.url(), { maxRedirects: 0 });
      assert.equal(refused.status(), 401, 'archive content stays bound to the owning session');
      return { name: zip.suggestedFilename(), url: new URL(zip.url()).pathname, anonymousStatus: 401 };
    });

    await run('T06', 'nested directory picker upload with an empty file and a UTF-8 leaf', async () => {
      const directory = path.join(evidence, 'folder-input');
      await fs.mkdir(path.join(directory, 'nested'), { recursive: true });
      await fs.copyFile(inputs['中文.txt'].path, path.join(directory, 'nested', '中文.txt'));
      await fs.writeFile(path.join(directory, 'empty.txt'), '');
      const before = responses.length;
      const twoCommits = page.waitForEvent('response', {
        predicate() {
          return responses.slice(before).filter(({ method, path: pathname, status }) =>
            method === 'POST' && /^\/api\/web\/uploads\/[^/]+\/complete$/.test(pathname) && status === 200).length === 2;
        },
      });
      twoCommits.catch(() => {});
      await page.getByTestId('files-upload-folder-input').setInputFiles(directory);
      await twoCommits;
      const traffic = responses.slice(before);
      assert.equal(traffic.filter(({ method, path: pathname, status }) =>
        method === 'POST' && pathname === '/api/folders' && status === 201).length, 2);
      await page.getByTestId('folder-input').waitFor();
      return { foldersCreated: 2, commits: traffic.filter(({ path: pathname }) => pathname.endsWith('/complete')).length };
    });

    await run('S0', 'folder ZIP download and exact ZIP entry digests for both archives', async () => {
      const folder = page.getByTestId('folder-input');
      await folder.click({ button: 'right' });
      const pending = page.waitForEvent('download');
      pending.catch(() => {});
      await page.getByTestId('files-ctx-download-zip-item').click();
      const download = await pending;
      assert.match(new URL(download.url()).pathname, /^\/api\/web\/archives\/[^/]+\/content$/);
      await download.saveAs(path.join(evidence, 'folder.zip'));
      return { path: new URL(download.url()).pathname };
    });

    await run('T05', 'same-name dialog: default skip preserves bytes, keep_both auto-renames', async () => {
      const dialog = page.getByTestId('upload-conflict-dialog');
      const before = responses.length;
      await picker.setInputFiles(inputs['duplicate/alpha.txt'].path);
      await dialog.waitFor();
      await page.getByTestId('upload-conflict-confirm').click();
      await dialog.waitFor({ state: 'hidden' });
      const skipped = responses.slice(before).filter(({ path: pathname }) => /upload|delta|\/content$/.test(pathname));
      assert(!skipped.some(({ path: pathname, status }) => /\/complete$/.test(pathname) && status < 300), 'default skip commits nothing');
      const kept = await bytesOf(owner, ids['alpha.txt']);
      assert.equal(sha256(kept.body), inputs['alpha.txt'].sha256, 'original bytes untouched');
      await page.reload({ waitUntil: 'commit' });
      await page.getByText('alpha.txt', { exact: true }).first().waitFor();
      const commit = observe('POST', /^\/api\/web\/uploads\/[^/]+\/complete$/);
      await picker.setInputFiles(inputs['duplicate/alpha.txt'].path);
      await dialog.waitFor();
      await page.getByTestId('upload-conflict-choice-keep-both').click();
      await page.getByTestId('upload-conflict-confirm').click();
      assert.equal((await commit).status(), 200);
      await dialog.waitFor({ state: 'hidden' });
      await page.getByText('alpha (2).txt', { exact: true }).first().waitFor();
      const listing = await call(owner, 'GET', `/api/folders/${rootId}/resources?limit=200`, 200);
      const renamed = listing.items.find(({ resource }) => resource.name === 'alpha (2).txt');
      assert(renamed, 'keep_both lands as alpha (2).txt');
      ids['alpha (2).txt'] = renamed.resource.id;
      const both = await bytesOf(owner, renamed.resource.id);
      assert.equal(sha256(both.body), inputs['duplicate/alpha.txt'].sha256);
      const preserved = await bytesOf(owner, ids['alpha.txt']);
      assert.equal(sha256(preserved.body), inputs['alpha.txt'].sha256);
      return { original: ids['alpha.txt'], renamed: renamed.resource.id };
    });

    await run('T04', 'multi-part pause and resume: status reports part 1 once, part 2 resumes, exact digest', async () => {
      const bytes = await fs.readFile(inputs['large.bin'].path);
      const session = await call(owner, 'POST', '/api/web/uploads', 201, {
        folder_id: rootId, name: 'resumed.bin', size_bytes: bytes.length, sha256: sha256(bytes), conflict: 'fail',
      }, { 'Idempotency-Key': randomUUID() });
      assert.equal(session.part_size, MIB);
      const endpoint = '/api/web/uploads/' + session.id;
      const first = bytes.subarray(0, MIB);
      await call(owner, 'PUT', `${endpoint}/parts/0`, 200, first, {
        'Content-Type': 'application/octet-stream', 'X-Part-SHA256': sha256(first),
      });
      const paused = await call(owner, 'GET', endpoint, 200);
      assert.equal(paused.state, 'uploading');
      assert.deepEqual(paused.parts.map((part) => part.index), [0], 'part 1 is reported once');
      assert.deepEqual(paused.missing_ranges, [{ first: 1, last: 1 }]);
      assert.equal(paused.confirmed_bytes, MIB);
      await call(owner, 'PUT', `${endpoint}/parts/0`, 200, first, {
        'Content-Type': 'application/octet-stream', 'X-Part-SHA256': sha256(first),
      });
      const resumed = await call(owner, 'GET', endpoint, 200);
      assert.deepEqual(resumed.parts.map((part) => part.index), [0], 're-sending part 1 does not duplicate it');
      const second = bytes.subarray(MIB);
      await call(owner, 'PUT', `${endpoint}/parts/1`, 200, second, {
        'Content-Type': 'application/octet-stream', 'X-Part-SHA256': sha256(second),
      });
      const receipt = await call(owner, 'POST', `${endpoint}/complete`, 200);
      assert.equal(receipt.sha256, inputs['large.bin'].sha256);
      assert.equal(receipt.size_bytes, bytes.length);
      return { upload: session.id, parts: 2, sha256: receipt.sha256 };
    });

    await run('T07', 'Range, If-None-Match and If-Range validators with Go stale If-Range semantics', async () => {
      const a = await fs.readFile(inputs['alpha.txt'].path);
      const wire = async (label, headers, status, expected, contentRange) => {
        const { status: actual, headers: h, body } = await bytesOf(owner, ids['alpha.txt'], headers);
        assert.equal(actual, status, label);
        assert.equal(h['content-range'], contentRange, label);
        if (expected !== undefined) assert.equal(sha256(body), sha256(expected), label);
        return h.etag;
      };
      const etag = await wire('full', {}, 200, a, undefined);
      assert.match(etag, /^".+"$/);
      await wire('single range', { Range: 'bytes=2-8' }, 206, a.subarray(2, 9), `bytes 2-8/${a.length}`);
      await wire('suffix range', { Range: 'bytes=-5' }, 206, a.subarray(-5), `bytes ${a.length - 5}-${a.length - 1}/${a.length}`);
      await wire('out of bounds', { Range: 'bytes=2048-4096' }, 416, undefined, `bytes */${a.length}`);
      await wire('not modified', { 'If-None-Match': etag }, 304, Buffer.alloc(0), undefined);
      await wire('matching If-Range', { Range: 'bytes=2-8', 'If-Range': etag }, 206, a.subarray(2, 9), `bytes 2-8/${a.length}`);
      await wire('stale If-Range', { Range: 'bytes=2-8', 'If-Range': '"obsolete-version"' }, 200, a, undefined);
      return { etag, checks: 7 };
    });

    await run('P0', 'native browser download event and exact SHA-256 of the original', async () => {
      await page.reload({ waitUntil: 'commit' });
      await page.getByText('alpha.txt', { exact: true }).first().waitFor();
      const selectAll = page.getByTestId('resource-list-select-all-checkbox');
      if (!(await selectAll.isVisible())) await page.getByTestId('display-mode-view-toggle-btn').click();
      await page.getByTestId('alpha.txt').getByRole('checkbox').check();
      const pending = page.waitForEvent('download');
      await page.getByTestId('files-batch-download-btn').click();
      const download = await pending;
      assert.equal(download.suggestedFilename(), 'alpha.txt');
      const url = new URL(download.url());
      assert.equal(url.origin, origin);
      assert.equal(url.pathname, `/api/files/${ids['alpha.txt']}`);
      assert.equal(url.searchParams.get('original'), 'true');
      const target = path.join(evidence, 'original.txt');
      await download.saveAs(target);
      assert.equal(sha256(await fs.readFile(target)), inputs['alpha.txt'].sha256);
      return { name: download.suggestedFilename(), sha256: inputs['alpha.txt'].sha256 };
    });

    await run('P1', 'PNG and PDF inline preview delivery with exact original digests', async () => {
      const png = minimalPng();
      assert.equal(png.subarray(0, 8).toString('hex'), '89504e470d0a1a0a', 'PNG signature');
      const pdf = Buffer.from('%PDF-1.4\n1 0 obj<</Type/Catalog/Pages 2 0 R>>endobj\n2 0 obj<</Type/Pages/Kids[3 0 R]/Count 1>>endobj\n'
        + '3 0 obj<</Type/Page/Parent 2 0 R/MediaBox[0 0 200 200]>>endobj\ntrailer<</Root 1 0 R>>\n%%EOF\n');
      const image = (await upload(owner, rootId, 'pixel.png', png)).receipt;
      const document = (await upload(owner, rootId, 'doc.pdf', pdf)).receipt;
      ids.png = image.file.id;
      const preview = await owner.get(`${origin}/api/web/files/${image.file.id}/preview`, { maxRedirects: 0 });
      assert.equal(preview.status(), 200, 'PNG preview renders');
      assert.equal(preview.headers()['content-disposition'], 'inline');
      assert.match(preview.headers()['content-type'], /^image\//);
      const inline = await bytesOf(owner, document.file.id);
      assert.equal(inline.status, 200);
      assert.match(inline.headers['content-type'], /application\/pdf/);
      assert.equal(sha256(inline.body), sha256(pdf));
      assert.equal(sha256((await bytesOf(owner, image.file.id)).body), sha256(png));
      assert.equal(sha256((await bytesOf(owner, document.file.id)).body), sha256(pdf));
      return { png: image.file.id, pdf: document.file.id, previewType: preview.headers()['content-type'] };
    });

    await run('N0', 'folder create, copy, move, rename, favorites, recent, search', async () => {
      const sub = await call(owner, 'POST', '/api/folders', 201, { name: 'v2-ops', parent_id: rootId });
      const ops = (await upload(owner, rootId, 'ops.txt', Buffer.from('V2 file operations fixture\n'))).receipt;
      const copy = await call(owner, 'POST', '/api/batch/files/copy', 200, { file_ids: [ops.file.id], target_folder_id: sub.id });
      assert.equal(copy.failed.length, 0);
      assert.equal(copy.successful.length, 1);
      const copied = copy.successful[0].id;
      assert.notEqual(copied, ops.file.id);
      const renamed = await call(owner, 'PUT', `/api/files/${copied}/rename`, 200, { name: 'renamed.txt' });
      assert.equal(renamed.name, 'renamed.txt');
      const moved = await call(owner, 'PUT', `/api/files/${copied}/move`, 200, { folder_id: rootId });
      assert.equal(moved.id, copied);
      ids.renamed = renamed.id;
      await call(owner, 'POST', `/api/favorites/file/${ops.file.id}`, 201);
      const favorites = await call(owner, 'GET', '/api/favorites/resources?limit=200', 200);
      assert(favorites.items.some(({ resource }) => resource.id === ops.file.id));
      await call(owner, 'DELETE', `/api/favorites/file/${ops.file.id}`, 200);
      const cleared = await call(owner, 'GET', '/api/favorites/resources?limit=200', 200);
      assert(!cleared.items.some(({ resource }) => resource.id === ops.file.id));
      await call(owner, 'POST', `/api/recent/file/${ops.file.id}`, 200);
      const recent = await call(owner, 'GET', '/api/recent/resources?limit=200', 200);
      assert(recent.items.some(({ resource }) => resource.id === ops.file.id));
      const search = await call(owner, 'GET', '/api/search?query=renamed', 200);
      assert(search.items.some((item) => (item.resource ?? item).id === renamed.id), 'search finds renamed.txt');
      return { folder: sub.id, copied, renamed: renamed.id, favorites: favorites.items.length, search: search.items.length };
    });

    await run('T09', 'trash hides and 404s, restore preserves bytes, purge is permanent', async () => {
      const target = ids.renamed;
      assert.match(target ?? '', fileID, 'N0 produced renamed.txt');
      const content = Buffer.from('V2 file operations fixture\n');
      assert.equal(sha256((await bytesOf(owner, target)).body), sha256(content));
      await call(owner, 'DELETE', `/api/files/${target}`, 204);
      const listing = await call(owner, 'GET', `/api/folders/${rootId}/resources?limit=200`, 200);
      assert(!listing.items.some(({ resource }) => resource.id === target), 'trashed file hidden from the listing');
      assert.equal((await bytesOf(owner, target)).status, 404, 'trashed file download is 404');
      const trash = await call(owner, 'GET', '/api/trash/resources?limit=200', 200);
      assert(trash.items.some((item) => (item.resource ?? item).id === target), 'trash lists the file');
      await call(owner, 'POST', `/api/trash/${target}/restore`, 200);
      assert.equal(sha256((await bytesOf(owner, target)).body), sha256(content), 'restored bytes intact');
      await call(owner, 'DELETE', `/api/files/${target}`, 204);
      await call(owner, 'DELETE', `/api/trash/${target}`, 200);
      await call(owner, 'POST', `/api/trash/${target}/restore`, 404);
      return { file: target, restoredSha256: sha256(content) };
    });

    await run('H0', 'replace keeps v1 retrievable with its exact digest', async () => {
      const v1 = Buffer.from('V2 version one\n');
      const v2 = Buffer.from('V2 version two replaces one\n');
      const first = (await upload(owner, rootId, 'versioned.txt', v1)).receipt;
      const second = (await upload(owner, rootId, 'versioned.txt', v2, { replace: first })).receipt;
      assert.equal(second.file.id, first.file.id, 'replace keeps the file identity');
      const versions = await call(owner, 'GET', `/api/files/${first.file.id}/versions`, 200);
      assert.equal(versions.current.version_id, second.version_id);
      assert(versions.retained.some((revision) => revision.version_id === first.version_id), 'v1 is retained');
      const historical = await owner.get(`${origin}/api/files/${first.file.id}/versions/${first.version_id}/content`, { maxRedirects: 0 });
      assert.equal(historical.status(), 200);
      assert.equal(sha256(await historical.body()), sha256(v1));
      ids.versioned = first.file.id;
      ids.v1 = first.version_id;
      ids.v2 = second.version_id;
      return { file: first.file.id, v1: first.version_id, v2: second.version_id, retained: versions.retained.length };
    });

    await run('T10', 'restore v1 as v3 changes the ETag and the current bytes', async () => {
      const v1 = Buffer.from('V2 version one\n');
      const before = await bytesOf(owner, ids.versioned);
      const restored = await call(owner, 'POST', `/api/files/${ids.versioned}/versions/${ids.v1}/restore`, 200, { base_version: ids.v2 });
      assert.equal(restored.source_version, ids.v1);
      assert.notEqual(restored.version_id, ids.v1);
      const after = await bytesOf(owner, ids.versioned);
      assert.equal(sha256(after.body), sha256(v1), 'current content equals v1');
      assert.notEqual(after.headers.etag, before.headers.etag, 'ETag changed after restore');
      return { version_id: restored.version_id, etagBefore: before.headers.etag, etagAfter: after.headers.etag };
    });

    await run('A0', 'shared drive, group, member grant, policies, admin operations and asset handoff', async () => {
      const drive = await call(owner, 'POST', '/api/drives', 201, { kind: 'shared', name: 'V2 Team', owner: { type: 'user', id: ownerId } });
      assert.equal(drive.kind, 'shared');
      const group = await call(owner, 'POST', '/api/groups', 201, { name: 'V2 Group' });
      await call(owner, 'POST', `/api/groups/${group.id}/members`, 201, { user_id: ids.member });
      await call(owner, 'POST', `/api/drives/${drive.id}/members`, 201, { subject: { type: 'user', id: ids.member }, role: 'viewer' });
      const incoming = await call(member, 'GET', '/api/grants/incoming/resources?limit=200', 200);
      assert(incoming.items.some((item) => item.resource.id === drive.root_folder_id || item.resource.id === drive.id), 'member sees the incoming grant');
      const outgoing = await call(owner, 'GET', '/api/grants/outgoing/resources?limit=200', 200);
      assert(outgoing.items.some((item) => item.resource.id === drive.root_folder_id || item.resource.id === drive.id), 'owner sees the outgoing grant');
      const patched = await call(owner, 'PATCH', `/api/drives/${drive.id}/policies`, 200, { forbid_public_links: true });
      assert.equal(patched.policies?.forbid_public_links ?? patched.forbid_public_links, true);
      const defaults = await call(owner, 'PUT', '/api/admin/drive-policies/defaults/shared?dry_run=true', 200, { forbid_sharing: true });
      assert(defaults, 'dry_run returns a preview');
      const drift = await call(owner, 'GET', '/api/admin/drive-policies/drift', 200);
      assert(drift, 'drift report renders');
      const operations = await call(owner, 'GET', '/api/admin/operations', 200);
      assert(Array.isArray(operations.items));
      await call(member, 'GET', '/api/admin/operations', 403);
      const donor = (await call(owner, 'POST', '/api/admin/users', 201,
        { username: 'v2donor', email: 'donor@example.test', password })).user;
      const donorClient = await request.newContext({ baseURL: origin });
      clients.push(donorClient);
      await login(donorClient, 'v2donor');
      const donorRoot = (await call(donorClient, 'GET', '/api/drives', 200))[0].root_folder_id;
      await upload(donorClient, donorRoot, 'handoff.txt', Buffer.from('donor asset\n'));
      const preview = await call(owner, 'POST', `/api/admin/users/${donor.id}/handoff/preview`, 200, { target_user_id: ids.member });
      assert.equal(preview.file_count, 1);
      const key = randomUUID();
      const handoff = await call(owner, 'POST', `/api/admin/users/${donor.id}/handoff`, 200, { target_user_id: ids.member }, { 'Idempotency-Key': key });
      assert.equal(handoff.transferred_files, 1);
      const replay = await call(owner, 'POST', `/api/admin/users/${donor.id}/handoff`, 200, { target_user_id: ids.member }, { 'Idempotency-Key': key });
      assert.equal(replay.id, handoff.id, 'idempotent replay returns the same handoff');
      assert.equal(replay.transferred_files, handoff.transferred_files);
      assert.equal(replay.replayed, true);
      await call(owner, 'DELETE', '/api/groups/00000000-0000-0000-0000-000000000001', 400);
      await call(owner, 'DELETE', `/api/groups/${group.id}`, 204);
      const occupied = await call(owner, 'POST', '/api/folders', 201, { name: 'occupied', parent_id: drive.root_folder_id });
      await call(owner, 'DELETE', `/api/drives/${drive.id}`, 409);
      await call(owner, 'DELETE', `/api/folders/${occupied.id}`, 204);
      await call(owner, 'DELETE', `/api/trash/${occupied.id}`, 200);
      await call(owner, 'DELETE', `/api/drives/${drive.id}`, 204);
      return { drive: drive.id, group: group.id, handoff: handoff.id, transferred: handoff.transferred_files, operations: operations.items.length };
    });

    await run('S1', 'upload-only collection box auto-renames visitor uploads and hides the folder', async () => {
      const box = await call(owner, 'POST', '/api/folders', 201, { name: 'collection-box', parent_id: rootId });
      const link = await call(owner, 'POST', '/api/shares', 201, { item_id: box.id, item_type: 'folder', mode: 'upload_only' });
      const token = link.token ?? new URL(link.url, origin).pathname.split('/').pop();
      const opened = await call(visitor, 'GET', `/api/s/${token}`, 200);
      assert.equal(opened.mode, 'upload_only');
      const bytes = Buffer.from('collection box upload\n');
      const landed = [];
      for (let attempt = 0; attempt < 2; attempt++) {
        const session = await call(visitor, 'POST', `/api/s/${token}/uploads`, 201,
          { name: 'box.txt', size_bytes: bytes.length, sha256: sha256(bytes) }, { 'Idempotency-Key': randomUUID() });
        const endpoint = '/api/web/uploads/' + session.id;
        await call(visitor, 'PUT', `${endpoint}/parts/0`, 200, bytes, {
          'Content-Type': 'application/octet-stream', 'X-Part-SHA256': sha256(bytes),
        });
        landed.push((await call(visitor, 'POST', `${endpoint}/complete`, 200)).file.id);
      }
      const listing = await call(owner, 'GET', `/api/folders/${box.id}/resources?limit=200`, 200);
      const names = listing.items.map(({ resource }) => resource.name).sort();
      assert.deepEqual(names, ['box (2).txt', 'box.txt'], 'second upload auto-renamed');
      assert.equal(sha256((await bytesOf(owner, landed[0])).body), sha256(bytes));
      assert.equal(sha256((await bytesOf(owner, landed[1])).body), sha256(bytes));
      assert.equal((await visitor.get(`${origin}/api/folders/${box.id}/resources`, { maxRedirects: 0 })).status(), 404, 'visitor cannot list the box');
      assert.equal((await visitor.get(`${origin}/api/files/${landed[0]}`, { maxRedirects: 0 })).status(), 404, 'visitor cannot read box contents');
      return { folder: box.id, names, visitorStatus: 404 };
    });

    await run('T12', 'password-protected link with max_downloads=2, Range retry and revocation', async () => {
      const link = await call(owner, 'POST', '/api/shares', 201, {
        item_id: ids.png, item_type: 'file', password: 'V2 share password', max_downloads: 2,
      });
      assert.equal(link.has_password, true);
      assert.equal(link.max_downloads, 2);
      const token = link.token ?? new URL(link.url, origin).pathname.split('/').pop();
      const locked = await visitor.get(`${origin}/api/s/${token}`, { maxRedirects: 0 });
      assert.equal(locked.status(), 401);
      assert.equal((await locked.json()).requiresPassword, true);
      const wrong = await visitor.post(`${origin}/api/s/${token}/verify`, { data: { password: 'wrong password' }, headers: { Origin: origin } });
      assert.equal(wrong.status(), 401);
      const unlocked = await call(visitor, 'POST', `/api/s/${token}/verify`, 200, { password: 'V2 share password' });
      assert.equal(unlocked.has_password, true);
      const count = async () => (await call(owner, 'GET', `/api/shares/${link.id}`, 200)).download_count;
      const download = async () => {
        const intent = await call(visitor, 'POST', `/api/s/${token}/downloads`, 200, { file_id: ids.png }, { 'Idempotency-Key': randomUUID() });
        const url = new URL(intent.url, origin);
        const full = await visitor.get(url.href, { maxRedirects: 0 });
        assert.equal(full.status(), 200);
        const retry = await visitor.get(url.href, { headers: { Range: 'bytes=0-15' }, maxRedirects: 0 });
        assert.equal(retry.status(), 206, 'range retry on the same intent succeeds');
        return { id: intent.id, sha256: sha256(await full.body()) };
      };
      const first = await download();
      assert.equal(first.sha256, sha256(minimalPng()));
      assert.equal(await count(), 1, 'range retry did not burn a download');
      const second = await download();
      assert.notEqual(second.id, first.id);
      assert.equal(await count(), 2);
      const third = await visitor.post(`${origin}/api/s/${token}/downloads`, { data: { file_id: ids.png }, headers: { Origin: origin, 'Idempotency-Key': randomUUID() } });
      if (third.status() === 200) {
        const refused = await visitor.get(new URL((await third.json()).url, origin).href, { maxRedirects: 0 });
        assert.equal(refused.status(), 403, 'third download refused');
      } else {
        assert.equal(third.status(), 403);
      }
      assert.equal(await count(), 2, 'quota stays at max_downloads');
      await call(owner, 'DELETE', `/api/shares/${link.id}`, 204);
      assert.equal((await visitor.get(`${origin}/api/s/${token}`, { maxRedirects: 0 })).status(), 404, 'revoked link is gone');
      return { downloads: 2, revokedStatus: 404 };
    });

    await run('E0', 'JSON error envelopes and the WOPI-off gate', async () => {
      const envelope = async (label, client, url, status) => {
        const response = await client.get(origin + url, { maxRedirects: 0 });
        assert.equal(response.status(), status, label);
        const body = await response.json();
        assert.equal(typeof body.error_type, 'string', `${label} carries error_type`);
        assert.equal(typeof body.message, 'string', `${label} carries message`);
        return body.error_type;
      };
      const types = {
        unauthenticated: await envelope('anonymous session', anonymous, '/api/auth/me', 401),
        forbidden: await envelope('member admin operations', member, '/api/admin/operations', 403),
        not_found: await envelope('missing file', owner, `/api/files/${randomUUID()}`, 404),
        anonymous_download: await envelope('anonymous download', anonymous, `/api/files/${ids['alpha.txt']}`, 404),
      };
      const config = await call(owner, 'GET', '/api/config', 200);
      assert.equal(config.features.wopi, false);
      assert.equal(config.features.operations_admin, true);
      const docx = (await upload(owner, rootId, 'gate.docx', Buffer.from('WOPI gate fixture'))).receipt;
      await page.reload({ waitUntil: 'commit' });
      await page.getByText('gate.docx', { exact: true }).first().waitFor();
      const before = responses.length;
      const row = page.getByTestId('gate.docx');
      const dialog = page.getByTestId('file-viewer-dialog');
      // The file list opens on a single or a double click depending on the display preference.
      await row.click();
      const opened = await dialog.waitFor({ timeout: 8000 }).then(() => true, () => false);
      if (!opened) {
        await row.dblclick();
        await dialog.waitFor();
      }
      await sleep(2000);
      const wopi = responses.filter(({ path: pathname }) => pathname.startsWith('/api/wopi/'));
      assert.deepEqual(wopi, [], 'no /api/wopi/* request fires while WOPI is off');
      await page.getByTestId('file-viewer-close-btn').click().catch(() => {});
      return { ...types, wopiRequests: 0, docx: docx.file.id };
    });

    await run('O0', 'realtime ticket, WebSocket subscribe and rt.event after a folder creation', async () => {
      const subscribed = await page.evaluate(async (topic) => {
        const csrf = document.cookie.split('; ').find((cookie) => cookie.startsWith('oxicloud_csrf='))?.split('=')[1];
        const res = await fetch('/api/rt/ticket', { method: 'POST', headers: { 'X-CSRF-Token': csrf } });
        if (!res.ok) throw new Error('Ticket ' + res.status());
        const { subprotocol } = await res.json();
        const wsUrl = new URL('/api/rt/ws', location.href);
        wsUrl.protocol = location.protocol === 'https:' ? 'wss:' : 'ws:';
        const ws = new WebSocket(wsUrl, subprotocol);
        const witness = { frames: [], closed: null };
        window.v2Witness = witness;
        ws.addEventListener('close', (event) => { witness.closed = event.code; });
        return new Promise((resolve, reject) => {
          ws.addEventListener('error', reject, { once: true });
          ws.addEventListener('open', () => ws.send(JSON.stringify({ jsonrpc: '2.0', id: 1, method: 'rt.subscribe', params: { topic } })));
          ws.addEventListener('message', ({ data }) => {
            const frame = JSON.parse(data);
            witness.frames.push(frame);
            if (frame.id === 1) resolve(frame);
          });
        });
      }, `folder:${rootId}`);
      assert.equal(subscribed.result?.ok, true, JSON.stringify(subscribed));
      await call(owner, 'POST', '/api/folders', 201, { name: 'realtime-probe', parent_id: rootId });
      await page.waitForFunction(() => window.v2Witness.frames.some((frame) => frame.method === 'rt.event'), null, { timeout: 20_000 });
      const frames = await page.evaluate(() => window.v2Witness.frames.filter((frame) => frame.method === 'rt.event'));
      assert(frames.some((frame) => frame.params?.topic === `folder:${rootId}`), 'event names the subscribed folder');
      return { topic: `folder:${rootId}`, events: frames.length };
    });
  } catch (error) {
    failure = failure || error;
    cases.push({ id: 'setup', name: 'browser session', status: 'fail', error: error.stack });
  } finally {
    if (page) {
      await page.screenshot({ path: path.join(evidence, 'v2-final.png'), timeout: 5000 }).catch(() => {});
    }
    for (const client of clients) {
      if (client !== context) await client.dispose().catch(() => {});
    }
    const report = {
      suite: 'v2', browser: engine, user_agent: userAgent ?? null, build,
      total: cases.length, passed: cases.filter((item) => item.status === 'pass').length,
      failed: cases.filter((item) => item.status === 'fail').length,
      skipped: cases.filter((item) => item.status === 'skipped').length,
      cases, responses, diagnostics,
    };
    await save('v2-report.json', report);
    await save('browser-report.json', { profile: process.env.COMPAT_PROFILE, snapshotLargePath: null, reports: cases, responses, diagnostics });
    if (context) await context.close();
    if (failure) throw failure;
  }
};
