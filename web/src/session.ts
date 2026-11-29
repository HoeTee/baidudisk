import {browseKindForCategory, parseFile, type BrowseKind, type DiskFile} from './browse'
import {parseEditorUrl} from './office'
import {previewKind, type PreviewKind} from './preview-kind'

export const TOKEN_KEY = 'baidudisk.access_token'

const TEXT_PREVIEW_CAP = 256 * 1024

export type {DiskFile}

export type Folder = {
  id: string
  name: string
}

export async function send(path: string, token: string | null, init: RequestInit = {}) {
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

const DENIAL_TEXT: Record<string, string> = {
  org_downloads_disabled: '组织已关闭下载',
  user_downloads_disabled: '该用户的下载已关闭',
  file_downloads_disabled: '该文件不允许下载',
  download_limit_reached: '已达到下载次数上限',
}

export function denialMessage(reason: string) {
  const text = DENIAL_TEXT[reason]
  return text ? `${text}（${reason}）` : reason
}

export type ControlsPolicy = {
  watermark_enabled: boolean
  downloads_enabled: boolean
  download_allowed: boolean
}

export type FileControl = {
  download_allowed: boolean
  max_downloads_per_user: number | null
  downloads_used: number
}

export async function getControlsPolicy(token: string) {
  const response = await send('/api/controls/policy', token)
  const result = await readJson<{
    watermark_enabled?: boolean
    downloads_enabled?: boolean
    download_allowed?: boolean
  }>(response)
  const body = result.body
  const policy =
    response.ok && body
      ? {
          watermark_enabled: body.watermark_enabled === true,
          downloads_enabled: body.downloads_enabled === true,
          download_allowed: body.download_allowed !== false,
        }
      : null
  return {status: response.status, policy}
}

export async function putControlsPolicy(
  token: string,
  policy: {watermark_enabled: boolean; downloads_enabled: boolean},
) {
  const response = await send('/api/controls/policy', token, {
    method: 'PUT',
    headers: {'Content-Type': 'application/json'},
    body: JSON.stringify(policy),
  })
  return {status: response.status}
}

export async function putUserDownload(token: string, userId: string, downloadAllowed: boolean) {
  const response = await send(`/api/controls/users/${encodeURIComponent(userId)}`, token, {
    method: 'PUT',
    headers: {'Content-Type': 'application/json'},
    body: JSON.stringify({download_allowed: downloadAllowed}),
  })
  return {status: response.status}
}

export async function deleteUserDownload(token: string, userId: string) {
  const response = await send(`/api/controls/users/${encodeURIComponent(userId)}`, token, {
    method: 'DELETE',
  })
  return {status: response.status}
}

export async function getFileControl(token: string, fileId: string) {
  const response = await send(`/api/controls/files/${encodeURIComponent(fileId)}`, token)
  const result = await readJson<{
    download_allowed?: boolean
    max_downloads_per_user?: number | null
    downloads_used?: number
  }>(response)
  const body = result.body
  const rule =
    response.ok && body
      ? {
          download_allowed: body.download_allowed !== false,
          max_downloads_per_user:
            typeof body.max_downloads_per_user === 'number' ? body.max_downloads_per_user : null,
          downloads_used: typeof body.downloads_used === 'number' ? body.downloads_used : 0,
        }
      : null
  return {status: response.status, rule}
}

export async function putFileControl(
  token: string,
  fileId: string,
  rule: {download_allowed: boolean; max_downloads_per_user: number | null},
) {
  const response = await send(`/api/controls/files/${encodeURIComponent(fileId)}`, token, {
    method: 'PUT',
    headers: {'Content-Type': 'application/json'},
    body: JSON.stringify(rule),
  })
  return {status: response.status}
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
  const body: unknown = await response.json()
  const files = Array.isArray(body)
    ? body.flatMap((row) => {
        const file = parseFile(row)
        return file ? [file] : []
      })
    : []
  return {status: response.status, files}
}

export async function filesByKind(token: string, folderId: string, kind: BrowseKind) {
  const listed = await listFiles(token, folderId)
  if (listed.status !== 200 || kind === 'all') return listed
  return {
    status: 200,
    files: listed.files.filter((file) => browseKindForCategory(file.category) === kind),
  }
}

export async function uploadFile(token: string, folderId: string, file: File) {
  const body = new FormData()
  body.append('folder_id', folderId)
  body.append('file', file, file.name)
  const response = await send('/api/files/upload', token, {method: 'POST', body})
  return {status: response.status}
}

export async function uploadFiles(token: string, folderId: string, files: File[]) {
  const results: {name: string; status: number}[] = []
  for (const file of files) {
    try {
      const result = await uploadFile(token, folderId, file)
      results.push({name: file.name, status: result.status})
    } catch {
      results.push({name: file.name, status: 0})
    }
  }
  return results
}

export const GIBIBYTE = 1_073_741_824

export const MEMBER_LEVELS = [
  {value: 'bd_manage', label: '可管理'},
  {value: 'bd_share_download', label: '可分享下载'},
  {value: 'bd_view_only', label: '仅查看'},
  {value: 'bd_upload_only', label: '仅上传'},
  {value: 'bd_edit', label: '编辑'},
] as const

export type Account = {
  id: string
  username: string
  role: string
  quotaBytes: number
  usedBytes: number
}

export type DirectoryUser = {
  id: string
  username: string
  quotaBytes: number
  usedBytes: number
}

export type GroupFolder = {
  id: string
  name: string
  rootFolderId: string
}

export type FolderGrant = {
  id: string
  subjectId: string
  role: string
}

type ApiResult<T> = {status: number; body: T | null; message: string}

async function readJson<T>(response: Response): Promise<ApiResult<T>> {
  const text = await response.text()
  if (!text) {
    return {status: response.status, body: null, message: ''}
  }
  try {
    const parsed = JSON.parse(text) as T & {message?: string}
    return {status: response.status, body: parsed, message: parsed.message ?? ''}
  } catch {
    return {status: response.status, body: null, message: ''}
  }
}

export function levelLabel(wire: string) {
  return MEMBER_LEVELS.find((item) => item.value === wire)?.label ?? wire
}

export async function currentAccount(token: string): Promise<ApiResult<Account>> {
  const response = await send('/api/auth/me', token)
  const result = await readJson<{
    full?: {
      user?: {id?: string; username?: string; role?: string}
      storage_quota_bytes?: number
      storage_used_bytes?: number
    }
  }>(response)
  const full = result.body?.full
  if (!full?.user?.id) {
    return {status: result.status, body: null, message: result.message}
  }
  return {
    status: result.status,
    message: result.message,
    body: {
      id: full.user.id,
      username: full.user.username ?? '',
      role: full.user.role ?? 'user',
      quotaBytes: full.storage_quota_bytes ?? 0,
      usedBytes: full.storage_used_bytes ?? 0,
    },
  }
}

export async function listDirectory(token: string): Promise<ApiResult<DirectoryUser[]>> {
  const response = await send('/api/admin/users?limit=200', token)
  const result = await readJson<{
    users?: Array<{
      user?: {id?: string; username?: string}
      storage_quota_bytes?: number
      storage_used_bytes?: number
    }>
  }>(response)
  const users = (result.body?.users ?? [])
    .filter((row) => row.user?.id)
    .map((row) => ({
      id: row.user?.id ?? '',
      username: row.user?.username ?? row.user?.id ?? '',
      quotaBytes: row.storage_quota_bytes ?? 0,
      usedBytes: row.storage_used_bytes ?? 0,
    }))
  return {status: result.status, body: users, message: result.message}
}

export async function assignQuota(token: string, userId: string, quotaBytes: number) {
  const response = await send(`/api/admin/users/${userId}/quota`, token, {
    method: 'PUT',
    headers: {'Content-Type': 'application/json'},
    body: JSON.stringify({quota_bytes: quotaBytes}),
  })
  return readJson<{message?: string}>(response)
}

export async function listGroupFolders(token: string): Promise<ApiResult<GroupFolder[]>> {
  const response = await send('/api/drives', token)
  const result = await readJson<Array<{id?: string; name?: string; kind?: string; root_folder_id?: string}>>(response)
  const folders = (Array.isArray(result.body) ? result.body : [])
    .filter((drive) => drive.kind === 'shared' && drive.id && drive.root_folder_id)
    .map((drive) => ({
      id: drive.id ?? '',
      name: drive.name ?? '',
      rootFolderId: drive.root_folder_id ?? '',
    }))
  return {status: result.status, body: folders, message: result.message}
}

export async function createGroupFolder(token: string, name: string, ownerId: string) {
  const response = await send('/api/drives', token, {
    method: 'POST',
    headers: {'Content-Type': 'application/json'},
    body: JSON.stringify({kind: 'shared', name, owner: {type: 'user', id: ownerId}}),
  })
  return readJson<{id?: string; message?: string}>(response)
}

export async function listFolderGrants(token: string, driveId: string): Promise<ApiResult<FolderGrant[]>> {
  const response = await send(`/api/drives/${driveId}/members`, token)
  const result = await readJson<Array<{id?: string; subject?: {id?: string}; role?: string}>>(response)
  const grants = (Array.isArray(result.body) ? result.body : []).map((grant) => ({
    id: grant.id ?? '',
    subjectId: grant.subject?.id ?? '',
    role: grant.role ?? '',
  }))
  return {status: result.status, body: grants, message: result.message}
}

export async function addFolderMember(token: string, driveId: string, userId: string, role: string) {
  const response = await send(`/api/drives/${driveId}/members`, token, {
    method: 'POST',
    headers: {'Content-Type': 'application/json'},
    body: JSON.stringify({subject: {type: 'user', id: userId}, role}),
  })
  return readJson<{message?: string}>(response)
}

export async function downloadFile(token: string, file: DiskFile) {
  const response = await send(`/api/files/${file.id}`, token)
  const contentType = response.headers.get('content-type') ?? ''
  if (!response.ok || contentType.includes('application/json')) {
    const result = await readJson<{reason?: string}>(response)
    const reason = typeof result.body?.reason === 'string' ? result.body.reason : null
    return {ok: false as const, status: response.status, reason}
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

export type SharedDrive = {
  id: string
  name: string
  rootFolderId: string
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
}

function sharedDrive(value: unknown): SharedDrive | null {
  if (!isRecord(value) || value.kind !== 'shared') {
    return null
  }
  const id = value.id
  const name = value.name
  const rootFolderId = value.root_folder_id
  if (typeof id !== 'string' || id.length === 0) {
    return null
  }
  if (typeof name !== 'string' || name.length === 0) {
    return null
  }
  if (typeof rootFolderId !== 'string' || rootFolderId.length === 0) {
    return null
  }
  return {id, name, rootFolderId}
}

function noSharedDrives(status: number) {
  const drives: SharedDrive[] = []
  return {status, drives}
}

export async function listSharedDrives(token: string) {
  const response = await send('/api/drives', token)
  if (!response.ok) {
    return noSharedDrives(response.status)
  }
  let body: unknown
  try {
    body = await response.json()
  } catch {
    return noSharedDrives(response.status)
  }
  if (!Array.isArray(body)) {
    return noSharedDrives(0)
  }
  const drives: SharedDrive[] = []
  for (const item of body) {
    const drive = sharedDrive(item)
    if (drive) {
      drives.push(drive)
    }
  }
  return {status: response.status, drives}
}

export async function fetchEditorUrl(token: string, fileId: string, action: 'edit' | 'view') {
  const response = await send(
    `/api/wopi/editor-url?file_id=${encodeURIComponent(fileId)}&action=${encodeURIComponent(action)}`,
    token,
  )
  if (!response.ok) {
    return {status: response.status, editor: null}
  }
  let body: unknown
  try {
    body = await response.json()
  } catch {
    return {status: response.status, editor: null}
  }
  return {status: response.status, editor: parseEditorUrl(body)}
}

export type SharePreview = {
  id: string
  item_kind: string
  item_id: string
  owner_id: string
  expires_at: string | null
  name: string | null
  size: number | null
  children: ShareChild[]
}

export type ShareChild = {
  id: string
  name: string
  size: number
}

export type DashShare = {
  id: string
  owner_id: string
  item_kind: string
  item_id: string
  preview_count: number
  download_count: number
  save_count: number
}

async function readBody(response: Response) {
  const text = await response.text()
  if (!text) {
    return null
  }
  try {
    return JSON.parse(text) as unknown
  } catch {
    return null
  }
}

function errorTypeOf(body: unknown) {
  if (!body || typeof body !== 'object' || !('error_type' in body)) {
    return null
  }
  const value = (body as {error_type?: unknown}).error_type
  return typeof value === 'string' ? value : null
}

export function shareMessage(errorType: string | null, status: number) {
  switch (errorType) {
    case 'Unauthenticated':
      return '需要登录。'
    case 'Revoked':
      return '分享已撤销。'
    case 'Expired':
      return '分享已过期。'
    case 'Forbidden':
      return '没有权限。'
    case 'BadCode':
      return '提取码不正确。'
    case 'NotFound':
      return '没有这个分享。'
    case 'UnknownUser':
      return '没有这个用户。'
    case 'ChildRequired':
      return '选择文件夹中的一个文件。'
    case 'InvalidInput':
      return '填写的内容无法提交。'
    case 'AnonymousShareDisabled':
      return '匿名分享已关闭。'
    default:
      return `请求没有完成（${status}）。`
  }
}

export async function createShare(
  token: string,
  input: {
    itemKind: string
    itemId: string
    recipientUsername: string
    code: string
    expiresAt: string
  },
) {
  const payload: Record<string, string> = {
    item_kind: input.itemKind,
    item_id: input.itemId,
    recipient_username: input.recipientUsername,
    code: input.code,
  }
  if (input.expiresAt) {
    payload.expires_at = input.expiresAt
  }
  const response = await send('/api/baidudisk/shares', token, {
    method: 'POST',
    headers: {'Content-Type': 'application/json'},
    body: JSON.stringify(payload),
  })
  const body = await readBody(response)
  const id =
    body && typeof body === 'object' && 'id' in body && typeof (body as {id?: unknown}).id === 'string'
      ? (body as {id: string}).id
      : null
  return {status: response.status, id, errorType: errorTypeOf(body)}
}

export async function revokeShare(token: string, shareId: string) {
  const response = await send(`/api/baidudisk/shares/${encodeURIComponent(shareId)}/revoke`, token, {
    method: 'POST',
  })
  const body = await readBody(response)
  return {status: response.status, errorType: errorTypeOf(body)}
}

export async function openShare(token: string, shareId: string, code: string) {
  const params = new URLSearchParams()
  if (code) {
    params.set('code', code)
  }
  const response = await send(`/baidudisk/share/${encodeURIComponent(shareId)}?${params}`, token)
  const body = await readBody(response)
  if (!response.ok || !body || typeof body !== 'object' || !('id' in body)) {
    return {ok: false as const, status: response.status, errorType: errorTypeOf(body)}
  }
  return {ok: true as const, status: response.status, preview: body as SharePreview}
}

export async function openShareContent(
  token: string,
  shareId: string,
  code: string,
  childId: string | null,
  name: string,
) {
  const params = new URLSearchParams()
  if (code) {
    params.set('code', code)
  }
  if (childId) {
    params.set('child_id', childId)
  }
  const response = await send(
    `/baidudisk/share/${encodeURIComponent(shareId)}/content?${params}`,
    token,
  )
  const contentType = response.headers.get('content-type') ?? ''
  if (!response.ok || contentType.includes('application/json')) {
    const body = await readBody(response)
    return {ok: false as const, status: response.status, errorType: errorTypeOf(body)}
  }
  saveBlob(await response.blob(), name)
  return {ok: true as const, status: response.status}
}

export async function saveShare(
  token: string,
  shareId: string,
  code: string,
  childId: string | null,
) {
  const response = await send(`/baidudisk/share/${encodeURIComponent(shareId)}/save`, token, {
    method: 'POST',
    headers: {'Content-Type': 'application/json'},
    body: JSON.stringify({code, child_id: childId}),
  })
  const body = await readBody(response)
  const name =
    body && typeof body === 'object' && 'name' in body && typeof (body as {name?: unknown}).name === 'string'
      ? (body as {name: string}).name
      : null
  if (response.status !== 201 || !name) {
    return {ok: false as const, status: response.status, errorType: errorTypeOf(body)}
  }
  return {ok: true as const, status: response.status, name}
}

export async function shareDashboard(token: string) {
  const response = await send('/baidudisk/share-dashboard', token)
  const body = await readBody(response)
  const shares =
    body && typeof body === 'object' && 'shares' in body && Array.isArray((body as {shares?: unknown}).shares)
      ? ((body as {shares: DashShare[]}).shares)
      : null
  if (!response.ok || !shares) {
    return {ok: false as const, status: response.status, errorType: errorTypeOf(body), shares: [] as DashShare[]}
  }
  return {ok: true as const, status: response.status, errorType: null, shares}
}

function saveBlob(blob: Blob, name: string) {
  const url = URL.createObjectURL(blob)
  const anchor = document.createElement('a')
  anchor.href = url
  anchor.download = name
  anchor.click()
  URL.revokeObjectURL(url)
}
