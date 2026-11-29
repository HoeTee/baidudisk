import type {DiskFile} from './session'

export type OfficeExt = 'docx' | 'xlsx' | 'pptx'

const OFFICE_EXTS: readonly OfficeExt[] = ['docx', 'xlsx', 'pptx']

export function officeExtension(name: string): OfficeExt | null {
  const dot = name.lastIndexOf('.')
  if (dot < 0 || dot === name.length - 1) {
    return null
  }
  const ext = name.slice(dot + 1).toLowerCase()
  for (const officeExt of OFFICE_EXTS) {
    if (officeExt === ext) {
      return officeExt
    }
  }
  return null
}

export type EditorUrl = {
  editorUrl: string
  accessToken: string
  accessTokenTtl: number
}

export function parseEditorUrl(value: unknown): EditorUrl | null {
  if (typeof value !== 'object' || value === null || Array.isArray(value)) {
    return null
  }
  const editorUrl = Reflect.get(value, 'editor_url')
  const accessToken = Reflect.get(value, 'access_token')
  const accessTokenTtl = Reflect.get(value, 'access_token_ttl')
  if (typeof editorUrl !== 'string' || editorUrl.length === 0) {
    return null
  }
  if (typeof accessToken !== 'string' || accessToken.length === 0) {
    return null
  }
  if (typeof accessTokenTtl !== 'number' || !Number.isFinite(accessTokenTtl)) {
    return null
  }
  return {editorUrl, accessToken, accessTokenTtl}
}

export function wopiHostPageUrl(fileId: string, accessToken: string): string {
  return `/wopi/edit/${encodeURIComponent(fileId)}?access_token=${encodeURIComponent(accessToken)}`
}

export type OfficeSession =
  | {phase: 'closed'}
  | {phase: 'opening'; file: DiskFile}
  | {phase: 'ready'; file: DiskFile; hostPageUrl: string}
  | {phase: 'failed'; file: DiskFile; message: string}
