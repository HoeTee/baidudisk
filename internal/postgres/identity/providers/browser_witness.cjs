const assert = require('node:assert/strict');
const path = require('node:path');
const { chromium } = require(process.env.OXI_PROVIDER_PLAYWRIGHT);

const origin = process.env.OXI_FIXTURE_ORIGIN;
const disabledOrigin = process.env.OXI_FIXTURE_DISABLED;
const idp = process.env.OXI_FIXTURE_IDP;
const log = [];
const at = (url, path) => url.origin === origin && url.pathname === path;
const endpoint = (page, path, method) => page.waitForResponse(r => at(new URL(r.url()), path) && r.request().method() === method, { timeout: 15000 });

async function main() {
  const contexts = [];
  const launch = {
    executablePath: process.env.OXI_PROVIDER_EDGE,
    headless: true,
    args: ['--no-proxy-server', '--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1'],
  };
  async function page() {
    const root = path.join(process.env.OXI_FIXTURE_BROWSER_ROOT, String(contexts.length));
    const context = await chromium.launchPersistentContext(root, { ...launch, locale: 'en-US', serviceWorkers: 'block' });
    contexts.push(context);
    await context.route('**/*', route => {
      const url = new URL(route.request().url());
      return [origin, disabledOrigin, idp].includes(url.origin) ? route.continue() : route.abort();
    });
    const page = context.pages()[0] ?? await context.newPage();
    page.setDefaultTimeout(15000);
    return page;
  }
  async function profile(page) {
    return page.evaluate(async () => {
      const response = await fetch('/api/auth/me', { credentials: 'same-origin' });
      return { status: response.status, profile: response.ok ? await response.json() : null };
    });
  }
  try {
    const oidc = await page();
    log.push('stock OIDC sign-in');
    await oidc.goto(origin + '/login');
    const exchange = endpoint(oidc, '/api/auth/oidc/exchange', 'POST');
    await oidc.getByTestId('login-oidc-btn').click();
    assert.equal((await exchange).status(), 200);
    const signedIn = await profile(oidc);
    assert.equal(signedIn.status, 200);
    assert.equal(signedIn.profile.full.user.federation_kind, 'oidc');
    const scopes = signedIn.profile.browser_scopes;
    assert(scopes.includes('files:rw') && !scopes.includes('admin:rw'));
    const jar = await oidc.context().cookies();
    const access = jar.find(c => c.name === 'oxicloud_session');
    const refresh = jar.find(c => c.name === 'oxicloud_refresh');
    assert(access?.httpOnly && access.sameSite === 'Strict' && access.path === '/');
    assert(refresh?.httpOnly && refresh.sameSite === 'Strict' && refresh.path === '/api/auth');

    const owner = await page();
    log.push('stock admin provider settings');
    await owner.goto(origin + '/login');
    await owner.getByTestId('login-username-input').fill('fixture-owner');
    await owner.getByTestId('login-password-input').fill(process.env.OXI_FIXTURE_OWNER_PASSWORD);
    const login = endpoint(owner, '/api/auth/login', 'POST');
    await owner.getByTestId('login-submit-btn').click();
    assert.equal((await login).status(), 200);
    log.push('owner password login accepted');
    await owner.waitForURL(u => !at(u, '/login'));
    await owner.route(origin + '/api/config', async route => {
      const response = await route.fetch();
      const config = await response.json();
      delete config.features.web_transfers;
      await route.fulfill({ response, json: config });
    });
    const settingsPromise = endpoint(owner, '/api/admin/settings/oidc', 'GET');
    log.push('owner incoming admin navigation');
    await owner.goto(origin + '/admin/oidc');
    assert.equal((await settingsPromise).status(), 200);
    log.push('settings request accepted');
    const enabled = owner.getByTestId('admin-oidc-enabled-checkbox');
    await enabled.waitFor();
    log.push('settings controls visible');
    assert(await enabled.isChecked());
    assert.equal(await owner.getByTestId('admin-oidc-client-secret-input').inputValue(), '');
    const validate = endpoint(owner, '/api/admin/settings/oidc/test', 'POST');
    await owner.getByTestId('admin-oidc-discover-btn').click();
    const discovery = await validate;
    log.push('settings discovery responded');
    assert.equal(discovery.status(), 200);
    assert.equal((await discovery.json()).success, true);

    const mail = await page();
    log.push('stock magic-link send and mailbox confirmation');
    await mail.goto(origin + '/login');
    await mail.getByTestId('login-username-input').fill('unknown@example.invalid');
    const send = endpoint(mail, '/api/auth/magic-link/send', 'POST');
    await mail.getByTestId('login-submit-btn').click();
    assert.equal((await send).status(), 200);
    await mail.goto(process.env.OXI_FIXTURE_MAIL_LINK);
    await mail.getByRole('button', { name: 'Continue signing in' }).click();
    await mail.waitForURL(u => at(u, '/files'));
    assert.equal((await profile(mail)).profile.full.user.username, 'fixture-member');

    log.push('stock login with providers off');
    const disabled = await page();
    await disabled.goto(disabledOrigin + '/login');
    const submit = disabled.getByTestId('login-submit-btn');
    await submit.waitFor();
    assert.equal(await disabled.getByTestId('login-oidc-btn').count(), 0);
    assert(!/send.*sign-in.*link/i.test((await submit.textContent()).trim()));

    process.stdout.write('Edge stock login, OIDC exchange, admin settings and discovery with admin-only config projection, magic-link send, mailbox redemption and disabled controls passed.');
  } finally {
    await Promise.all(contexts.map(context => context.close()));
  }
}

main().catch(error => {
  process.stderr.write('Browser witness failed during: ' + log.join(', ') + ' (' + error.name + ')');
  process.exitCode = 1;
});
