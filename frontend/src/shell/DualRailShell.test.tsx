import { render, screen, waitFor } from '@testing-library/react';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { Drive, Me } from '../api/types';
import { __resetI18n } from '../i18n';
import { __resetDrives } from '../state/drives';
import { __resetSession, bootstrap } from '../state/session';
import { DualRailShell } from './DualRailShell';

const drives: Drive[] = [
  {
    id: 'd-personal',
    kind: 'personal',
    name: 'Personal',
    root_folder_id: 'root-1',
    default_for_user: 'u1',
    used_bytes: 1024,
    quota_bytes: 1024 * 1024 * 1024,
    policies: {},
    caller_role: 'owner',
    created_at: '',
    updated_at: ''
  },
  {
    id: 'd-team',
    kind: 'shared',
    name: '设计部',
    root_folder_id: 'root-2',
    default_for_user: null,
    used_bytes: 0,
    quota_bytes: null,
    policies: {},
    caller_role: 'editor',
    created_at: '',
    updated_at: ''
  }
];

function me(role: string): Me {
  return {
    full: {
      user: { id: 'u1', username: 'alice', email: 'a@b.c', role, is_external: false },
      active: true,
      has_password: true,
      storage_used_bytes: 512,
      storage_quota_bytes: 1024,
      preferred_locale: null,
      created_at: '',
      updated_at: '',
      opaque_registered: false,
      opaque_migrated: false
    },
    force_password_change: false,
    ui_preferences: null,
    notify_on_share: true,
    can_edit_image: true,
    is_dpop_bound: false,
    is_upgradable: false
  };
}

function stubApi(user: Me) {
  const fn = vi.fn(async (input: RequestInfo | URL) => {
    const url = typeof input === 'string' ? input : input instanceof URL ? input.href : input.url;
    if (url === '/api/config') return new Response(JSON.stringify({ version: 't', initialized: true, features: {}, auth: {} }), { status: 200 });
    if (url === '/api/auth/me') return new Response(JSON.stringify(user), { status: 200 });
    if (url === '/api/drives') return new Response(JSON.stringify(drives), { status: 200 });
    throw new Error(`unexpected ${url}`);
  });
  vi.stubGlobal('fetch', fn);
  return fn;
}

async function renderShell(user: Me, initialEntry = '/files') {
  stubApi(user);
  render(
    <MemoryRouter initialEntries={[initialEntry]}>
      <Routes>
        <Route element={<DualRailShell />}>
          <Route path="/files" element={<div>workspace</div>} />
        </Route>
      </Routes>
    </MemoryRouter>
  );
  await bootstrap();
}

describe('DualRailShell', () => {
  beforeEach(() => {
    __resetI18n('zh');
    __resetSession();
    __resetDrives();
    localStorage.clear();
  });

  afterEach(() => vi.unstubAllGlobals());

  it('renders the Baidu dual rails in Chinese with categories, quick links and the quota meter', async () => {
    await renderShell(me('user'));
    expect(screen.getByRole('navigation', { name: '网盘' })).toBeInTheDocument();
    expect(screen.getByRole('complementary', { name: '全部文件' })).toBeInTheDocument();
    for (const label of ['图片', '文档', '视频', '音频', '其他', '企业共享空间', '我的分享', '收到的共享', '我的收藏', '最近使用', '回收站']) {
      expect(screen.getByText(label)).toBeInTheDocument();
    }
    const meter = screen.getByRole('progressbar', { name: '空间容量' });
    expect(meter).toHaveAttribute('aria-valuenow', '50');
    expect(await screen.findByText(/已用 512 B \/ 总容量 1\.0 KB/)).toBeInTheDocument();
    expect(await screen.findByText('设计部')).toBeInTheDocument();
    expect(screen.getByText('workspace')).toBeInTheDocument();
  });

  it('shows 管理 only to owner/admin', async () => {
    await renderShell(me('user'));
    expect(screen.queryByRole('link', { name: '管理' })).toBeNull();
  });

  it('shows 管理 to an admin', async () => {
    await renderShell(me('admin'));
    expect(await screen.findByRole('link', { name: '管理' })).toHaveAttribute('href', '/admin');
    expect(screen.getByRole('link', { name: '网盘' })).toHaveAttribute('href', '/files');
    expect(screen.getByRole('link', { name: '共享' })).toHaveAttribute('href', '/shared');
  });

  it('links category quick links to /files?cat= and activates only the matching category pill', async () => {
    await renderShell(me('user'), '/files?cat=image');
    await waitFor(() => expect(screen.getByRole('link', { name: '图片' })).toHaveAttribute('href', '/files?cat=image'));
    expect(screen.getByRole('link', { name: '视频' })).toHaveAttribute('href', '/files?cat=video');
    expect(screen.getByRole('link', { name: '图片' })).toHaveAttribute('aria-current', 'page');
    expect(screen.getByRole('link', { name: '全部文件' })).not.toHaveAttribute('aria-current', 'page');
    expect(screen.getByRole('link', { name: '视频' })).not.toHaveAttribute('aria-current', 'page');
    expect(document.querySelectorAll('.side__item--active')).toHaveLength(1);
  });
});
