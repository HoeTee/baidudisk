import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom';
import type { ReactNode } from 'react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { ApiError } from '../api/client';
import { __resetI18n } from '../i18n';
import { __resetSession } from '../state/session';
import { __resetTransfers, closeTransferDrawer, getTransfers, openTransferDrawer, recordDownload, updateDownload } from '../state/transfers';
import { cancelTransfer, getUploads } from '../state/uploads';
import { PrimaryRail } from '../shell/PrimaryRail';
import { TARGET, hangingTransport, startHangingUpload, stubUploadApi } from '../test/transferStubs';
import { TransferDrawer } from './TransferDrawer';
import { TransferStrip } from './TransferStrip';

function Where() {
  const location = useLocation();
  return <output data-testid="where">{location.pathname + location.search}</output>;
}

/** The drawer and the rail live beside the route tree inside the shell, exactly as DualRailShell mounts them. */
function renderShell(...chrome: ReactNode[]) {
  render(
    <MemoryRouter initialEntries={['/files']}>
      <Where />
      <Routes>
        <Route path="/files" element={<div>workspace</div>} />
        <Route path="/files/:folderId" element={<div>folder workspace</div>} />
      </Routes>
      {chrome}
    </MemoryRouter>
  );
}

const drawer = () => screen.getByTestId('transfer-drawer');
const noDrawer = () => expect(screen.queryByTestId('transfer-drawer')).toBeNull();

describe('TransferDrawer', () => {
  let anchorClick: ReturnType<typeof vi.spyOn>;

  beforeEach(() => {
    __resetI18n('zh');
    __resetSession();
    __resetTransfers();
    stubUploadApi();
    localStorage.clear();
    anchorClick = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => undefined);
  });

  afterEach(() => {
    vi.useRealTimers();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it('opens from the rail button with the three Baidu tabs in Chinese, marks the rail active, and closes on toggle', async () => {
    renderShell(<PrimaryRail />, <TransferDrawer />);
    noDrawer();

    fireEvent.click(screen.getByTestId('rail-transfers-btn'));
    expect(await screen.findByTestId('transfer-drawer')).toBeInTheDocument();
    expect(within(drawer()).getByRole('heading', { name: '传输列表' })).toBeInTheDocument();
    expect(within(drawer()).getByRole('tab', { name: /^正在上传/ })).toHaveAttribute('aria-selected', 'true');
    expect(within(drawer()).getByRole('tab', { name: /^下载记录/ })).toHaveAttribute('aria-selected', 'false');
    expect(within(drawer()).getByRole('tab', { name: /^传输完成/ })).toHaveAttribute('aria-selected', 'false');
    expect(within(drawer()).getByText('没有正在进行的上传')).toBeInTheDocument();
    expect(screen.getByTestId('rail-transfers-btn')).toHaveClass('rail__item--active');
    expect(screen.getByTestId('rail-transfers-btn')).toHaveAttribute('aria-pressed', 'true');

    fireEvent.click(within(drawer()).getByRole('tab', { name: /^传输完成/ }));
    expect(await within(drawer()).findByText('暂无完成的传输')).toBeInTheDocument();
    fireEvent.click(within(drawer()).getByRole('tab', { name: /^下载记录/ }));
    expect(await within(drawer()).findByText('暂无下载记录')).toBeInTheDocument();

    fireEvent.click(within(drawer()).getByTestId('transfer-drawer-close'));
    await waitFor(noDrawer);
    expect(screen.getByTestId('rail-transfers-btn')).not.toHaveClass('rail__item--active');
  });

  it('pauses, resumes and cancels an in-flight upload from its row', async () => {
    const hanging = hangingTransport();
    await startHangingUpload(hanging.transport, '季度报告.pdf');
    act(() => openTransferDrawer());
    renderShell(<TransferDrawer />);

    const row = screen.getByTestId('transfer-row');
    expect(row).toHaveTextContent('季度报告.pdf');
    expect(within(row).getByText('0 B / 5.0 B')).toBeInTheDocument();
    expect(within(row).getByRole('progressbar', { name: '季度报告.pdf' })).toBeInTheDocument();

    fireEvent.click(within(row).getByTestId('transfer-pause-btn'));
    await waitFor(() => expect(screen.getByText('已暂停')).toBeInTheDocument());
    expect(screen.queryByTestId('transfer-pause-btn')).toBeNull();

    fireEvent.click(screen.getByTestId('transfer-resume-btn'));
    await waitFor(() => expect(screen.getByTestId('transfer-pause-btn')).toBeInTheDocument());
    expect(screen.queryByText('已暂停')).toBeNull();

    fireEvent.click(screen.getByTestId('transfer-cancel-btn'));
    await waitFor(() => expect(screen.queryByTestId('transfer-row')).toBeNull());
    expect(getUploads().transfers).toEqual([]);
  });

  it('shows the live transfer speed while bytes are in flight', async () => {
    let clock = 1_000_000;
    vi.spyOn(Date, 'now').mockImplementation(() => clock);
    const hanging = hangingTransport();
    await startHangingUpload(hanging.transport);
    act(() => openTransferDrawer());
    renderShell(<TransferDrawer />);
    await screen.findByTestId('transfer-row');

    hanging.progress(0.2);
    clock += 1000;
    hanging.progress(0.6);
    expect(await screen.findByText('3.0 B/s')).toBeInTheDocument();
    expect(screen.getByText('0 B / 5.0 B')).toBeInTheDocument();
  });

  it('offers 重试 on a retryable failure and restarts the transfer', async () => {
    const hanging = hangingTransport();
    await startHangingUpload(hanging.transport);
    act(() => openTransferDrawer());
    renderShell(<TransferDrawer />);
    await screen.findByTestId('transfer-pause-btn');

    hanging.fail(new ApiError(500, 'server_error', `/parts/0`, 'boom'));
    expect(await screen.findByText('boom')).toBeInTheDocument();
    const retry = await screen.findByTestId('transfer-retry-btn');
    expect(retry).toHaveTextContent('重试');
    expect(screen.queryByTestId('transfer-pause-btn')).toBeNull();

    fireEvent.click(retry);
    await waitFor(() => expect(screen.getByTestId('transfer-pause-btn')).toBeInTheDocument());
    expect(screen.queryByTestId('transfer-retry-btn')).toBeNull();
  });

  it('locates the finished upload in its folder on the right drive and closes the drawer', async () => {
    const hanging = hangingTransport();
    const { run } = await startHangingUpload(hanging.transport);
    act(() => openTransferDrawer());
    renderShell(<TransferDrawer />);
    await screen.findByTestId('transfer-row');

    hanging.progress(1);
    hanging.ackPart();
    await run;
    fireEvent.click(await screen.findByRole('tab', { name: /^传输完成/ }));
    const row = await screen.findByTestId('transfer-completed-row');
    expect(within(row).getByText('a.txt')).toBeInTheDocument();
    expect(within(row).getByText('上传')).toBeInTheDocument();
    expect(within(row).getByText('5.0 B', { exact: false })).toBeInTheDocument();

    fireEvent.click(within(row).getByTestId('transfer-locate-btn'));
    expect(screen.getByTestId('where')).toHaveTextContent(`/files/${TARGET.folderId}?drive=${TARGET.driveId}`);
    expect(screen.getByText('folder workspace')).toBeInTheDocument();
    await waitFor(noDrawer);
  });

  it('lists a packing ZIP with a spinner, then offers a re-download once the archive is ready', async () => {
    const { key } = recordDownload({ kind: 'archive', name: '设计稿.zip', status: 'preparing' });
    act(() => openTransferDrawer('downloading'));
    renderShell(<TransferDrawer />);

    expect(await screen.findByText('打包中…')).toBeInTheDocument();
    expect(screen.queryByTestId('transfer-redownload-btn')).toBeNull();
    expect(document.querySelector('.tdrawer__spinner')).toBeInTheDocument();

    act(() => updateDownload(key, { status: 'done', archiveId: 'a1', downloadUrl: '/api/web/archives/a1/content', size: 2048 }));
    const again = await screen.findByTestId('transfer-redownload-btn');
    expect(screen.getByText('2.0 KB')).toBeInTheDocument();
    expect(screen.getByText('已完成')).toBeInTheDocument();
    fireEvent.click(again);
    expect(anchorClick).toHaveBeenCalledTimes(1);
    expect((anchorClick.mock.instances[0] as HTMLAnchorElement).getAttribute('href')).toBe('/api/web/archives/a1/content');
  });

  it('closes on Escape and on a backdrop click', async () => {
    act(() => openTransferDrawer());
    renderShell(<TransferDrawer />);
    await screen.findByTestId('transfer-drawer');

    fireEvent.keyDown(document, { key: 'Escape' });
    await waitFor(noDrawer);

    act(() => openTransferDrawer());
    fireEvent.pointerDown(await screen.findByTestId('transfer-drawer-backdrop'));
    await waitFor(noDrawer);
  });

  it('clears completed uploads and downloads with 清空记录', async () => {
    const hanging = hangingTransport();
    const { run } = await startHangingUpload(hanging.transport);
    act(() => recordDownload({ kind: 'file', name: 'alpha.txt', status: 'done', size: 5, downloadUrl: '/api/files/f1?original=true' }));
    act(() => openTransferDrawer('completed'));
    renderShell(<TransferDrawer />);
    await waitFor(() => expect(screen.getAllByTestId('transfer-completed-row')).toHaveLength(1));

    hanging.progress(1);
    hanging.ackPart();
    await run;
    await waitFor(() => expect(screen.getAllByTestId('transfer-completed-row')).toHaveLength(2));
    expect(screen.getByText('下载')).toBeInTheDocument();

    fireEvent.click(screen.getByTestId('clear-completed'));
    expect(await screen.findByText('暂无完成的传输')).toBeInTheDocument();
    expect(screen.queryByTestId('clear-completed')).toBeNull();
    expect(getTransfers().downloads).toEqual([]);
    expect(getUploads().transfers).toEqual([]);
  });

  it('counts active uploads + packing downloads on the PrimaryRail badge, live', async () => {
    renderShell(<PrimaryRail />);
    expect(screen.queryByTestId('rail-transfers-badge')).toBeNull();

    const packing = recordDownload({ kind: 'archive', name: 'x.zip', status: 'preparing' });
    expect(await screen.findByTestId('rail-transfers-badge')).toHaveTextContent('1');

    const hanging = hangingTransport();
    const { key } = await startHangingUpload(hanging.transport);
    await waitFor(() => expect(screen.getByTestId('rail-transfers-badge')).toHaveTextContent('2'));

    act(() => updateDownload(packing.key, { status: 'done', downloadUrl: '/api/web/archives/a1/content' }));
    expect(screen.getByTestId('rail-transfers-badge')).toHaveTextContent('1');

    await act(async () => {
      await cancelTransfer(key);
    });
    await waitFor(() => expect(screen.queryByTestId('rail-transfers-badge')).toBeNull());
  });

  it('hides the mini strip while open and hands pause / resume / cancel back to the strip when closed', async () => {
    const hanging = hangingTransport();
    await startHangingUpload(hanging.transport);
    renderShell(<TransferDrawer />, <TransferStrip />);

    expect(await screen.findByTestId('transfer-strip')).toBeInTheDocument();
    expect(screen.getAllByTestId('transfer-pause-btn')).toHaveLength(1);
    noDrawer();

    fireEvent.click(screen.getByTestId('transfer-strip-expand'));
    await screen.findByTestId('transfer-drawer');
    await waitFor(() => expect(screen.queryByTestId('transfer-strip')).toBeNull());
    expect(screen.getAllByTestId('transfer-pause-btn')).toHaveLength(1);

    act(() => closeTransferDrawer());
    await waitFor(() => expect(screen.getAllByTestId('transfer-pause-btn')).toHaveLength(1));
    await waitFor(() => expect(screen.getByTestId('transfer-strip')).toBeInTheDocument());
    await waitFor(noDrawer);
  });

  it('lingers a finished upload in the strip for a moment, then keeps it only in the drawer history', async () => {
    // RTL's async queries drain microtasks through setTimeout, so under the faked clock this test polls with vi.waitFor and sync queries.
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] });
    let clock = Date.now();
    vi.spyOn(Date, 'now').mockImplementation(() => clock);
    const hanging = hangingTransport();
    const { run } = await startHangingUpload(hanging.transport);
    renderShell(<TransferDrawer />, <TransferStrip />);
    expect(screen.getByTestId('transfer-strip')).toBeInTheDocument();

    hanging.progress(1);
    hanging.ackPart();
    await run;
    await vi.waitFor(() => expect(screen.getByText('已完成')).toBeInTheDocument());

    clock += 4000;
    act(() => vi.advanceTimersByTime(4000));
    vi.useRealTimers();
    await waitFor(() => expect(screen.queryByTestId('transfer-strip')).toBeNull());

    act(() => openTransferDrawer('completed'));
    expect(await screen.findByTestId('transfer-completed-row')).toBeInTheDocument();
    expect(getUploads().transfers).toHaveLength(1);
  }, 10_000);
});
