import { render, screen, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { Item } from '../api/types';
import { __resetI18n } from '../i18n';
import { previewKind } from '../lib/fileTypes';
import { __resetSession, bootstrap } from '../state/session';
import { FileViewerModal } from './FileViewerModal';

function makeFile(overrides: Partial<Item>): Item {
  return {
    id: 'file-1',
    name: 'demo.docx',
    drive_id: 'd1',
    owner_id: 'u1',
    created_at: '2026-12-08T00:00:00Z',
    modified_at: '2026-12-08T00:00:00Z',
    folder_id: 'root',
    size: 34477,
    type: 'file',
    category: 'Archive',
    etag: '"e1"',
    is_shared: false,
    is_favorite: false,
    ...overrides
  };
}

describe('FileViewerModal preview & WOPI fixes', () => {
  beforeEach(() => {
    __resetI18n('zh');
    __resetSession();
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  it('classifies .docx/.xlsx/.pptx as office even when the server sniffs category=Archive', () => {
    expect(previewKind(makeFile({ name: '合作协议.docx', category: 'Archive' }))).toBe('office');
    expect(previewKind(makeFile({ name: '预算表.xlsx', category: 'Archive' }))).toBe('office');
    expect(previewKind(makeFile({ name: '汇报.pptx', category: 'Archive' }))).toBe('office');
    expect(previewKind(makeFile({ name: '归档.zip', category: 'Archive' }))).toBe('none');
  });

  it('mints a WOPI access_token and embeds /wopi/edit/{id}?access_token=... for .docx when wopi=true', async () => {
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = typeof input === 'string' ? input : input instanceof URL ? input.href : input.url;
      if (url === '/api/config') return new Response(JSON.stringify({ version: 't', initialized: true, features: { wopi: true }, auth: {} }), { status: 200 });
      if (url === '/api/auth/me') return new Response(JSON.stringify({ user: { id: 'u1', username: 'a', email: 'a@b.c', role: 'admin', is_external: false } }), { status: 200 });
      if (url === '/wopi/supported-extensions') return new Response(JSON.stringify(['doc', 'docx', 'xlsx', 'pptx']), { status: 200 });
      if (url === '/api/wopi/editor-url?file_id=doc-1&action=edit') {
        return new Response(JSON.stringify({ editor_url: 'http://127.0.0.1:9980/browser/cool.html', access_token: 'tok-xyz', access_token_ttl: 9999 }), { status: 200 });
      }
      throw new Error(`unexpected ${url}`);
    });
    vi.stubGlobal('fetch', fetchMock);
    await bootstrap();

    render(<FileViewerModal file={makeFile({ id: 'doc-1', name: '合作协议.docx', category: 'Archive' })} onClose={() => undefined} />);
    const frame = await screen.findByTestId('viewer-office-frame');
    expect(frame).toHaveAttribute('src', '/wopi/edit/doc-1?access_token=tok-xyz');
  });

  it('fetches authenticated ?original=true bytes into a PDF blob iframe instead of bare /api/files/{id}', async () => {
    const createUrl = vi.fn().mockReturnValue('blob:http://127.0.0.1/pdf-1');
    const revokeUrl = vi.fn();
    Object.defineProperty(URL, 'createObjectURL', { configurable: true, writable: true, value: createUrl });
    Object.defineProperty(URL, 'revokeObjectURL', { configurable: true, writable: true, value: revokeUrl });
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = typeof input === 'string' ? input : input instanceof URL ? input.href : input.url;
      if (url === '/api/config') return new Response(JSON.stringify({ version: 't', initialized: true, features: { wopi: false }, auth: {} }), { status: 200 });
      if (url === '/api/auth/me') return new Response(JSON.stringify({ user: { id: 'u1', username: 'a', email: 'a@b.c', role: 'admin', is_external: false } }), { status: 200 });
      if (url === '/api/files/pdf-1?original=true') return new Response(new Uint8Array([0x25, 0x50, 0x44, 0x46]), { status: 200, headers: { 'Content-Type': 'application/pdf' } });
      throw new Error(`unexpected ${url}`);
    });
    vi.stubGlobal('fetch', fetchMock);
    await bootstrap();

    const { unmount } = render(<FileViewerModal file={makeFile({ id: 'pdf-1', name: '介绍.pdf', category: 'PDF' })} onClose={() => undefined} />);
    const frame = await screen.findByTestId('viewer-pdf-frame');
    expect(frame).toHaveAttribute('src', 'blob:http://127.0.0.1/pdf-1');
    expect(createUrl).toHaveBeenCalledTimes(1);
    unmount();
    await waitFor(() => expect(revokeUrl).toHaveBeenCalledWith('blob:http://127.0.0.1/pdf-1'));
  });
});
