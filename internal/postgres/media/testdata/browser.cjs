const assert = require('node:assert/strict');
const { createHash } = require('node:crypto');
const { readFile } = require('node:fs/promises');
const { join } = require('node:path');

const [base, artifacts, stage, expectedImage, expectedVideo] = process.argv.slice(2);
const { chromium } = require(join(artifacts, 'node_modules', 'playwright-core'));

async function main() {
	const browser = await chromium.launch({
		channel: process.env.OXICLOUD_R3P_BROWSER_CHANNEL || 'msedge',
		headless: true
	});
	try {
		const context = await browser.newContext({ acceptDownloads: true });
		const page = await context.newPage();
		const ranges = [];
		page.on('response', async (response) => {
			const span = (await response.allHeaders())['content-range'];
			if (span) ranges.push([response.status(), span]);
		});
		const login = await context.request.post(base + '/api/auth/login', {
			headers: { Origin: base },
			data: { username: 'r3p-owner', password: 'fixture password for R3P' }
		});
		assert.equal(login.status(), 200);
		await page.goto(base + '/r3p-fixture');
		await page.waitForFunction(() => document.querySelector('img').naturalWidth === 400);
		const pdf = await page.evaluate(async () => {
			const canvas = document.querySelector('canvas[data-pdf]');
			if (!canvas) return null;
			const pdfjs = await import('/r3p-pdfjs/pdf.mjs');
			pdfjs.GlobalWorkerOptions.workerSrc = '/r3p-pdfjs/pdf.worker.mjs';
			const documentPDF = await pdfjs.getDocument({ url: canvas.dataset.pdf }).promise;
			const first = await documentPDF.getPage(1);
			const viewport = first.getViewport({ scale: 1 });
			canvas.width = viewport.width;
			canvas.height = viewport.height;
			await first.render({ canvas, viewport }).promise;
			return {
				pages: documentPDF.numPages, width: canvas.width, height: canvas.height,
				pixel: Array.from(canvas.getContext('2d').getImageData(50, 50, 1, 1).data)
			};
		});
		if (pdf) {
			assert.equal(pdf.pages, 1);
			assert.equal(pdf.width, 200);
			assert.equal(pdf.height, 160);
			assert.ok(pdf.pixel[0] > 160 && pdf.pixel[1] < 70 && pdf.pixel[3] === 255);
		}
		const positions = {};
		for (const [tag, time] of [['audio', 1.3], ['video', 5.2]]) {
			positions[tag] = await page.locator(tag).evaluate(async (element, seek) => {
				if (element.readyState < 1) {
					await new Promise((resolve, reject) => {
						element.addEventListener('loadedmetadata', resolve, { once: true });
						element.addEventListener('error', reject, { once: true });
					});
				}
				await element.play();
				element.pause();
				await new Promise((resolve) => {
					element.addEventListener('seeked', resolve, { once: true });
					element.currentTime = seek;
				});
				return element.currentTime;
			}, time);
			assert.ok(Math.abs(positions[tag] - time) < 0.1);
		}
		const files = [];
		for (const [link, filename, expected] of [['Save original', '图片.png', expectedImage], ['Save video', '视频.webm', expectedVideo]]) {
			const event = page.waitForEvent('download');
			await page.getByRole('link', { name: link }).click();
			const download = await event;
			assert.equal(download.suggestedFilename(), filename);
			const saved = join(artifacts, stage + '-' + filename);
			await download.saveAs(saved);
			const bytes = await readFile(saved);
			const sha256 = createHash('sha256').update(bytes).digest('hex');
			assert.equal(sha256, expected);
			files.push({ filename, bytes: bytes.length, sha256 });
		}
		assert.ok(ranges.some(([status]) => status === 206));
		console.log(JSON.stringify({
			browser: browser.version(), stage, imageWidth: 400, pdf, positions, ranges, files
		}));
	} finally {
		await browser.close();
	}
}

main().catch((error) => {
	console.error(error);
	process.exitCode = 1;
});
