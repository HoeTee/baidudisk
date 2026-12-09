import {
  FileArchive,
  FileAudio,
  FileCode,
  FileImage,
  FileQuestion,
  FileSpreadsheet,
  FileText,
  FileVideo,
  Folder,
  Presentation
} from 'lucide-react';
import { extensionOf, fileKind, type FileKind } from '../lib/fileTypes';

function glyph(kind: FileKind, size: number) {
  const common = { size, strokeWidth: 2.1 } as const;
  switch (kind) {
    case 'folder':
      return <Folder {...common} />;
    case 'image':
      return <FileImage {...common} />;
    case 'sheet':
      return <FileSpreadsheet {...common} />;
    case 'slide':
      return <Presentation {...common} />;
    case 'text':
      return <FileCode {...common} />;
    case 'video':
      return <FileVideo {...common} />;
    case 'audio':
      return <FileAudio {...common} />;
    case 'archive':
      return <FileArchive {...common} />;
    case 'other':
      return <FileQuestion {...common} />;
    default:
      return <FileText {...common} />;
  }
}

interface FileTypeIconProps {
  item: { type: 'file' | 'folder'; name: string; category: string };
  size?: number;
}

/** Baidu-style coloured file glyph: the family picks the icon, the kind picks the colour token. */
export function FileTypeIcon({ item, size = 18 }: FileTypeIconProps) {
  const kind = fileKind({ type: item.type, name: item.name, category: item.category as never });
  return (
    <span className={`fti fti--${kind}`} aria-hidden="true">
      {glyph(kind, size)}
    </span>
  );
}

export function extensionLabel(name: string): string {
  return extensionOf(name).toUpperCase().slice(0, 5);
}
