export const PLAYBACK_RATES = [
  {value: '0.75', rate: 0.75, label: '0.75 倍'},
  {value: '1', rate: 1, label: '正常'},
  {value: '1.25', rate: 1.25, label: '1.25 倍'},
  {value: '1.5', rate: 1.5, label: '1.5 倍'},
  {value: '2', rate: 2, label: '2 倍'},
] as const

export type PlaybackValue = (typeof PLAYBACK_RATES)[number]['value']

export type PreviewKind = 'image' | 'video' | 'audio' | 'pdf' | 'text' | 'unsupported'

const BY_MIME: Record<string, PreviewKind> = {
  'image/png': 'image',
  'image/jpeg': 'image',
  'image/gif': 'image',
  'image/webp': 'image',
  'video/mp4': 'video',
  'audio/mpeg': 'audio',
  'audio/wav': 'audio',
  'audio/x-wav': 'audio',
  'audio/wave': 'audio',
  'application/pdf': 'pdf',
  'text/plain': 'text',
}

const BY_EXTENSION: Record<string, PreviewKind> = {
  png: 'image',
  jpg: 'image',
  jpeg: 'image',
  gif: 'image',
  webp: 'image',
  mp4: 'video',
  mp3: 'audio',
  wav: 'audio',
  pdf: 'pdf',
  txt: 'text',
}

export function playbackRateFor(value: string): number {
  const match = PLAYBACK_RATES.find((item) => item.value === value)
  return match ? match.rate : 1
}

export function previewKind(mimeType: string, fileName: string): PreviewKind {
  const mime = mimeType.split(';')[0]?.trim().toLowerCase() ?? ''
  if (mime && mime !== 'application/octet-stream') {
    return BY_MIME[mime] ?? 'unsupported'
  }
  const dot = fileName.lastIndexOf('.')
  if (dot < 0 || dot === fileName.length - 1) {
    return 'unsupported'
  }
  return BY_EXTENSION[fileName.slice(dot + 1).toLowerCase()] ?? 'unsupported'
}
