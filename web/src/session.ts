import {previewKind, type PreviewKind} from './preview-kind'

export const TOKEN_KEY = 'baidudisk.access_token'

const TEXT_PREVIEW_CAP = 256 * 1024

export type DiskFile = {
  id: string
  name: string
  size: number
  mimeType: string
}

export type Folder = {
  id: string
  name: string
}

async function send(path: string, token: string | null, init: RequestInit = {}) {
  const headers = new Headers(init.headers)
  if (token) {
    headers.set('Authorization', `Bearer ${token}`)
  }
  return fetch(path, {...init, headers, credentials: 'include'})
}

export function inlineFilePath(id: string) {
  return `/api/files/${encodeURIComponent(id)}?inline=true&original=true`
}

export async function login(username: string, password: string) {
  const response = await send('/api/auth/login', null, {
    method: 'POST',
    headers: {'Content-Type': 'application/json'},
    body: JSON.stringify({username, password}),
  })
  const body = (await response.json()) as {access_token?: string}
  return {status: response.status, accessToken: body.access_token ?? null}
}

export async function currentUsername(token: string) {
  const response = await send('/api/auth/me', token)
  if (response.status === 401) {
    return {status: response.status, username: null}
  }
  const body = (await response.json()) as {
    full?: {user?: {username?: string}}
  }
  return {
    status: response.status,
    username: body.full?.user?.username ?? null,
  }
}

export async function personalFolder(token: string) {
  const response = await send('/api/folders', token)
  if (!response.ok) {
    return {status: response.status, folder: null}
  }
  const folders = (await response.json()) as Folder[]
  const folder = folders.find((item) => item.name === 'Personal') ?? null
  return {status: response.status, folder}
}

export async function listFiles(token: string, folderId: string) {
  const response = await send(`/api/files?folder_id=${encodeURIComponent(folderId)}`, token)
  if (!response.ok) {
    return {status: response.status, files: [] as DiskFile[]}
  }
  const rows = (await response.json()) as Array<{
    id: string
    name: string
    size: number
    mime_type?: string
  }>
  const files = rows.map((row) => ({
    id: row.id,
    name: row.name,
    size: row.size,
    mimeType: row.mime_type ?? '',
  }))
  return {status: response.status, files}
}

export async function uploadFile(token: string, folderId: string, file: File) {
  const body = new FormData()
  body.append('folder_id', folderId)
  body.append('file', file, file.name)
  const response = await send('/api/files/upload', token, {method: 'POST', body})
  return {status: response.status}
}

export async function downloadFile(token: string, file: DiskFile) {
  const response = await send(`/api/files/${file.id}`, token)
  const contentType = response.headers.get('content-type') ?? ''
  if (!response.ok || contentType.includes('application/json')) {
    return {ok: false as const, status: response.status}
  }
  const blob = await response.blob()
  const url = URL.createObjectURL(blob)
  const anchor = document.createElement('a')
  anchor.href = url
  anchor.download = file.name
  anchor.click()
  URL.revokeObjectURL(url)
  return {ok: true as const, status: response.status}
}

export type PreviewSource =
  | {kind: 'image' | 'video' | 'audio'; src: string; revoke: (() => void) | null}
  | {kind: 'pdf'; src: string; revoke: () => void}
  | {kind: 'text'; text: string; truncated: boolean}
  | {kind: 'unsupported'}
  | {kind: 'error'}

export function releasePreview(source: PreviewSource | null) {
  if (!source) {
    return
  }
  if (source.kind === 'pdf') {
    source.revoke()
  }
  if ((source.kind === 'image' || source.kind === 'video' || source.kind === 'audio') && source.revoke) {
    source.revoke()
  }
}

export async function endSession(token: string) {
  try {
    await send('/api/auth/logout', token, {
      method: 'POST',
      headers: {'Content-Type': 'application/json'},
      body: '{}',
    })
  } catch {
    return
  }
}

export async function openPreview(token: string, file: DiskFile): Promise<PreviewSource> {
  const kind = previewKind(file.mimeType, file.name)
  if (kind === 'unsupported') {
    return {kind}
  }
  const path = inlineFilePath(file.id)
  if (kind === 'text') {
    return readTextPreview(token, path)
  }
  if (kind === 'pdf') {
    return readBlobPreview(token, path, kind)
  }
  if (await cookieCanRead(path)) {
    return {kind, src: path, revoke: null}
  }
  return readBlobPreview(token, path, kind)
}

async function cookieCanRead(path: string) {
  const controller = new AbortController()
  try {
    const response = await fetch(path, {
      credentials: 'include',
      headers: {Range: 'bytes=0-0'},
      signal: controller.signal,
    })
    const status = response.status
    controller.abort()
    return status === 200 || status === 206
  } catch {
    return false
  }
}

async function readBlobPreview(
  token: string,
  path: string,
  kind: Extract<PreviewKind, 'image' | 'video' | 'audio' | 'pdf'>,
): Promise<PreviewSource> {
  const response = await send(path, token)
  const contentType = response.headers.get('content-type') ?? ''
  if (!response.ok || contentType.includes('application/json')) {
    return {kind: 'error'}
  }
  const src = URL.createObjectURL(await response.blob())
  return {kind, src, revoke: () => URL.revokeObjectURL(src)}
}

async function readTextPreview(token: string, path: string): Promise<PreviewSource> {
  const response = await send(path, token)
  const contentType = response.headers.get('content-type') ?? ''
  if (!response.ok || contentType.includes('application/json')) {
    return {kind: 'error'}
  }
  const raw = await response.text()
  if (raw.length > TEXT_PREVIEW_CAP) {
    return {kind: 'text', text: raw.slice(0, TEXT_PREVIEW_CAP), truncated: true}
  }
  return {kind: 'text', text: raw, truncated: false}
}
