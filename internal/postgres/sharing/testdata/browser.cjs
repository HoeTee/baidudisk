const assert = require('node:assert/strict');
const { createHash, randomUUID } = require('node:crypto');
const { readFile } = require('node:fs/promises');
const { join } = require('node:path');

const [base, evidence, fileToken, folderToken, fileID, folderID] = process.argv.slice(2);
const { chromium } = require(join(evidence, 'browser', 'node_modules', 'playwright-core'));

async function run() {
	const browser = await chromium.launch({ channel: 'msedge', headless: true });
	try {
		const context = await browser.newContext({ acceptDownloads: true });
		const page = await context.newPage();
		await page.goto(base + '/r3s-fixture');
		const paths = await page.evaluate(async ({ fileToken, folderToken, fileID, folderID, key }) => {
			async function json(path, data, status = 200, headers = {}) {
				const response = await fetch(path, data === undefined ? undefined : {
					method: 'POST',
					headers: { 'Content-Type': 'application/json', ...headers },
					body: JSON.stringify(data)
				});
				if (response.status !== status) throw new Error(path + ' returned ' + response.status);
				return response.json();
			}
			async function unlock(token) {
				const challenge = await json('/api/s/' + token, undefined, 401);
				if (!challenge.requiresPassword) throw new Error('No password challenge');
				return json('/api/s/' + token + '/verify', { password: 'R3S synthetic fixture password' });
			}
			const file = await unlock(fileToken);
			const folder = await unlock(folderToken);
			const listing = await json('/api/folders/' + folderID + '/resources?share=' + folder.id);
			if (!listing.items.some((row) => row.resource.id === fileID)) throw new Error('Missing child');
			const original = await json('/api/s/' + fileToken + '/downloads?share=' + file.id,
				{ file_id: fileID, idempotency_key: key.file });
			const queued = await json('/api/web/archives?share=' + folder.id,
				{ folder_ids: [folderID] }, 202, { 'Idempotency-Key': key.job });
			for (let i = 0; i < 100; i++) {
				const job = await json('/api/web/archives/' + queued.id + '?share=' + folder.id);
				if (job.state === 'ready') {
					const archive = await json('/api/s/' + folderToken + '/downloads?share=' + folder.id,
						{ archive_id: job.id, idempotency_key: key.zip });
					return { original: original.url, archive: archive.url };
				}
				if (job.state === 'failed') throw new Error('Archive preparation failed');
				await new Promise((resolve) => setTimeout(resolve, 50));
			}
			throw new Error('Archive preparation timed out');
		}, { fileToken, folderToken, fileID, folderID, key: { file: randomUUID(), job: randomUUID(), zip: randomUUID() } });
		for (const [id, filename, output] of [['original', '原件.txt', 'original.txt'], ['archive', 'OxiCloud.zip', 'archive.zip']]) {
			const link = page.locator('#' + id);
			await link.evaluate((element, path) => { element.href = path; }, paths[id]);
			const [download] = await Promise.all([page.waitForEvent('download'), link.click()]);
			assert.equal(download.suggestedFilename(), filename);
			const path = join(evidence, output);
			await download.saveAs(path);
			const bytes = await readFile(path);
			console.log(JSON.stringify({ filename, bytes: bytes.length, sha256: createHash('sha256').update(bytes).digest('hex') }));
		}
	} finally {
		await browser.close();
	}
}

run().catch((err) => {
	console.error(err);
	process.exitCode = 1;
});
