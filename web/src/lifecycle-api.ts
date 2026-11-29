import {send} from './session'

export type TrashItem = {
  id: string
  name: string
  trashedAt: string
  expiresAt: string
}

export type FileVersion = {
  version_no: number
  size_bytes: number
  created_at: string
  content_hash: string
  is_current: boolean
}

export type OperationRecord = {
  id: string
  action: string
  resource_name: string
  byte_count: number | null
  created_at: string
  actor_id: string
}

type TrashPayload = {
  items?: Array<{
    trashed_at?: string
    expires_at?: string
    resource?: {id?: string; name?: string}
  }>
}

export async function deleteFile(token: string, fileId: string) {
  const response = await send(`/api/files/${fileId}`, token, {method: 'DELETE'})
  return {status: response.status}
}

export async function listTrash(token: string) {
  const response = await send('/api/trash/resources', token)
  if (!response.ok) {
    return {status: response.status, items: [] as TrashItem[]}
  }
  const body = (await response.json()) as TrashPayload
  const items = (body.items ?? [])
    .map((item) => ({
      id: item.resource?.id ?? '',
      name: item.resource?.name ?? '',
      trashedAt: item.trashed_at ?? '',
      expiresAt: item.expires_at ?? '',
    }))
    .filter((item) => item.id)
  return {status: response.status, items}
}

export async function restoreTrash(token: string, itemId: string) {
  const response = await send(`/api/trash/${itemId}/restore`, token, {method: 'POST'})
  return {status: response.status}
}

export async function listVersions(token: string, fileId: string) {
  const response = await send(`/api/files/${fileId}/versions`, token)
  if (!response.ok) {
    return {status: response.status, items: [] as FileVersion[]}
  }
  const body = (await response.json()) as {items?: FileVersion[]}
  return {status: response.status, items: body.items ?? []}
}

export async function restoreVersion(token: string, fileId: string, versionNo: number) {
  const response = await send(`/api/files/${fileId}/versions/${versionNo}/restore`, token, {
    method: 'POST',
  })
  return {status: response.status}
}

export async function replaceContent(token: string, fileId: string, file: File) {
  const response = await send(`/api/files/${fileId}/content`, token, {
    method: 'PUT',
    headers: {'Content-Type': 'application/octet-stream'},
    body: file,
  })
  return {status: response.status}
}

export async function downloadVersion(token: string, fileName: string, fileId: string, versionNo: number) {
  const response = await send(`/api/files/${fileId}/versions/${versionNo}`, token)
  const contentType = response.headers.get('content-type') ?? ''
  if (!response.ok || contentType.includes('application/json')) {
    return {ok: false as const, status: response.status}
  }
  const blob = await response.blob()
  const url = URL.createObjectURL(blob)
  const anchor = document.createElement('a')
  anchor.href = url
  anchor.download = `${fileName}.v${versionNo}`
  anchor.click()
  URL.revokeObjectURL(url)
  return {ok: true as const, status: response.status}
}

export async function listOperations(token: string) {
  const response = await send('/api/operations', token)
  if (!response.ok) {
    return {status: response.status, items: [] as OperationRecord[]}
  }
  const body = (await response.json()) as {items?: OperationRecord[]}
  return {status: response.status, items: body.items ?? []}
}
