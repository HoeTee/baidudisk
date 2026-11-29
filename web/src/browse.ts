export type DiskFile = {
  id: string
  name: string
  size: number
  mimeType: string
  category: string
}

export type BrowseKind = 'all' | 'image' | 'video' | 'document' | 'audio' | 'other'

export const DOCUMENT_CATEGORIES = [
  'PDF',
  'WordProcessor',
  'Spreadsheet',
  'Presentation',
  'Markdown',
  'Text',
] as const

const DOCUMENT_CATEGORY_SET: ReadonlySet<string> = new Set(DOCUMENT_CATEGORIES)

export function parseFile(raw: unknown): DiskFile | null {
  if (typeof raw !== 'object' || raw === null || Array.isArray(raw)) return null
  const row = raw as Record<string, unknown>
  const {id, name, size, mime_type: mimeType, category} = row
  if (
    typeof id !== 'string' ||
    typeof name !== 'string' ||
    typeof mimeType !== 'string' ||
    typeof category !== 'string' ||
    typeof size !== 'number' ||
    !Number.isFinite(size)
  ) {
    return null
  }
  return {id, name, size, mimeType, category}
}

export function browseKindForCategory(category: string): BrowseKind {
  if (category === 'Image') return 'image'
  if (category === 'Video') return 'video'
  if (category === 'Audio') return 'audio'
  if (DOCUMENT_CATEGORY_SET.has(category)) return 'document'
  return 'other'
}

const KIND_LABEL: Record<BrowseKind, string> = {
  all: '全部',
  image: '图片',
  video: '视频',
  document: '文档',
  audio: '音频',
  other: '其他',
}

export function browseKindLabel(kind: BrowseKind): string {
  return KIND_LABEL[kind]
}
