import {createRequire} from 'node:module'
import {readFileSync, mkdirSync} from 'node:fs'
import {dirname} from 'node:path'

const require = createRequire(process.env.PLAYWRIGHT_REQUIRE)
const {chromium} = require('playwright-core')

const plan = JSON.parse(readFileSync(process.argv[2], 'utf8'))
const user = process.env.PREVIEW_USER
const password = process.env.PREVIEW_PASSWORD
if (!user || !password) {
  throw new Error('PREVIEW_USER and PREVIEW_PASSWORD are required')
}

const bands = {
  '0.75': [0.45, 1.05],
  '1': [0.7, 1.35],
  '1.25': [0.9, 1.6],
  '1.5': [1.15, 1.9],
  '2': [1.55, 2.6],
}

const speeds = [
  {label: '0.75 倍', rate: 0.75},
  {label: '正常', rate: 1},
  {label: '1.25 倍', rate: 1.25},
  {label: '1.5 倍', rate: 1.5},
  {label: '2 倍', rate: 2},
]

function shot(page, file) {
  mkdirSync(dirname(file), {recursive: true})
  return page.screenshot({path: file, fullPage: true})
}

async function login(page) {
  await page.goto(plan.base + '/', {waitUntil: 'networkidle'})
  await page.getByLabel('用户名').fill(user)
  await page.getByLabel('口令').fill(password)
  await page.getByRole('button', {name: '登录'}).click()
  await page.getByRole('heading', {name: '我的文件'}).waitFor()
}

const kindSelector = {
  image: '[data-preview-kind="image"]',
  video: 'video[data-preview-kind="video"]',
  audio: 'audio[data-preview-kind="audio"]',
  pdf: 'iframe[data-preview-kind="pdf"]',
  text: '[data-preview-kind="text"]',
  unsupported: '[data-preview-kind="unsupported"]',
}

async function openFile(page, name, kind) {
  await page.locator(`[data-preview-file="${name}"]`).click()
  await page.locator(kindSelector[kind]).waitFor({timeout: 20000})
}

async function closePreview(page) {
  await page.keyboard.press('Escape')
  await page.locator('[data-preview-kind]').waitFor({state: 'detached', timeout: 5000})
}

async function sampleSpeeds(page) {
  const rows = []
  for (const speed of speeds) {
    await page.getByRole('radio', {name: speed.label}).click()
    await page.waitForFunction(
      (expected) => {
        const media = document.querySelector('video[data-preview-kind="video"], audio[data-preview-kind="audio"]')
        return media instanceof HTMLMediaElement && Math.abs(media.playbackRate - expected) < 0.001
      },
      speed.rate,
    )
    const row = await page.evaluate(async (expected) => {
      const media = document.querySelector('video[data-preview-kind="video"], audio[data-preview-kind="audio"]')
      if (!(media instanceof HTMLMediaElement)) {
        return {ok: false, reason: 'missing media'}
      }
      let playError = null
      if (media.paused) {
        try {
          await media.play()
        } catch (error) {
          playError = String(error)
        }
      }
      media.currentTime = 0.4
      if (media.seeking) {
        await new Promise((resolve) => media.addEventListener('seeked', () => resolve(), {once: true}))
      }
      const start = media.currentTime
      const wallStart = performance.now()
      await new Promise((resolve) => setTimeout(resolve, 1500))
      const wall = (performance.now() - wallStart) / 1000
      const delta = media.currentTime - start
      return {
        playbackRate: media.playbackRate,
        paused: media.paused,
        readyState: media.readyState,
        duration: media.duration,
        errorCode: media.error ? media.error.code : null,
        playError,
        currentSrc: media.currentSrc,
        videoWidth: 'videoWidth' in media ? media.videoWidth : null,
        videoHeight: 'videoHeight' in media ? media.videoHeight : null,
        delta,
        wall,
        ratio: wall > 0 ? delta / wall : null,
        expected,
      }
    }, speed.rate)
    const [low, high] = bands[String(speed.rate)]
    const ratioOk = typeof row.ratio === 'number' && row.ratio >= low && row.ratio <= high
    row.label = speed.label
    row.band = [low, high]
    row.ratioOk = ratioOk
    row.rateOk = Math.abs((row.playbackRate ?? 0) - speed.rate) < 0.001
    row.ok = row.rateOk && ratioOk && row.paused === false && row.errorCode == null && row.playError == null && row.readyState >= 2
    rows.push(row)
  }
  const slow = rows.find((row) => row.expected === 0.75)
  const fast = rows.find((row) => row.expected === 2)
  return {
    rows,
    separated: Boolean(slow && fast && slow.ratio != null && fast.ratio != null && fast.ratio >= slow.ratio + 0.4),
  }
}

const browser = await chromium.launch({
  executablePath: process.env.CHROME_PATH || '/usr/local/bin/google-chrome',
  headless: true,
  args: ['--no-sandbox', '--disable-dev-shm-usage', '--autoplay-policy=no-user-gesture-required'],
})

const report = {desktop: [], narrow: null, logout: null, otherUser: null, anonymous: null}
let crashed = null

try {
  const desktop = await browser.newContext({viewport: {width: 1280, height: 800}})
  const page = await desktop.newPage()
  await login(page)
  await shot(page, plan.shots.list)
  for (const item of plan.cases) {
    const entry = {name: item.name, kind: item.kind}
    try {
      await openFile(page, item.name, item.kind)
      if (item.kind === 'image') {
        await page.waitForFunction((name) => {
          const img = document.querySelector(`img[alt="${name}"]`)
          return img instanceof HTMLImageElement && img.complete && img.naturalWidth > 0
        }, item.name)
        const box = await page.locator(`img[alt="${item.name}"]`).evaluate((img) => ({
          naturalWidth: img.naturalWidth,
          naturalHeight: img.naturalHeight,
          complete: img.complete,
        }))
        entry.image = box
        entry.ok = box.complete && box.naturalWidth > 0 && box.naturalHeight > 0
        if (item.shot) {
          await shot(page, item.shot)
        }
      } else if (item.kind === 'video' || item.kind === 'audio') {
        if (item.speeds) {
          entry.playback = await sampleSpeeds(page)
          entry.ok = entry.playback.rows.every((row) => row.ok) && entry.playback.separated
          if (item.kind === 'video' && item.expectSize) {
            const size = entry.playback.rows[0]
            entry.sizeOk = size.videoWidth === item.expectSize.width && size.videoHeight === item.expectSize.height
            entry.ok = entry.ok && entry.sizeOk
          }
          if (item.shot) {
            await page.getByRole('radio', {name: '2 倍'}).click()
            await shot(page, item.shot)
          }
        }
      } else if (item.kind === 'pdf') {
        const header = await page.locator('[data-preview-kind="pdf"]').evaluate(async (frame) => {
          const response = await fetch(frame.src)
          const bytes = new Uint8Array(await response.arrayBuffer())
          return {status: response.status, prefix: String.fromCharCode(...bytes.slice(0, 5))}
        })
        entry.pdf = header
        entry.ok = header.status === 200 && header.prefix === '%PDF-'
      } else if (item.kind === 'text') {
        const visible = await page.getByText(item.marker).count()
        entry.ok = visible > 0
      } else if (item.kind === 'unsupported') {
        const title = await page.getByText('这个文件不能在页面里直接打开。').count()
        entry.ok = title > 0
      }
      await closePreview(page)
    } catch (error) {
      entry.ok = false
      entry.error = String(error).slice(0, 500)
    }
    report.desktop.push(entry)
  }

  const narrow = await browser.newContext({viewport: {width: 390, height: 844}})
  const phone = await narrow.newPage()
  await login(phone)
  const video = plan.cases.find((item) => item.kind === 'video')
  await openFile(phone, video.name, 'video')
  await phone.getByRole('radio', {name: '1.5 倍'}).click()
  await phone.waitForFunction(() => {
    const media = document.querySelector('video[data-preview-kind="video"]')
    return media instanceof HTMLMediaElement && Math.abs(media.playbackRate - 1.5) < 0.001
  })
  const narrowRate = await phone.locator('[data-preview-kind="video"]').evaluate((media) => media.playbackRate)
  await shot(phone, plan.shots.narrow)
  report.narrow = {file: video.name, playbackRate: narrowRate, ok: Math.abs(narrowRate - 1.5) < 0.001}
  await narrow.close()

  await page.getByRole('button', {name: '退出'}).click()
  await page.getByRole('heading', {name: '登录'}).waitFor()
  const afterLogout = await page.evaluate(async (fileId) => {
    const response = await fetch(`/api/files/${fileId}?inline=true&original=true`, {credentials: 'include', cache: 'no-store'})
    const type = response.headers.get('content-type') || ''
    const bytes = new Uint8Array(await response.arrayBuffer())
    return {
      status: response.status,
      contentType: type,
      looksLikeJson: type.includes('json'),
      byteLength: bytes.length,
      startsWithFtyp: bytes.length >= 8 && String.fromCharCode(...bytes.slice(4, 8)) === 'ftyp',
    }
  }, plan.ownedFileId)
  report.logout = {
    ...afterLogout,
    ok: afterLogout.status === 401 && afterLogout.looksLikeJson && !afterLogout.startsWithFtyp,
  }
  await desktop.close()

  const other = await browser.newContext({viewport: {width: 1280, height: 800}})
  const otherPage = await other.newPage()
  await otherPage.goto(plan.base + '/', {waitUntil: 'networkidle'})
  await otherPage.getByLabel('用户名').fill(process.env.PREVIEW_OTHER_USER)
  await otherPage.getByLabel('口令').fill(process.env.PREVIEW_OTHER_PASSWORD)
  await otherPage.getByRole('button', {name: '登录'}).click()
  await otherPage.getByRole('heading', {name: '我的文件'}).waitFor()
  const seen = await otherPage.locator(`[data-preview-file="${video.name}"]`).count()
  const denied = await otherPage.evaluate(async (fileId) => {
    const response = await fetch(`/api/files/${fileId}?inline=true&original=true`, {credentials: 'include', cache: 'no-store'})
    const type = response.headers.get('content-type') || ''
    const bytes = new Uint8Array(await response.arrayBuffer())
    return {
      status: response.status,
      contentType: type,
      looksLikeJson: type.includes('json'),
      startsWithFtyp: bytes.length >= 8 && String.fromCharCode(...bytes.slice(4, 8)) === 'ftyp',
    }
  }, plan.ownedFileId)
  report.otherUser = {fileListed: seen, fetch: denied, ok: seen === 0 && denied.status === 404 && denied.looksLikeJson && !denied.startsWithFtyp}
  await other.close()

  const anon = await browser.newContext()
  const anonPage = await anon.newPage()
  await anonPage.goto(plan.base + '/', {waitUntil: 'networkidle'})
  const loginVisible = await anonPage.getByRole('heading', {name: '登录'}).count()
  const anonFetch = await anonPage.evaluate(async (fileId) => {
    const response = await fetch(`/api/files/${fileId}?inline=true&original=true`, {cache: 'no-store'})
    const type = response.headers.get('content-type') || ''
    return {status: response.status, contentType: type, looksLikeJson: type.includes('json')}
  }, plan.ownedFileId)
  report.anonymous = {loginVisible, fetch: anonFetch, ok: loginVisible > 0 && anonFetch.status === 401 && anonFetch.looksLikeJson}
  await anon.close()
} catch (error) {
  crashed = String(error).slice(0, 800)
} finally {
  await browser.close()
}

report.crashed = crashed
process.stdout.write(JSON.stringify(report))
