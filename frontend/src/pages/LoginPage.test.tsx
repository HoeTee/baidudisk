import { act, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { ApiError } from '../api/client';
import type { Me, ServerConfig } from '../api/types';
import { __resetI18n } from '../i18n';
import { __resetSession, bootstrap } from '../state/session';
import { LoginPage } from './LoginPage';

const auth = vi.hoisted(() => ({
  getConfig: vi.fn(),
  getMe: vi.fn(),
  login: vi.fn(),
  refresh: vi.fn(),
  setup: vi.fn()
}));

vi.mock('../api/auth', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../api/auth')>();
  return {
    ...actual,
    getConfig: auth.getConfig,
    getMe: auth.getMe,
    login: auth.login,
    refresh: auth.refresh,
    setup: auth.setup
  };
});

function config(initialized: boolean): ServerConfig {
  return {
    version: 'test',
    initialized,
    features: { web_transfers: 'resumable-v1' },
    auth: {
      min_password_length: 8,
      opaque_mode: 'off',
      registration: { enabled: false },
      password: { enabled: true },
      magic_link: { enabled: false },
      oidc: { enabled: false, providers: [] }
    }
  };
}

const me: Me = { id: 'u1', username: 'alice', email: 'alice@example.com', role: 'owner', is_external: false };

function Probe() {
  const location = useLocation();
  return <output data-testid="probe">{location.pathname}</output>;
}

async function renderLogin(initialized: boolean) {
  auth.getConfig.mockResolvedValue({ data: config(initialized) });
  auth.getMe.mockRejectedValue(new ApiError(401, 'unauthenticated', '/auth/me', 'Sign in'));
  auth.refresh.mockRejectedValue(new ApiError(401, 'unauthenticated', '/auth/refresh', 'Sign in'));
  render(
    <MemoryRouter initialEntries={['/login']}>
      <Probe />
      <Routes>
        <Route path="/login" element={<LoginPage />} />
        <Route path="/files" element={<div>files</div>} />
      </Routes>
    </MemoryRouter>
  );
  await act(async () => {
    await bootstrap();
  });
}

/** Sign in from `entry` and report where the router landed. */
async function signInAt(entry: string) {
  auth.login.mockResolvedValue({ data: { user: me, access_token: '', refresh_token: '', token_type: 'Bearer', expires_in: 900, force_password_change: false } });
  auth.getConfig.mockResolvedValue({ data: config(true) });
  auth.getMe.mockRejectedValue(new ApiError(401, 'unauthenticated', '/auth/me', 'Sign in'));
  auth.refresh.mockRejectedValue(new ApiError(401, 'unauthenticated', '/auth/refresh', 'Sign in'));
  render(
    <MemoryRouter initialEntries={[entry]}>
      <Probe />
      <Routes>
        <Route path="/login" element={<LoginPage />} />
        <Route path="/files" element={<div>files</div>} />
        <Route path="/s/:token" element={<div>share</div>} />
      </Routes>
    </MemoryRouter>
  );
  await act(async () => {
    await bootstrap();
  });
  fireEvent.change(await screen.findByTestId('login-username-input'), { target: { value: 'alice' } });
  fireEvent.change(screen.getByTestId('login-password-input'), { target: { value: 'pw' } });
  fireEvent.click(screen.getByTestId('login-submit-btn'));
  await waitFor(() => expect(screen.getByTestId('probe').textContent).not.toBe('/login'));
  return screen.getByTestId('probe').textContent;
}

describe('LoginPage', () => {
  beforeEach(() => {
    __resetI18n('zh');
    __resetSession();
    localStorage.clear();
    vi.clearAllMocks();
  });

  it('renders the login form with the mandatory data-testids once initialized', async () => {
    await renderLogin(true);
    const username = await screen.findByTestId('login-username-input');
    expect(username.tagName).toBe('INPUT');
    expect(screen.getByTestId('login-password-input')).toHaveAttribute('type', 'password');
    expect(screen.getByTestId('login-submit-btn').tagName).toBe('BUTTON');
    expect(screen.queryByTestId('login-email-input')).toBeNull();
    expect(screen.getByTestId('login-submit-btn')).toHaveTextContent('登录');
  });

  it('renders the setup form when config.initialized === false, then switches to login after setup', async () => {
    auth.setup.mockResolvedValue({ data: me });
    await renderLogin(false);
    expect(await screen.findByTestId('login-email-input')).toBeTruthy();
    expect(screen.getByTestId('login-submit-btn')).toHaveTextContent('创建并初始化');

    fireEvent.change(screen.getByTestId('login-username-input'), { target: { value: 'admin' } });
    fireEvent.change(screen.getByTestId('login-email-input'), { target: { value: 'admin@example.com' } });
    fireEvent.change(screen.getByTestId('login-password-input'), { target: { value: 'secret123' } });
    fireEvent.change(screen.getByTestId('login-confirm-input'), { target: { value: 'secret123' } });
    fireEvent.submit(screen.getByTestId('login-submit-btn').closest('form')!);

    await waitFor(() => expect(auth.setup).toHaveBeenCalledWith({ username: 'admin', email: 'admin@example.com', password: 'secret123' }));
    // After setup the config is reloaded; tests/compat then sees the login form.
    auth.getConfig.mockResolvedValue({ data: config(true) });
    await waitFor(() => expect(screen.queryByTestId('login-email-input')).toBeNull());
    expect(screen.getByText('初始化完成，请使用新账号登录')).toBeInTheDocument();
  });

  it('validates before calling the API', async () => {
    await renderLogin(true);
    await screen.findByTestId('login-username-input');
    fireEvent.click(screen.getByTestId('login-submit-btn'));
    expect(await screen.findByText('请输入用户名')).toBeInTheDocument();
    expect(auth.login).not.toHaveBeenCalled();
  });

  it('logs in with username + password and navigates to /files', async () => {
    auth.login.mockResolvedValue({ data: { user: me, access_token: '', refresh_token: '', token_type: 'Bearer', expires_in: 900, force_password_change: false } });
    await renderLogin(true);
    fireEvent.change(await screen.findByTestId('login-username-input'), { target: { value: 'alice' } });
    fireEvent.change(screen.getByTestId('login-password-input'), { target: { value: 'pw' } });
    fireEvent.click(screen.getByTestId('login-submit-btn'));
    await waitFor(() => expect(screen.getByTestId('probe')).toHaveTextContent('/files'));
    expect(auth.login).toHaveBeenCalledWith({ username: 'alice', password: 'pw' });
  });

  // Regression pin: an anonymous visitor who clicks "save to my drive" on a
  // public share is sent to `/login?next=/s/<token>` and must land back on
  // that share after signing in; a `next` that could leave the site is ignored.
  it('returns to a safe relative ?next= after signing in', async () => {
    expect(await signInAt('/login?next=%2Fs%2Ftok1')).toBe('/s/tok1');
  });

  it('falls back to /files when ?next= could leave the site', async () => {
    expect(await signInAt('/login?next=%2F%2Fevil.example%2F')).toBe('/files');
  });

  it('shows the server rejection inline instead of navigating', async () => {
    auth.login.mockRejectedValue(new ApiError(401, 'invalid_credentials', '/auth/login', 'Invalid username or password'));
    await renderLogin(true);
    fireEvent.change(await screen.findByTestId('login-username-input'), { target: { value: 'alice' } });
    fireEvent.change(screen.getByTestId('login-password-input'), { target: { value: 'bad' } });
    fireEvent.click(screen.getByTestId('login-submit-btn'));
    expect(await screen.findByText('用户名或密码错误')).toBeInTheDocument();
    expect(screen.getByTestId('probe')).toHaveTextContent('/login');
  });

  it('switches language instantly from the top-right switcher', async () => {
    await renderLogin(true);
    await screen.findByTestId('login-submit-btn');
    fireEvent.click(screen.getByRole('radio', { name: 'English' }));
    expect(screen.getByTestId('login-submit-btn')).toHaveTextContent('Sign in');
    expect(document.documentElement.lang).toBe('en');
    expect(localStorage.getItem('oxi-locale')).toBe('en');
  });
});
