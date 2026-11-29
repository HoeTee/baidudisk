export type ArchiveEntry = {
  index: number
  name: string
  uncompressed_bytes: number
  compressed_bytes: number
  is_directory: boolean
}

export type ArchiveListing = {
  format: string
  archive_bytes: number
  file_count: number
  entries: ArchiveEntry[]
}

type ErrorBody = {
  error?: string
  file_count?: number
  size?: number
}

async function send(path: string, token: string, init: RequestInit = {}) {
  const headers = new Headers(init.headers)
  headers.set('Authorization', `Bearer ${token}`)
  return fetch(path, {...init, headers})
}

export function archiveErrorText(status: number, body: ErrorBody) {
  if (body.error === 'too_many_files') {
    return `这个压缩包有 ${body.file_count ?? '超过 5000'} 个文件，一次最多打开 5000 个。`
  }
  if (body.error === 'archive_too_large') {
    return `这个压缩包有 ${body.size ?? ''} 字节，超过 16 GiB 上限。`
  }
  if (body.error === 'path_traversal') {
    return '压缩包里有不安全路径，已拒绝打开。'
  }
  if (body.error === 'symlink') {
    return '压缩包里有符号链接，已拒绝打开。'
  }
  if (body.error === 'encrypted') {
    return '加密压缩包不能在线打开。'
  }
  if (body.error === 'unauthorized' || status === 401) {
    return '登录已失效。'
  }
  if (body.error === 'not_found' || status === 404) {
    return '没有找到这个文件，或当前账号不能读取它。'
  }
  if (body.error === 'resource_limit') {
    return '这个文件超出解压资源限制，已拒绝取出。'
  }
  return '暂时打不开这个压缩包。'
}

async function readError(response: Response) {
  const body = (await response.json().catch(() => ({}))) as ErrorBody
  return {status: response.status, message: archiveErrorText(response.status, body)}
}

export async function listArchive(token: string, fileId: string) {
  const response = await send(`/api/archives/${encodeURIComponent(fileId)}`, token)
  if (!response.ok) {
    return {ok: false as const, ...(await readError(response))}
  }
  const listing = (await response.json()) as ArchiveListing
  return {ok: true as const, status: response.status, listing}
}

export async function fetchEntry(token: string, fileId: string, index: number) {
  const response = await send(`/api/archives/${encodeURIComponent(fileId)}/entries/${index}`, token)
  const contentType = response.headers.get('content-type') ?? ''
  if (!response.ok || contentType.includes('application/json')) {
    return {ok: false as const, ...(await readError(response)), bytes: null}
  }
  const bytes = new Uint8Array(await response.arrayBuffer())
  return {ok: true as const, status: response.status, bytes}
}

export function saveEntryBytes(name: string, bytes: Uint8Array) {
  const blob = new Blob([bytes])
  const url = URL.createObjectURL(blob)
  const anchor = document.createElement('a')
  anchor.href = url
  anchor.download = name.split('/').pop() || 'entry'
  anchor.click()
  URL.revokeObjectURL(url)
}

export async function extractEntry(token: string, fileId: string, index: number, folderId: string) {
  const response = await send(`/api/archives/${encodeURIComponent(fileId)}/extract`, token, {
    method: 'POST',
    headers: {'Content-Type': 'application/json'},
    body: JSON.stringify({index, folder_id: folderId}),
  })
  if (!response.ok) {
    return {ok: false as const, ...(await readError(response))}
  }
  const saved = (await response.json()) as {id?: string; name?: string; size?: number}
  return {ok: true as const, status: response.status, name: saved.name ?? ''}
}
