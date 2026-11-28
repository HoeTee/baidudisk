export const TOKEN_KEY = 'baidudisk.access_token'

export type DiskFile = {
  id: string
  name: string
  size: number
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
  return fetch(path, {...init, headers})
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
  const files = (await response.json()) as DiskFile[]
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
