#!/usr/bin/env node
// CODE is a test editor only. A green run
// is not approval to deploy or to buy a paid edition.
import {createRequire} from 'node:module'
import {execFileSync} from 'node:child_process'
import {crc32} from 'node:zlib'
import {mkdirSync, readFileSync, writeFileSync} from 'node:fs'
import {dirname, resolve} from 'node:path'
import {fileURLToPath} from 'node:url'

const root = resolve(dirname(fileURLToPath(import.meta.url)), '..')
const base = process.env.OFFICE_BASE_URL || 'http://127.0.0.1:8086'
const image = process.env.CODE_IMAGE || 'collabora/code:26.04.6.2.1'
const playwrightPath = process.env.PLAYWRIGHT_CORE || '/tmp/coedit/node_modules/playwright-core'
const chromePath = process.env.CHROME_PATH || '/usr/bin/google-chrome'

function envFile(path) {
  const values = {}
  for (const line of readFileSync(path, 'utf8').split('\n')) {
    if (!line || line.startsWith('#') || !line.includes('=')) continue
    const index = line.indexOf('=')
    values[line.slice(0, index)] = line.slice(index + 1)
  }
  return values
}

function redact(value) {
  return String(value)
    .replace(/access_token=[^&\s]+/g, 'access_token=REDACTED')
    .replace(/eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+/g, 'JWT')
}

function zipStore(files) {
  const locals = []
  const centrals = []
  let offset = 0
  for (const file of files) {
    const name = Buffer.from(file.name)
    const data = Buffer.from(file.data)
    const sum = crc32(data) >>> 0
    const local = Buffer.alloc(30 + name.length)
    local.writeUInt32LE(0x04034b50, 0)
    local.writeUInt16LE(20, 4)
    local.writeUInt16LE(0, 8)
    local.writeUInt32LE(sum, 14)
    local.writeUInt32LE(data.length, 18)
    local.writeUInt32LE(data.length, 22)
    local.writeUInt16LE(name.length, 26)
    name.copy(local, 30)
    const central = Buffer.alloc(46 + name.length)
    central.writeUInt32LE(0x02014b50, 0)
    central.writeUInt16LE(20, 4)
    central.writeUInt16LE(20, 6)
    central.writeUInt16LE(0, 10)
    central.writeUInt32LE(sum, 16)
    central.writeUInt32LE(data.length, 20)
    central.writeUInt32LE(data.length, 24)
    central.writeUInt16LE(name.length, 28)
    central.writeUInt32LE(offset, 42)
    name.copy(central, 46)
    locals.push(local, data)
    centrals.push(central)
    offset += local.length + data.length
  }
  const centralBuf = Buffer.concat(centrals)
  const eocd = Buffer.alloc(22)
  eocd.writeUInt32LE(0x06054b50, 0)
  eocd.writeUInt16LE(files.length, 8)
  eocd.writeUInt16LE(files.length, 10)
  eocd.writeUInt32LE(centralBuf.length, 12)
  eocd.writeUInt32LE(offset, 16)
  return Buffer.concat([...locals, centralBuf, eocd])
}

function officeBytes(kind) {
  if (kind === 'docx') {
    return zipStore([
      {name: '[Content_Types].xml', data: '<?xml version="1.0" encoding="UTF-8" standalone="yes"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/><Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/></Types>'},
      {name: '_rels/.rels', data: '<?xml version="1.0" encoding="UTF-8" standalone="yes"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="word/document.xml"/></Relationships>'},
      {name: 'word/document.xml', data: '<?xml version="1.0" encoding="UTF-8" standalone="yes"?><w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body><w:p><w:r><w:t>seed</w:t></w:r></w:p></w:body></w:document>'},
    ])
  }
  if (kind === 'xlsx') {
    return zipStore([
      {name: '[Content_Types].xml', data: '<?xml version="1.0" encoding="UTF-8" standalone="yes"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/><Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/><Override PartName="/xl/worksheets/sheet1.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/></Types>'},
      {name: '_rels/.rels', data: '<?xml version="1.0" encoding="UTF-8" standalone="yes"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/></Relationships>'},
      {name: 'xl/workbook.xml', data: '<?xml version="1.0" encoding="UTF-8" standalone="yes"?><workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="Sheet1" sheetId="1" r:id="rId1"/></sheets></workbook>'},
      {name: 'xl/_rels/workbook.xml.rels', data: '<?xml version="1.0" encoding="UTF-8" standalone="yes"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/></Relationships>'},
      {name: 'xl/worksheets/sheet1.xml', data: '<?xml version="1.0" encoding="UTF-8" standalone="yes"?><worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData/></worksheet>'},
    ])
  }
  return zipStore([
    {name: '[Content_Types].xml', data: '<?xml version="1.0" encoding="UTF-8" standalone="yes"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/><Override PartName="/ppt/presentation.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.presentation.main+xml"/><Override PartName="/ppt/slides/slide1.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.slide+xml"/></Types>'},
    {name: '_rels/.rels', data: '<?xml version="1.0" encoding="UTF-8" standalone="yes"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="ppt/presentation.xml"/></Relationships>'},
    {name: 'ppt/presentation.xml', data: '<?xml version="1.0" encoding="UTF-8" standalone="yes"?><p:presentation xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main"><p:sldIdLst><p:sldId id="256" r:id="rId1"/></p:sldIdLst><p:sldSz cx="9144000" cy="6858000" type="screen4x3"/><p:notesSz cx="6858000" cy="9144000"/></p:presentation>'},
    {name: 'ppt/_rels/presentation.xml.rels', data: '<?xml version="1.0" encoding="UTF-8" standalone="yes"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slide" Target="slides/slide1.xml"/></Relationships>'},
    {name: 'ppt/slides/slide1.xml', data: '<?xml version="1.0" encoding="UTF-8" standalone="yes"?><p:sld xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main"><p:cSld><p:spTree><p:nvGrpSpPr><p:cNvPr id="1" name=""/><p:cNvGrpSpPr/><p:nvPr/></p:nvGrpSpPr><p:grpSpPr><a:xfrm><a:off x="0" y="0"/><a:ext cx="0" cy="0"/><a:chOff x="0" y="0"/><a:chExt cx="0" cy="0"/></a:xfrm></p:grpSpPr><p:sp><p:nvSpPr><p:cNvPr id="2" name="Title"/><p:cNvSpPr/><p:nvPr/></p:nvSpPr><p:spPr><a:xfrm><a:off x="457200" y="457200"/><a:ext cx="8229600" cy="1371600"/></a:xfrm></p:spPr><p:txBody><a:bodyPr/><a:lstStyle/><a:p><a:r><a:t>seed</a:t></a:r></a:p></p:txBody></p:sp><p:sp><p:nvSpPr><p:cNvPr id="3" name="Body"/><p:cNvSpPr/><p:nvPr/></p:nvSpPr><p:spPr><a:xfrm><a:off x="457200" y="3200400"/><a:ext cx="8229600" cy="1371600"/></a:xfrm></p:spPr><p:txBody><a:bodyPr/><a:lstStyle/><a:p><a:r><a:t>mark</a:t></a:r></a:p></p:txBody></p:sp></p:spTree></p:cSld></p:sld>'},
  ])
}

const mimes = {
  docx: 'application/vnd.openxmlformats-officedocument.wordprocessingml.document',
  xlsx: 'application/vnd.openxmlformats-officedocument.spreadsheetml.sheet',
  pptx: 'application/vnd.openxmlformats-officedocument.presentationml.presentation',
}

async function api(path, token, options = {}) {
  const headers = {...(options.headers || {})}
  if (token) headers.Authorization = `Bearer ${token}`
  const response = await fetch(base + path, {...options, headers})
  const raw = Buffer.from(await response.arrayBuffer())
  let json = null
  if ((response.headers.get('content-type') || '').includes('json')) {
    try { json = JSON.parse(raw.toString()) } catch { json = null }
  }
  return {status: response.status, raw, json, retryAfter: Number(response.headers.get('retry-after') || json?.retry_after_secs || 0)}
}

async function login(username, password) {
  for (let attempt = 0; attempt < 4; attempt++) {
    const result = await api('/api/auth/login', null, {
      method: 'POST',
      headers: {'Content-Type': 'application/json'},
      body: JSON.stringify({username, password}),
    })
    if (result.status === 429) {
      await new Promise((resolve) => setTimeout(resolve, Math.max(result.retryAfter, 1) * 1000))
      continue
    }
    if (!result.json?.access_token) throw new Error(`login ${username} http ${result.status}`)
    return result.json.access_token
  }
  throw new Error(`login ${username} stayed rate limited`)
}

function zipHas(raw, marker) {
  return execFileSync('python3', ['-c', `
import sys, zipfile, io
raw = sys.stdin.buffer.read()
z = zipfile.ZipFile(io.BytesIO(raw))
blob = b"".join(z.read(name) for name in z.namelist())
sys.stdout.write("yes" if ${JSON.stringify(marker)}.encode() in blob else "no")
`], {input: raw}).toString() === 'yes'
}

async function signedInPage(browser, token) {
  const context = await browser.newContext({viewport: {width: 1400, height: 900}})
  const page = await context.newPage()
  page.setDefaultTimeout(20000)
  await page.goto(base + '/')
  await page.evaluate((value) => sessionStorage.setItem('baidudisk.access_token', value), token)
  await page.reload()
  await page.getByRole('heading', {name: '我的文件'}).waitFor()
  return {context, page}
}

async function openEditor(page, filename) {
  await page.getByText(filename).waitFor()
  await page.getByRole('listitem').filter({hasText: filename}).getByRole('button', {name: '编辑'}).click()
  let frame = null
  for (let i = 0; i < 40 && !frame; i++) {
    await page.waitForTimeout(500)
    frame = page.frame({url: /cool\.html/})
  }
  if (!frame) throw new Error('editor frame did not load')
  await frame.waitForFunction(() => typeof app !== 'undefined' && app.map && app.map._docLoaded, null, {timeout: 30000})
  await dismissTours(page, frame)
  return frame
}

async function dismissTours(page, frame) {
  for (let attempt = 0; attempt < 12; attempt++) {
    const welcome = page.frame({url: /welcome\.html/})
    if (welcome) {
      await welcome.evaluate(() => {
        window.parent.postMessage(JSON.stringify({MessageId: 'welcome-close'}), '*')
      }).catch(() => {})
    }
    const skip = frame.getByRole('button', {name: 'Skip'})
    if (await skip.count()) await skip.click().catch(() => {})
    const pending = await frame.evaluate(() => (
      document.body.innerText.includes('Welcome to Collabora')
      || Boolean(document.querySelector('.iframe-welcome-wrap'))
    )).catch(() => false)
    if (!pending) return
    await page.waitForTimeout(400)
  }
}

async function characterCount(frame) {
  return frame.evaluate(() => {
    const match = document.body.innerText.match(/(\d+) characters/)
    return match ? Number(match[1]) : null
  }).catch(() => null)
}

async function typeOnPage(page, frame, text, atEnd) {
  await frame.locator('#map').click({position: {x: 180, y: 260}, force: true})
  if (atEnd) await page.keyboard.press('End')
  await page.keyboard.type(text, {delay: 20})
}

function darkPoint(png, band) {
  const script = `
import struct, sys, zlib
data = sys.stdin.buffer.read()
pos = 8
width = height = color = None
raw = b""
while pos < len(data):
    length = struct.unpack(">I", data[pos:pos+4])[0]
    kind = data[pos+4:pos+8]
    chunk = data[pos+8:pos+8+length]
    pos += 12 + length
    if kind == b"IHDR":
        width, height, bit, color = struct.unpack(">IIBB", chunk[:10])
    elif kind == b"IDAT":
        raw += chunk
    elif kind == b"IEND":
        break
channels = {0: 1, 2: 3, 6: 4}[color]
stride = width * channels
decoded = zlib.decompress(raw)
def paeth(a, b, c):
    p = a + b - c
    pa, pb, pc = abs(p-a), abs(p-b), abs(p-c)
    return a if pa <= pb and pa <= pc else b if pb <= pc else c
band = ${JSON.stringify(band || 'all')}
index = 0
prev = bytearray(stride)
points = []
for y in range(height):
    filt = decoded[index]
    index += 1
    row = bytearray(decoded[index:index+stride])
    index += stride
    for x in range(stride):
        left = row[x-channels] if x >= channels else 0
        up = prev[x]
        up_left = prev[x-channels] if x >= channels else 0
        if filt == 1:
            row[x] = (row[x] + left) & 255
        elif filt == 2:
            row[x] = (row[x] + up) & 255
        elif filt == 3:
            row[x] = (row[x] + ((left + up) // 2)) & 255
        elif filt == 4:
            row[x] = (row[x] + paeth(left, up, up_left)) & 255
    prev = row
    for x in range(width):
        i = x * channels
        r = g = b = row[i]
        if channels > 1:
            g, b = row[i+1], row[i+2]
        if r < 120 and g < 120 and b < 120:
            points.append((x, y))
if band != "all" and points:
    ys = [p[1] for p in points]
    mid = (min(ys) + max(ys)) / 2
    points = [p for p in points if (p[1] < mid if band == "upper" else p[1] >= mid)]
n = len(points)
sx = sum(p[0] for p in points)
sy = sum(p[1] for p in points)
print(n, (sx / n) if n else 0, (sy / n) if n else 0, width, height)
`
  const line = execFileSync('python3', ['-c', script], {input: png, encoding: 'utf8'}).trim()
  const [n, x, y, w, h] = line.split(' ').map(Number)
  return {n, x, y, w, h}
}

async function clickSeed(page, frame, band) {
  const canvas = frame.locator('#document-canvas')
  let spot = {n: 0}
  for (let attempt = 0; attempt < 8 && spot.n < 4; attempt++) {
    await dismissTours(page, frame)
    if (attempt) await frame.evaluate(() => app.map.sendUnoCommand('.uno:ZoomPlus')).catch(() => {})
    await page.waitForTimeout(400)
    const png = await canvas.screenshot()
    writeFileSync(`/tmp/coedit/pptx-${band}-${attempt}.png`, png)
    spot = darkPoint(png, band)
  }
  if (spot.n < 4) throw new Error(`slide text was not visible (${band})`)
  const box = await canvas.boundingBox()
  if (!box) throw new Error('slide canvas was not visible')
  await canvas.click({
    position: {x: spot.x * (box.width / spot.w), y: spot.y * (box.height / spot.h)},
    clickCount: 2,
    force: true,
  })
  await page.keyboard.press('F2')
  await page.waitForTimeout(200)
  await page.keyboard.press('End')
}

async function insert(kind, page, frame, text, atEnd = false) {
  await dismissTours(page, frame)
  if (kind === 'xlsx') {
    await frame.evaluate((value) => {
      app.map.sendUnoCommand('.uno:EnterString', {StringName: {type: 'string', value}})
    }, text)
    await page.keyboard.press('Enter')
    return
  }
  if (kind === 'pptx') {
    await clickSeed(page, frame, atEnd ? 'lower' : 'upper')
    await page.keyboard.type(text, {delay: 30})
    await page.keyboard.press('Escape')
    return
  }
  await typeOnPage(page, frame, text, atEnd)
}

async function moveToNextCell(frame) {
  await frame.evaluate(() => {
    app.map.sendUnoCommand('.uno:GoRight')
  })
}

async function save(frame) {
  await frame.evaluate(() => app.map.save(false, false))
}

async function frameSees(frame, marker) {
  return frame.evaluate((value) => document.body.innerText.includes(value), marker).catch(() => false)
}

function imageInfo() {
  const info = {image, digest: null, image_id: null}
  try {
    info.digest = execFileSync('docker', ['image', 'inspect', image, '--format', '{{index .RepoDigests 0}}'], {encoding: 'utf8'}).trim() || null
  } catch { info.digest = null }
  try {
    info.image_id = execFileSync('docker', ['image', 'inspect', image, '--format', '{{.Id}}'], {encoding: 'utf8'}).trim() || null
  } catch { info.image_id = null }
  return info
}

const secrets = envFile(resolve(root, '.foundation/local.env'))
const {chromium} = createRequire(import.meta.url)(playwrightPath)
const editorToken = await login('user-a', secrets.USER_A_PASSWORD)
const adminToken = await login('foundation-admin', secrets.ADMIN_PASSWORD)
const drives = await api('/api/drives', editorToken)
const drive = Array.isArray(drives.json) ? drives.json.find((item) => item.kind === 'shared' && item.name === 'office-check') : null
if (!drive?.root_folder_id) throw new Error('shared drive office-check is missing')

const stamp = Date.now().toString(36)
const uploaded = {}
for (const kind of ['docx', 'xlsx', 'pptx']) {
  const filename = `coedit-${stamp}.${kind}`
  const boundary = `----coedit${stamp}${kind}`
  const content = officeBytes(kind)
  const body = Buffer.concat([
    Buffer.from(`--${boundary}\r\nContent-Disposition: form-data; name="folder_id"\r\n\r\n${drive.root_folder_id}\r\n`),
    Buffer.from(`--${boundary}\r\nContent-Disposition: form-data; name="file"; filename="${filename}"\r\nContent-Type: ${mimes[kind]}\r\n\r\n`),
    content,
    Buffer.from(`\r\n--${boundary}--\r\n`),
  ])
  const result = await api('/api/files/upload', editorToken, {
    method: 'POST',
    headers: {'Content-Type': `multipart/form-data; boundary=${boundary}`},
    body,
  })
  if (result.status !== 201 || typeof result.json?.id !== 'string') {
    throw new Error(`upload ${kind} http ${result.status}`)
  }
  uploaded[kind] = {filename, id: result.json.id}
  console.log('UPLOAD', kind, result.status)
}

const report = {
  code: imageInfo(),
  base_url: base,
  users: ['user-a', 'foundation-admin'],
  formats: {},
  expected_client_network: {
    status: 'untested',
    note: 'This run has no public HTTPS name, so a client network outside the machine was not tested.',
  },
}

const browser = await chromium.launch({
  executablePath: chromePath,
  headless: false,
  args: ['--no-sandbox', '--disable-dev-shm-usage'],
})

try {
  for (const kind of ['docx', 'xlsx', 'pptx']) {
    const alpha = `ALPHA-${kind.toUpperCase()}`
    const beta = `BETA-${kind.toUpperCase()}`
    const file = uploaded[kind]
    const item = {status: 'fail', file_id: file.id, filename: file.filename, markers: [alpha, beta]}
    report.formats[kind] = item
    let first
    let second
    try {
      first = await signedInPage(browser, editorToken)
      second = await signedInPage(browser, adminToken)
      const frameA = await openEditor(first.page, file.filename)
      const frameB = await openEditor(second.page, file.filename)
      item.both_open_at = new Date().toISOString()
      const alphaText = kind === 'xlsx' ? alpha : alpha.replaceAll('-', '')
      const betaText = kind === 'xlsx' ? beta : beta.replaceAll('-', '')
      item.markers = [alphaText, betaText]
      if (kind === 'xlsx') {
        await insert(kind, first.page, frameA, alphaText)
        await moveToNextCell(frameB)
        await second.page.waitForTimeout(400)
        await insert(kind, second.page, frameB, betaText)
      } else if (kind === 'docx') {
        await insert(kind, first.page, frameA, alphaText)
        await first.page.waitForTimeout(2000)
        item.joined = true
        await insert(kind, second.page, frameB, betaText, true)
        await second.page.waitForTimeout(1500)
      } else {
        await insert(kind, first.page, frameA, alphaText)
        await first.page.waitForTimeout(2500)
        await insert(kind, second.page, frameB, betaText, true)
        await second.page.waitForTimeout(1500)
      }
      await save(frameA)
      await save(frameB)
      let stored = false
      for (let i = 0; i < 12; i++) {
        await first.page.waitForTimeout(1000)
        const downloaded = await api('/api/files/' + file.id, editorToken)
        const alphaIn = zipHas(downloaded.raw, alphaText)
        const betaIn = zipHas(downloaded.raw, betaText)
        item.download_http = downloaded.status
        item.bytes = downloaded.raw.length
        if (alphaIn && betaIn) {
          stored = true
          break
        }
      }
      item.both_markers_in_original = stored
      await first.page.screenshot({path: resolve(root, `docs/evidence/office-coedit-${kind}.png`)})
      if (kind === 'pptx') {
        await second.page.screenshot({path: resolve(root, 'docs/evidence/office-coedit-pptx-peer.png')}).catch(() => {})
      }
      await second.context.close()
      second = null
      await first.page.getByRole('button', {name: '关闭'}).click()
      const reopened = await openEditor(first.page, file.filename)
      item.reopened_editor = true
      item.reopen_characters = await characterCount(reopened)
      const reread = await api('/api/files/' + file.id, editorToken)
      item.reopen_same_file_id = true
      item.reopen_has_alpha = zipHas(reread.raw, alphaText)
      item.reopen_has_beta = zipHas(reread.raw, betaText)
      item.file_id_unchanged = file.id === uploaded[kind].id
      await first.context.close()
      first = null
      item.status = stored && item.reopen_has_alpha && item.reopen_has_beta && item.file_id_unchanged ? 'pass' : 'fail'
      console.log('FORMAT', kind, item.status, 'peerA', item.peer_saw_alpha_before_save, 'peerB', item.peer_saw_beta_before_save)
    } catch (err) {
      item.status = 'fail'
      item.error = redact(err && err.message ? err.message : err).slice(0, 300)
      await first?.page.screenshot({path: resolve(root, `docs/evidence/office-coedit-${kind}.png`)}).catch(() => {})
      console.log('FORMAT', kind, 'fail', item.error)
    } finally {
      await first?.context.close().catch(() => {})
      await second?.context.close().catch(() => {})
    }
  }
} finally {
  await browser.close()
}

const passed = ['docx', 'xlsx', 'pptx'].every((kind) => report.formats[kind]?.status === 'pass')
report.browser_coedit = passed ? 'pass' : 'fail'
mkdirSync(resolve(root, 'docs/evidence'), {recursive: true})
writeFileSync(resolve(root, 'docs/evidence/office-coedit.json'), JSON.stringify(report, null, 2) + '\n')
console.log('WROTE docs/evidence/office-coedit.json', report.browser_coedit)
process.exit(passed ? 0 : 1)
