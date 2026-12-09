// Exercise the packaged Go server and stock SPA on a disposable loopback catalog.
// Required environment: OXI_OPS_BINARY, OXI_OPS_SPA, OXI_OPS_SHA,
// OXI_OPS_PG_PORT, OXI_OPS_PG_CONTAINER, OXI_OPS_PG_PASSWORD,
// OXI_OPS_EVIDENCE and OXI_OPS_PLAYWRIGHT (the installed playwright-core path).
const assert = require('node:assert/strict');
const { execFileSync, spawn } = require('node:child_process');
const { createHash, randomUUID } = require('node:crypto');
const { once } = require('node:events');
const fs = require('node:fs');
const http = require('node:http');
const net = require('node:net');
const path = require('node:path');
const { setTimeout: sleep } = require('node:timers/promises');
const { chromium } = require(process.env.OXI_OPS_PLAYWRIGHT);

const cfg = process.env;
const root = fs.mkdtempSync(path.join(cfg.OXI_OPS_EVIDENCE, 'product-'));
const database = 'r3i6_ops_' + randomUUID().replaceAll('-', '');
const password = 'isolated browser account password';
const disabled = process.argv.includes('--disabled');
const digest = (bytes) => createHash('sha256').update(bytes).digest('hex');
const docker = (...args) => execFileSync('docker', ['exec', cfg.OXI_OPS_PG_CONTAINER, ...args], { encoding: 'utf8' }).trim();
const sql = (query) => docker('psql', '-XAt', '-v', 'ON_ERROR_STOP=1', '-U', 'postgres', '-d', database, '-c', query);
const listen = async (server) => {
	server.listen(0, '127.0.0.1');
	await once(server, 'listening');
	return server.address().port;
};
const until = async (check, what) => {
	for (let i = 0; i < 180; i++) {
		const result = await check();
		if (result) return result;
		await sleep(100);
	}
	throw new Error('Timed out waiting for ' + what);
};

let app, proxy, origin, appPort;
const browsers = [];
const connections = new Set();
const errors = [];
function start(label, extra = {}) {
	const log = fs.openSync(path.join(root, label + '.log'), 'w');
	app = spawn(cfg.OXI_OPS_BINARY, [], {
		windowsHide: true, stdio: ['ignore', log, log],
		env: {
			...cfg,
			DATABASE_URL: `postgresql://postgres:${encodeURIComponent(cfg.OXI_OPS_PG_PASSWORD)}@127.0.0.1:${cfg.OXI_OPS_PG_PORT}/${database}?sslmode=disable`,
			OXICLOUD_JWT_SECRET: cfg.OXI_OPS_TEST_SECRET ??= randomUUID() + randomUUID(),
			OXICLOUD_PUBLIC_ORIGIN: '',
			OXICLOUD_SERVER_HOST: '127.0.0.1', OXICLOUD_SERVER_PORT: String(appPort),
			OXICLOUD_STORAGE_PATH: path.join(root, 'objects'),
			OXICLOUD_STAGING_PATH: path.join(root, 'staging'),
			OXICLOUD_ARCHIVE_PATH: path.join(root, 'archives'),
			OXICLOUD_STATIC_PATH: cfg.OXI_OPS_SPA, OXICLOUD_THEMES_DIR: path.join(root, 'themes'),
			OXICLOUD_ENABLE_OPERATIONS_ADMIN: String(!disabled),
			OXICLOUD_ENABLE_CONTENT_SEARCH: String(process.argv.includes('--content')),
			OXICLOUD_MESSAGEBUS_ENABLE: 'true',
			OXICLOUD_NOTIFY_INTERNAL_USERS_ON_SHARE: 'true',
			OXICLOUD_ENABLE_MAGIC_LINK: 'false',
			...extra
		}
	});
	fs.closeSync(log);
}
async function stop() {
	if (!app || app.exitCode !== null || app.signalCode !== null) return;
	const exited = once(app, 'exit');
	app.kill();
	await exited;
}
async function ready() {
	await until(async () => {
		assert.equal(app.exitCode, null);
		return await fetch(origin + '/ready').then((r) => r.ok).catch(() => false);
	}, 'application readiness');
	const identity = await (await fetch(origin + '/api/version')).json();
	assert.equal(identity.source_sha, cfg.OXI_OPS_SHA);
	console.log(JSON.stringify({ root, database, origin, identity, executable: digest(fs.readFileSync(cfg.OXI_OPS_BINARY)) }));
}

async function request(context, method, url, expected, data, extra = {}) {
	const csrf = (await context.cookies()).find((cookie) => cookie.name === 'oxicloud_csrf');
	const response = await context.request.fetch(origin + url, {
		method, data,
		headers: { Origin: origin, ...(csrf && { 'X-CSRF-Token': csrf.value }), ...extra }
	});
	assert.equal(response.status(), expected, method + ' ' + url + ': ' + (response.status() === expected ? '' : await response.text()));
	return response;
}

async function socket(page, topic) {
	return page.evaluate(async (topic) => {
		const csrf = document.cookie.split('; ').find((cookie) => cookie.startsWith('oxicloud_csrf='))?.split('=')[1];
		const res = await fetch('/api/rt/ticket', { method: 'POST', headers: { 'X-CSRF-Token': csrf } });
		if (!res.ok) throw new Error('Ticket ' + res.status);
		const { subprotocol } = await res.json();
		const wsUrl = new URL('/api/rt/ws', location.href);
		wsUrl.protocol = location.protocol === 'https:' ? 'wss:' : 'ws:';
		const ws = new WebSocket(wsUrl, subprotocol);
		const witness = { frames: [], closed: null };
		window.operationsWitness = witness;
		ws.addEventListener('close', (evt) => { witness.closed = evt.code; });
		return new Promise((resolve, reject) => {
			ws.addEventListener('error', reject, { once: true });
			ws.addEventListener('open', () => ws.send(JSON.stringify({
				jsonrpc: '2.0', id: 1, method: 'rt.subscribe', params: { topic }
			})));
			ws.addEventListener('message', ({ data }) => {
				const frame = JSON.parse(data);
				witness.frames.push(frame);
				if (frame.id === 1) resolve(frame);
			});
		});
	}, topic);
}

async function browserProfile(name) {
	const context = await chromium.launchPersistentContext(path.join(root, name), {
		channel: cfg.OXI_OPS_BROWSER ?? 'msedge', headless: true, locale: 'en-US'
	});
	browsers.push(context);
	return context;
}

async function main() {
	assert.match(cfg.OXI_OPS_SHA, /^[a-f0-9]{40}$/);
	assert.match(cfg.OXI_OPS_PG_PORT, /^\d+$/);
	docker('createdb', '-U', 'postgres', database);
	fs.mkdirSync(path.join(root, 'themes', 'witness'), { recursive: true });
	fs.writeFileSync(path.join(root, 'themes', 'witness', 'index.css'), ':root { --ops-witness: rgb(21, 87, 123); }');
	const portHolder = net.createServer();
	appPort = await listen(portHolder);
	await new Promise((resolve) => portHolder.close(resolve));
	proxy = http.createServer((req, res) => {
		const upstream = http.request({ host: '127.0.0.1', port: appPort, path: req.url, method: req.method, headers: req.headers }, (reply) => {
			res.writeHead(reply.statusCode, reply.headers);
			reply.pipe(res);
		});
		upstream.on('error', () => {
			if (res.headersSent) res.destroy();
			else res.writeHead(502).end();
		});
		res.on('close', () => upstream.destroy());
		req.pipe(upstream);
	});
	proxy.on('connection', (conn) => {
		connections.add(conn);
		conn.on('close', () => connections.delete(conn));
	});
	proxy.on('upgrade', (req, client, head) => {
		const upstream = net.connect(appPort, '127.0.0.1', () => {
			const headers = req.rawHeaders.flatMap((value, i, all) => i % 2 ? [] : [value + ': ' + all[i + 1]]);
			upstream.write([req.method + ' ' + req.url + ' HTTP/1.1', ...headers, '', ''].join('\r\n'));
			upstream.write(head);
			client.pipe(upstream).pipe(client);
		});
		upstream.on('error', () => client.destroy());
		client.on('error', () => upstream.destroy());
		client.on('close', () => upstream.destroy());
	});
	origin = 'http://127.0.0.1:' + await listen(proxy);
	start('first');
	await ready();
	const owner = await browserProfile('owner');
	await owner.addInitScript(() => localStorage.setItem('oxi-theme', 'dark'));
	await request(owner, 'POST', '/api/setup', 201, { username: 'ops-owner', email: 'owner@example.test', password });
	const page = await owner.newPage();
	page.on('pageerror', (error) => errors.push(error.message));
	page.on('console', (msg) => {
		if (/content security policy|mime type.*stylesheet/i.test(msg.text())) errors.push(msg.text());
	});
	await page.goto(origin + '/login');
	assert.equal(await page.locator('html').getAttribute('data-color-scheme'), 'dark');
	await page.locator('#login-username').fill('ops-owner');
	await page.locator('#login-password').fill(password);
	await page.locator('form.auth-form button[type=submit]').click();
	await page.waitForURL((url) => url.pathname !== '/login');
	const config = await (await request(owner, 'GET', '/api/config', 200)).json();
	assert.equal(config.features.operations_admin, !disabled);
	assert.equal(config.features.markdown_collab, false);
	const css = await request(owner, 'GET', '/themes/active.css', 200);
	assert.equal(css.headers()['content-type'], 'text/css; charset=utf-8');
	const etag = css.headers().etag;
	assert(etag);
	await request(owner, 'HEAD', '/themes/active.css', 304, undefined, { 'If-None-Match': etag });

	if (disabled) {
		for (const url of ['/api/admin/jobs', '/api/admin/settings/appearance', '/api/admin/banners', '/api/admin/notify/info']) {
			await request(owner, 'GET', url, 404);
		}
		for (const section of ['jobs', 'appearance']) {
			await page.goto(origin + '/admin/' + section);
			await page.getByText('This admin page is unavailable for this session.').waitFor();
		}
		assert.deepEqual(errors, []);
		await stop();
		start('restart-disabled');
		await ready();
		await request(owner, 'GET', '/api/admin/operations', 200);
		await request(owner, 'GET', '/api/admin/jobs', 404);
		return;
	}

	const member = await browserProfile('member');
	const user = (await (await request(owner, 'POST', '/api/admin/users', 201, {
		username: 'ops-member', email: 'member@example.test', password
	})).json()).user;
	await request(member, 'POST', '/api/auth/login', 200, { username: 'ops-member', password });
	for (const url of ['/api/admin/dashboard', '/api/admin/jobs', '/api/admin/banners', '/api/admin/smtp/info', '/api/admin/settings/storage']) {
		await request(member, 'GET', url, 403);
	}
	await request(member, 'POST', '/api/admin/jobs/dedup_gc/trigger', 403);
	for (const url of ['/api/admin/storage/write-lock', '/api/admin/settings/storage/test', '/api/admin/jobs/consistency_batch/trigger', '/api/admin/jobs/runs/purge', '/api/admin/webhook/test']) {
		await request(owner, 'POST', url, 404);
	}
	await request(owner, 'POST', '/api/admin/jobs/blobs_consistency/trigger?repair=true', 400);
	const notify = await (await request(owner, 'GET', '/api/admin/notify/info', 200)).json();
	assert.deepEqual(notify, { min_severity: 'none', sinks: [], email_recipients: [] });
	assert.equal((await (await request(owner, 'GET', '/api/admin/smtp/info', 200)).json()).enabled, false);
	await request(owner, 'POST', '/api/admin/smtp/test', 503, { to: 'unused@example.test' });

	await page.goto(origin + '/admin/appearance');
	await page.locator('#appearance-theme').selectOption('witness');
	await page.getByRole('button', { name: 'Save', exact: true }).click();
	await page.getByText('Active theme: witness').waitFor();
	await page.waitForFunction(() => getComputedStyle(document.documentElement).getPropertyValue('--ops-witness').trim() === 'rgb(21, 87, 123)');
	await page.screenshot({ path: path.join(root, 'appearance.png') });
	await page.goto(origin + '/admin/jobs');
	for (const name of ['dedup_gc', 'blobs_consistency', 'job_runs_cleanup']) await page.getByText(name, { exact: true }).waitFor();
	await page.screenshot({ path: path.join(root, 'jobs.png') });
	await page.goto(origin + '/admin/maintenance');
	assert.equal(await page.getByRole('button', { name: 'Run consistency sweep' }).count(), 0);
	assert.equal(await page.getByRole('heading', { name: 'Backend write-lock' }).count(), 0);
	const memberPage = await member.newPage();
	await memberPage.goto(origin + '/files');
	assert.equal((await socket(memberPage, 'job:dedup_gc')).error.code, -32001);
	assert.equal((await socket(memberPage, 'user:' + user.id + ':notifications')).result.ok, true);
	await page.getByRole('textbox', { name: /English.*required/ }).fill('Synthetic banner');
	await page.getByRole('button', { name: 'Post banner' }).click();
	await memberPage.getByText('Synthetic banner', { exact: true }).waitFor();
	await page.screenshot({ path: path.join(root, 'banner.png') });
	const [drive] = await (await request(owner, 'GET', '/api/drives', 200)).json();
	const shared = await (await request(owner, 'POST', '/api/folders', 201, { name: 'Notify member', parent_id: drive.root_folder_id })).json();
	await request(owner, 'POST', '/api/grants', 201, { subject: { type: 'user', id: user.id }, resource: { type: 'folder', id: shared.id }, role: 'viewer' });
	await memberPage.waitForFunction(() => window.operationsWitness.frames.some((frame) => frame.params?.event === 'notification_received'));

	const role = '/api/admin/users/' + user.id + '/role';
	await request(owner, 'PUT', role, 200, { role: 'admin' });
	await request(member, 'POST', '/api/auth/login', 200, { username: 'ops-member', password });
	// Use a same-origin page without the SPA's automatic sign-out navigation
	// so the raw browser socket can report its close status.
	const rolePage = await member.newPage();
	await rolePage.goto(origin + '/health');
	assert.equal((await socket(rolePage, 'job:dedup_gc')).result.ok, true);
	await request(member, 'GET', '/api/admin/jobs', 200);
	await request(owner, 'PUT', role, 200, { role: 'user' });
	await request(owner, 'PUT', role, 200, { role: 'user' });
	await rolePage.waitForFunction(() => window.operationsWitness.closed === 1008);
	await request(member, 'GET', '/api/admin/jobs', 401);
	const records = (await (await request(owner, 'GET', '/api/admin/operations?action=account_role_changed', 200)).json()).items;
	assert.equal(records.length, 2);
	assert(records.every((event) => event.target.id === user.id && event.target.name === null && event.actor.name === null));
	const audit = await (await request(owner, 'GET', '/api/admin/operations/export', 200)).text();
	assert(!audit.includes(password) && !audit.includes('Synthetic banner') && !audit.includes('member@example.test'));
	assert(audit.includes('banner_created') && audit.includes('theme_selected'));
	assert.deepEqual(errors, []);

	async function publish(bytes, previous) {
		const input = {
			folder_id: drive.root_folder_id, name: 'reachable.txt', size_bytes: bytes.length,
			sha256: digest(bytes), conflict: previous ? 'replace' : 'fail',
			...(previous && { file_id: previous.file.id, base_version: previous.version_id })
		};
		const upload = await (await request(owner, 'POST', '/api/web/uploads', 201, input, { 'Idempotency-Key': randomUUID() })).json();
		const endpoint = '/api/web/uploads/' + upload.id;
		await request(owner, 'PUT', endpoint + '/parts/0', 200, bytes, {
			'Content-Type': 'application/octet-stream', 'X-Part-SHA256': digest(bytes)
		});
		return (await request(owner, 'POST', endpoint + '/complete', 200)).json();
	}
	const oldBytes = Buffer.from('retained version');
	const newBytes = Buffer.from('reachable current version');
	const oldVersion = await publish(oldBytes);
	const newVersion = await publish(newBytes, oldVersion);
	const original = '/api/files/' + newVersion.file.id + '?original=true';
	const history = '/api/files/' + oldVersion.file.id + '/versions/' + oldVersion.version_id + '/content';
	const quota = () => sql(`SELECT d.used,u.used FROM oxi_go.drive_quota d CROSS JOIN oxi_go.user_quota u
		WHERE d.id='${drive.id}' AND u.id=(SELECT owner_id FROM oxi_go.nodes WHERE id='${newVersion.file.id}')`);
	const previousQuota = quota();
	assert(previousQuota);
	const object = sql(`SELECT object_key FROM oxi_go.versions WHERE id='${newVersion.version_id}'`);
	const objectPath = path.join(root, 'objects', object + '.object');
	fs.renameSync(objectPath, objectPath + '.hold');
	try {
		const check = '/api/admin/jobs/blobs_consistency';
		const { run_id: checkRun } = await (await request(owner, 'POST', check + '/trigger?deep=true', 202)).json();
		const run = check + '/runs/' + checkRun;
		await until(async () => (await (await request(owner, 'GET', run, 200)).json()).status === 'Completed', 'consistency check');
		const findings = await (await request(owner, 'GET', run + '/findings', 200)).json();
		assert.equal(findings.length, 1);
		assert.equal(findings[0].kind, 'missing_blob');
		assert.equal(findings[0].resource_id, object);
		assert(!fs.existsSync(objectPath));
	} finally {
		fs.renameSync(objectPath + '.hold', objectPath);
	}
	const zip = await (await request(owner, 'POST', '/api/web/archives', 202, {
		file_ids: [newVersion.file.id], folder_ids: []
	}, { 'Idempotency-Key': randomUUID() })).json();
	const archiveStatus = '/api/web/archives/' + zip.id;
	const archive = await until(async () => {
		const row = await (await request(owner, 'GET', archiveStatus, 200)).json();
		assert.notEqual(row.state, 'failed');
		return row.state === 'ready' && row;
	}, 'prepared archive');
	const archiveURL = archive.download_url ?? archiveStatus + '/content';
	const beforeArchive = digest(await (await request(owner, 'GET', archiveURL, 200)).body());

	const first = '00000000-0000-4000-8000-000000000001';
	const fault = '00000000-0000-4000-8000-000000000002';
	const foreign = '00000000-0000-4000-8000-000000000003';
	const faultPath = path.join(root, 'objects', fault + '.object');
	fs.writeFileSync(path.join(root, 'objects', first + '.object'), 'obsolete');
	fs.writeFileSync(path.join(root, 'objects', foreign + '.object'), 'foreign');
	fs.mkdirSync(faultPath);
	fs.writeFileSync(path.join(faultPath, 'held'), 'synthetic delete interruption');
	sql(`INSERT INTO oxi_go.objects(backend,key,size,sha256) VALUES
		('local-v1','${first}',8,sha256('obsolete'::bytea)), ('local-v1','${fault}',0,sha256(''::bytea)),
		('foreign','${foreign}',7,sha256('foreign'::bytea))`);
	const runs = '/api/admin/jobs/dedup_gc/runs';
	const paused = await until(async () => {
		const [run] = await (await request(owner, 'GET', runs, 200)).json();
		return run?.status === 'Paused' && run;
	}, 'automatic GC pause');
	assert.equal(paused.cursor_hex, Buffer.from(first).toString('hex'));
	assert.equal(paused.stats.scanned_count, 1);
	assert.equal(sql(`SELECT staged FROM oxi_go.operator_runs WHERE id='${paused.id}'`), fault);
	await stop();
	start('restart');
	await ready();
	const persisted = await (await request(owner, 'GET', runs + '/' + paused.id, 200)).json();
	assert.deepEqual(persisted, paused);
	// Windows retirement may have already moved the nonempty fixture directory.
	for (const dir of [faultPath, path.join(root, 'objects', '.retired-' + fault + '.object')]) {
		if (fs.existsSync(dir)) fs.unlinkSync(path.join(dir, 'held'));
	}
	const resumed = await (await request(owner, 'POST', '/api/admin/jobs/dedup_gc/trigger', 202)).json();
	assert.equal(resumed.run_id, paused.id);
	const finished = await until(async () => {
		const run = await (await request(owner, 'GET', runs + '/' + paused.id, 200)).json();
		return run.status === 'Completed' && run;
	}, 'automatic GC completion after restart');
	assert.equal(finished.stats.scanned_count, 2);
	assert.equal(finished.cursor_hex, Buffer.from(fault).toString('hex'));
	assert.equal(sql(`SELECT count(*) FROM oxi_go.objects WHERE key IN ('${first}','${fault}')`), '0');
	assert.equal(fs.readFileSync(path.join(root, 'objects', foreign + '.object'), 'utf8'), 'foreign');
	assert.equal(quota(), previousQuota);
	assert.deepEqual(await (await request(owner, 'GET', original, 200)).body(), newBytes);
	assert.deepEqual(await (await request(owner, 'GET', history, 200)).body(), oldBytes);
	assert.equal(digest(await (await request(owner, 'GET', archiveURL, 200)).body()), beforeArchive);
	console.log(JSON.stringify({ paused, finished, roleRecords: records.length, previousQuota, beforeArchive, errors }));
}

main().catch((error) => {
	console.error(error);
	process.exitCode = 1;
}).finally(async () => {
	await Promise.all(browsers.map((browser) => browser.close()));
	await stop();
	for (const conn of connections) conn.destroy();
	await new Promise((resolve) => proxy ? proxy.close(resolve) : resolve());
});
