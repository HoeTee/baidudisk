/** Visual family used for the coloured icon and the preview picker. */
export type FileKind = 'folder' | 'image' | 'doc' | 'sheet' | 'slide' | 'pdf' | 'text' | 'video' | 'audio' | 'archive' | 'other';

export function extensionOf(name: string): string {
  const index = name.lastIndexOf('.');
  return index <= 0 || index === name.length - 1 ? '' : name.slice(index + 1).toLowerCase();
}

const IMAGE = new Set(['jpg', 'jpeg', 'png', 'gif', 'webp', 'bmp', 'svg', 'avif', 'heic', 'ico', 'tif', 'tiff']);
const VIDEO = new Set(['mp4', 'mov', 'mkv', 'webm', 'avi', 'm4v', 'wmv', 'flv', '3gp']);
const AUDIO = new Set(['mp3', 'wav', 'flac', 'aac', 'ogg', 'm4a', 'opus', 'wma']);
const ARCHIVE = new Set(['zip', 'rar', '7z', 'tar', 'gz', 'bz2', 'xz', 'tgz', 'iso']);
const TEXT = new Set(['txt', 'md', 'markdown', 'log', 'csv', 'json', 'xml', 'yaml', 'yml', 'ini', 'conf', 'sh', 'js', 'ts', 'py', 'go', 'rs', 'html', 'css']);
const SHEET = new Set(['xlsx', 'xls', 'xlsm', 'csv']);
const SLIDE = new Set(['pptx', 'ppt', 'pps', 'ppsx']);
const DOC = new Set(['docx', 'doc', 'odt', 'rtf', 'pages']);

/** Office extensions a WOPI host can usually edit; the live list comes from discovery. */
export const OFFICE_EXTENSIONS = new Set(['docx', 'doc', 'xlsx', 'xls', 'pptx', 'ppt', 'odt', 'ods', 'odp']);

export function fileKind(item: { type: string; name: string; category?: string }): FileKind {
  if (item.type !== 'file') return 'folder';
  const ext = extensionOf(item.name);
  // Match explicit extensions BEFORE server MIME categories because OOXML
  // containers (.docx/.xlsx/.pptx/.odt) sniff as ZIP ("Archive") on the server.
  if (IMAGE.has(ext)) return 'image';
  if (VIDEO.has(ext)) return 'video';
  if (AUDIO.has(ext)) return 'audio';
  if (ext === 'pdf') return 'pdf';
  if (SHEET.has(ext)) return 'sheet';
  if (SLIDE.has(ext)) return 'slide';
  if (DOC.has(ext)) return 'doc';
  if (ARCHIVE.has(ext)) return 'archive';
  if (TEXT.has(ext)) return 'text';
  if (item.category === 'Image') return 'image';
  if (item.category === 'Video') return 'video';
  if (item.category === 'Audio') return 'audio';
  if (item.category === 'PDF') return 'pdf';
  if (item.category === 'Text' || item.category === 'Markdown') return 'text';
  if (item.category === 'Archive') return 'archive';
  return 'other';
}

/** Inline preview strategy for the viewer. `office` is the WOPI-gated branch. */
export function previewKind(item: { type: string; name: string; category?: string }): 'image' | 'video' | 'audio' | 'pdf' | 'text' | 'office' | 'none' {
  switch (fileKind(item)) {
    case 'image':
      return 'image';
    case 'video':
      return 'video';
    case 'audio':
      return 'audio';
    case 'pdf':
      return 'pdf';
    case 'text':
      return 'text';
    case 'doc':
    case 'sheet':
    case 'slide':
      return 'office';
    default:
      return 'none';
  }
}

export function isOfficeDocument(item: { type: string; name: string; category?: string }): boolean {
  return previewKind(item) === 'office';
}

/** The server browses ZIP containers only; every other archive kind stays a plain download. */
export function isZipArchive(item: { type: string; name: string }): boolean {
  return item.type === 'file' && extensionOf(item.name) === 'zip';
}

/** Baidu category pill filter — the same families the SecondaryRail offers. */
export function matchesCategory(item: { type: string; name: string; category?: string }, category: string | undefined): boolean {
  if (!category) return true;
  if (item.type !== 'file') return false;
  const kind = fileKind(item);
  switch (category) {
    case 'image':
      return kind === 'image';
    case 'doc':
      return kind === 'doc' || kind === 'sheet' || kind === 'slide' || kind === 'pdf' || kind === 'text';
    case 'video':
      return kind === 'video';
    case 'audio':
      return kind === 'audio';
    case 'other':
      return kind === 'archive' || kind === 'other';
    default:
      return true;
  }
}
