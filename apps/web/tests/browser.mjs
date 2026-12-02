import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { createHash, randomBytes } from 'node:crypto';
import { mkdtemp, mkdir, rename, rm, symlink, writeFile } from 'node:fs/promises';
import { createServer as createHTTPServer, get } from 'node:http';
import { createServer } from 'node:net';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import { pathToFileURL } from 'node:url';
import { once } from 'node:events';
import { setTimeout as sleep } from 'node:timers/promises';

const executable = process.argv[2];
if (!executable) throw new Error('Usage: node tests/browser.mjs /path/to/built/games');
const playwright = process.env.PLAYWRIGHT_MODULE;
const { chromium } = await import(playwright ? pathToFileURL(resolve(playwright)).href : 'playwright');
const temp = await mkdtemp(join(tmpdir(), 'games-browser-'));
const library = join(temp, 'library');
let browser;
let server;
try {
  await mkdir(library);
  const imports = join(temp, 'imports');
  await mkdir(imports);
  const accounts = join(temp, 'accounts');
  await mkdir(accounts, { mode: 0o700 });
  const admin = 'browser-admin';
  const regular = 'browser-reader';
  const adminPassword = randomBytes(24).toString('hex');
  const regularPassword = randomBytes(24).toString('hex');
  const listener = createServer().listen(0, '127.0.0.1');
  await once(listener, 'listening');
  const { port } = listener.address();
  await new Promise((done, reject) => listener.close((error) => error ? reject(error) : done()));
  const base = `http://127.0.0.1:${port}`;
  server = spawn(resolve(executable), ['-listen', `127.0.0.1:${port}`, '-library', library], {
    stdio: 'inherit', env: { ...process.env, GAMES_UPLOAD_DIR: imports, GAMES_AUTH_DIR: accounts, GAMES_ALLOWED_HOST: '', GAMES_DISABLE_COVERS: '1',
      GAMES_IGDB_CLIENT_ID: 'fixture-environment-client', GAMES_IGDB_CLIENT_SECRET: 'fixture-environment-secret' },
  });
  let spawnError;
  server.on('error', (error) => { spawnError = error; });
  let ready = false;
  for (let i = 0; i < 40; i++) {
    if (spawnError) throw spawnError;
    if (server.exitCode !== null) throw new Error(`Server exited ${server.exitCode}`);
    if (await fetch(`${base}/healthz`, { signal: AbortSignal.timeout(500) }).then((response) => response.ok, () => false)) { ready = true; break; }
    await sleep(125);
  }
  assert(ready, 'server never became ready');

  browser = await chromium.launch({ ...(process.env.CHROME_BIN ? { executablePath: process.env.CHROME_BIN } : {}), chromiumSandbox: true });
  const page = await browser.newPage({ viewport: { width: 1280, height: 720 } });
  page.setDefaultTimeout(8000);
  const errors = [];
  page.on('pageerror', (error) => errors.push(error.message));
  const adminReads = new Map();
  page.on('request', (request) => {
    const path = new URL(request.url()).pathname;
    if (request.method() === 'GET' && /^\/api\/v1\/(library|version|imports|accounts)$/.test(path)) {
      adminReads.set(path, request);
    }
  });
  const assertSignedOut = async (target) => {
    await target.getByRole('heading', { name: 'Sign in' }).waitFor({ timeout: 2500 });
    assert.deepEqual(await target.getByRole('heading', { level: 1 }).allTextContents(), ['Sign in']);
    assert.equal(await target.getByRole('navigation').count(), 0);
    assert.equal(await target.getByRole('searchbox').count(), 0);
    assert.equal(await target.getByRole('heading', { name: 'IGDB', exact: true }).count(), 0);
  };
  const authHeaders = { 'X-Games-Request': '1' };
  const bindingHeaders = async (target) => {
    const response = await target.request.get(`${base}/api/v1/auth/session`);
    assert.equal(response.status(), 200);
    const {sessionId} = await response.json();
    assert.match(sessionId, /^[A-Za-z0-9_-]{43}$/);
    return { ...authHeaders, 'X-Games-Session': sessionId };
  };
  const submitLogin = async (target, username, password) => {
    const form = target.locator('#login-form');
    await form.getByLabel('Username', { exact: true }).fill(username);
    await form.getByLabel('Password', { exact: true }).fill(password);
    const reply = target.waitForResponse((response) => response.url().endsWith('/api/v1/auth/login'));
    await target.getByRole('button', { name: 'Sign in' }).click();
    return (await reply).status();
  };

  const setup = await browser.newPage({ viewport: { width: 320, height: 720 }, hasTouch: true });
  setup.setDefaultTimeout(8000);
  setup.on('pageerror', (error) => errors.push(error.message));
  try {
    await setup.goto(`${base}/#settings`);
    await setup.getByRole('heading', { name: 'Create your first account' }).waitFor({ timeout: 2500 });
    await setup.getByText(/first account.*default administrator/i).waitFor();
    assert.equal(await setup.getByRole('navigation').count(), 0);
    assert.equal((await setup.request.get(`${base}/api/v1/settings/igdb`)).status(), 401);
    const form = setup.locator('#setup-form');
    await form.getByLabel('Username', { exact: true }).fill(admin.toUpperCase());
    await form.getByLabel('Password', { exact: true }).fill(adminPassword);
    await form.getByLabel('Confirm password').fill('different synthetic password');
    await setup.getByRole('button', { name: 'Create administrator account' }).click();
    await setup.getByText('Passwords do not match.').waitFor();
    assert.deepEqual(await setup.request.get(`${base}/api/v1/auth/setup`).then((response) => response.json()), { required: true });
    await form.getByLabel('Confirm password').fill(adminPassword);
    await setup.getByRole('button', { name: 'Create administrator account' }).click();
    await assertSignedOut(setup);
    await setup.getByText('Administrator account created. Sign in to continue.').waitFor();
    assert.equal(await setup.locator('#login-username').inputValue(), admin);
    assert.equal(await setup.locator('#setup-password').inputValue(), '');
    assert.equal(await submitLogin(setup, admin, adminPassword), 200);
    await setup.getByRole('list', { name: 'Accounts' }).getByText(admin, { exact: true }).waitFor();
    const igdb = setup.getByRole('region', { name: 'IGDB', exact: true });
    const connection = igdb.locator('#igdb-status');
    const refresh = igdb.getByRole('button', { name: 'Refresh IGDB status', exact: true });
    const save = igdb.getByRole('button', { name: 'Save', exact: true });
    assert.equal(await refresh.textContent(), '', 'Refresh is an icon, not a text button');
    const statusBox = await connection.boundingBox();
    const refreshBox = await refresh.boundingBox();
    assert(refreshBox.x >= statusBox.x + statusBox.width && refreshBox.height >= 44 && refreshBox.width >= 44);
    await igdb.getByText('Connected', { exact: true }).waitFor();
    await setup.setViewportSize({ width: 1280, height: 800 });
    const idBox = await igdb.getByLabel('Client ID').boundingBox();
    const secretBox = await igdb.getByLabel('Client Secret').boundingBox();
    const saveBox = await save.boundingBox();
    assert(idBox.x < secretBox.x && secretBox.x < saveBox.x && idBox.y === secretBox.y && secretBox.y === saveBox.y);
    await setup.setViewportSize({ width: 320, height: 720 });
    const twitchConsole = igdb.getByRole('link', { name: 'Twitch Dev Console', exact: true });
    assert(await twitchConsole.isVisible(), 'IGDB setup should link to the Twitch Dev Console');
    assert.equal(await twitchConsole.getAttribute('href'), 'https://dev.twitch.tv/console/apps');
    assert.equal(await twitchConsole.getAttribute('target'), '_blank');
    assert.match(await twitchConsole.getAttribute('rel'), /\bnoopener\b/);
    assert.equal(await igdb.getByLabel('Client ID').inputValue(), '');
    assert.equal(await igdb.getByLabel('Client Secret').inputValue(), '');
    assert.equal(await igdb.getByLabel('Client Secret').getAttribute('type'), 'password');
    await igdb.getByRole('button', { name: 'Disconnect' }).waitFor();
    assert(!await igdb.textContent().then((text) => text.includes('fixture-environment')));
    const igdbHeaders = await bindingHeaders(setup);
    const igdbRead = await setup.request.get(`${base}/api/v1/settings/igdb`, { headers: igdbHeaders });
    assert.equal(igdbRead.status(), 200);
    assert.deepEqual(await igdbRead.json(), { configured: true, source: 'environment' });

    // Keep all Games reads and DELETE real. Only PUT uses a browser fixture so
    // success can be exercised without making external Twitch/IGDB calls.
    const clientId = igdb.getByLabel('Client ID');
    const clientSecret = igdb.getByLabel('Client Secret');
    const draft = { clientId: 'fixture-entered-client', clientSecret: 'fixture-entered-secret' };
    const writes = [];
    const putReplies = [400, 502, 503, 409, 200];
    await setup.route('**/api/v1/settings/igdb', async (route) => {
      const request = route.request();
      if (request.method() !== 'PUT') return route.continue();
      writes.push({ body: request.postDataJSON(), request: request.headers()['x-games-request'], binding: request.headers()['x-games-session'] });
      const status = putReplies.shift();
      await route.fulfill({ status, json: status === 200 ? { configured: true, source: 'saved' } : { error: draft.clientSecret } });
    });
    await clientId.fill(draft.clientId);
    await clientSecret.fill(draft.clientSecret);
    const dismiss = igdb.getByRole('button', { name: 'Dismiss IGDB message' });
    await save.click();
    await igdb.getByText('The IGDB credentials were rejected. Check the Client ID and Client Secret.', { exact: true }).waitFor();
    const closeBox = await dismiss.boundingBox();
    const messageBox = await igdb.locator('#igdb-notice').boundingBox();
    assert(closeBox.width >= 44 && closeBox.height >= 44 && closeBox.x >= messageBox.x + messageBox.width);
    assert(await setup.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
    await dismiss.focus();
    await setup.keyboard.press('Enter');
    await dismiss.waitFor({ state: 'hidden' });
    assert.equal(await setup.evaluate(() => document.activeElement.id), 'igdb-title');
    const refreshed = setup.waitForResponse((response) => response.request().method() === 'GET' && response.url().endsWith('/api/v1/settings/igdb'));
    await refresh.focus();
    await setup.keyboard.press('Enter');
    assert.equal((await refreshed).status(), 200);
    assert.equal(await dismiss.count(), 0);
    assert.equal(await clientSecret.inputValue(), draft.clientSecret);

    await save.click();
    await igdb.getByText('IGDB is unavailable. Try again later.', { exact: true }).waitFor();
    await dismiss.tap();
    await dismiss.waitFor({ state: 'hidden' });
    await save.click();
    await igdb.getByText('IGDB settings storage is unavailable. Refresh IGDB status before trying again.', { exact: true }).waitFor();
    assert.equal(await clientSecret.isEnabled(), false);
    await refresh.click();
    await save.click();
    await igdb.getByText('The IGDB connection changed in another session. Refresh IGDB status before trying again.', { exact: true }).waitFor();
    assert.equal(await clientSecret.isEnabled(), false);
    assert.equal(await clientSecret.inputValue(), '');
    await refresh.click();
    await clientId.fill(draft.clientId);
    await clientSecret.fill(draft.clientSecret);
    await save.focus();
    await setup.keyboard.press('Enter');
    await setup.waitForFunction(() => document.querySelector('#igdb-client-secret').value === '');
    assert.equal(await connection.textContent(), 'Connected');
    assert.equal(await dismiss.isVisible(), false);
    assert.equal(await refresh.evaluate((button) => button === document.activeElement), true);
    assert.deepEqual(writes, Array.from({ length: 5 }, () => ({ body: draft, request: '1', binding: igdbHeaders['X-Games-Session'] })));
    assert.equal(await clientId.inputValue(), '');
    assert.equal(await clientSecret.inputValue(), '');
    assert(!await setup.evaluate(() => {
      return [JSON.stringify(localStorage), JSON.stringify(sessionStorage), document.cookie].some((value) => value.includes('fixture-entered-'));
    }));

    const disconnect = igdb.getByRole('button', { name: 'Disconnect' });
    const deletes = [];
    setup.on('request', (request) => { if (request.method() === 'DELETE' && request.url().endsWith('/api/v1/settings/igdb')) deletes.push(request); });
    setup.once('dialog', (dialog) => dialog.dismiss());
    await disconnect.click();
    assert.equal(deletes.length, 0);
    assert.equal(await disconnect.isVisible(), true);
    setup.once('dialog', (dialog) => dialog.accept());
    const deleted = setup.waitForResponse((response) => response.request().method() === 'DELETE' && response.url().endsWith('/api/v1/settings/igdb'));
    await disconnect.focus();
    await setup.keyboard.press('Enter');
    assert.equal((await deleted).status(), 200);
    await igdb.getByText('Not connected', { exact: true }).waitFor();
    await disconnect.waitFor({ state: 'hidden' });
    assert.equal(deletes.length, 1);
    assert.equal(await dismiss.isVisible(), false);
    assert.equal(await refresh.evaluate((button) => button === document.activeElement), true);
    await setup.getByRole('link', { name: 'Library' }).click();
    await setup.getByRole('link', { name: 'Settings' }).click();
    const connectionReadback = await setup.request.get(`${base}/api/v1/settings/igdb`, { headers: igdbHeaders });
    assert.equal(connectionReadback.status(), 200);
    assert.deepEqual(await connectionReadback.json(), { configured: false, source: 'none' });
    await save.waitFor();
    assert.equal(await dismiss.count(), 0);

    await clientId.fill(draft.clientId);
    await clientSecret.fill(draft.clientSecret);
    const logout = setup.waitForResponse((response) => response.url().endsWith('/api/v1/auth/logout'));
    await setup.getByRole('button', { name: 'Sign out' }).click();
    assert.equal((await logout).status(), 204);
    await assertSignedOut(setup);
    assert.equal(await setup.locator('#igdb-client-id').inputValue(), '');
    assert.equal(await setup.locator('#igdb-client-secret').inputValue(), '');
    console.log('Chromium PASS: admin IGDB status, masked credentials, save/errors, real disconnect, and sign-out cleanup.');
    await setup.reload();
    await assertSignedOut(setup);
    await setup.locator('#login-controls:enabled').waitFor();
    assert.equal(await setup.getByRole('button', { name: 'Create administrator account' }).count(), 0);
    console.log('Chromium PASS: the first-run form creates the only administrator and returns to normal sign-in.');
  } finally {
    await setup.close();
  }

  const profile = join(temp, 'remembered-login');
  for (const phase of ['login', 'reopen', 'signed-out']) {
    const context = await chromium.launchPersistentContext(profile, {
      ...(process.env.CHROME_BIN ? { executablePath: process.env.CHROME_BIN } : {}), chromiumSandbox: true,
    });
    try {
      const target = context.pages()[0];
      await target.goto(`${base}/#settings`);
      if (phase === 'login') {
        await target.locator('#login-controls:enabled').waitFor();
        assert.equal(await submitLogin(target, admin, adminPassword), 200);
      }
      if (phase === 'signed-out') {
        await assertSignedOut(target);
      } else {
        await target.getByRole('list', { name: 'Accounts' }).getByText(admin, { exact: true }).waitFor({ timeout: 4000 });
        if (phase === 'reopen') {
          const logout = target.waitForResponse((response) => response.url().endsWith('/api/v1/auth/logout'));
          await target.getByRole('button', { name: 'Sign out' }).click();
          assert.equal((await logout).status(), 204);
        }
      }
    } finally {
      await context.close();
    }
  }
  console.log('Chromium PASS: sign-in survives browser restart; explicit sign-out survives another restart.');

  // The first POST never reaches Games, so only the browser's pending intent
  // can stop a valid persistent cookie from restoring the private workspace.
  const persistent = (name) => chromium.launchPersistentContext(join(temp, name), {
    ...(process.env.CHROME_BIN ? { executablePath: process.env.CHROME_BIN } : {}), chromiumSandbox: true,
  });
  const logoutPath = '**/api/v1/auth/logout';
  const assertNoPrivateStartup = async (target, requests) => {
    await assertSignedOut(target);
    assert.deepEqual(requests, [], 'pending sign-out must not request private UI data');
    assert.equal(await target.evaluate(() => window.privateShellRevealed), false, 'startup revealed the private shell');
  };
  const watchPrivateStartup = async (target) => {
    const requests = [];
    target.on('request', (req) => {
      const path = new URL(req.url()).pathname;
      if (/^\/api\/v1\/(library|version|imports|accounts)$/.test(path)) requests.push(path);
    });
    await target.addInitScript(() => {
      window.privateShellRevealed = false;
      new MutationObserver((changes) => {
        if (changes.some(({target}) => target.id === 'private-shell' && !target.hidden)) window.privateShellRevealed = true;
      }).observe(document, { subtree: true, attributes: true, attributeFilter: ['hidden'] });
    });
    return requests;
  };
  const interruptSignOut = async (target) => {
    const interrupted = target.waitForEvent('requestfailed', { predicate: (req) => req.url().endsWith('/auth/logout') });
    await target.route(logoutPath, (route) => route.abort('internetdisconnected'), { times: 1 });
    await target.getByRole('button', { name: 'Sign out' }).click();
    await interrupted;
    await assertSignedOut(target);
    await target.getByText(/did not confirm sign-out/i).waitFor();
  };
  let logoutBinding;
  let context = await persistent('interrupted-signout');
  try {
    const target = context.pages()[0];
    await target.goto(`${base}/#library`);
    await target.locator('#login-controls:enabled').waitFor();
    assert.equal(await submitLogin(target, admin, adminPassword), 200);
    await target.getByRole('heading', { name: 'Library', exact: true }).waitFor();
    logoutBinding = (await bindingHeaders(target))['X-Games-Session'];
    await interruptSignOut(target);
    assert.equal((await bindingHeaders(target))['X-Games-Session'], logoutBinding, 'intercepted POST must leave the real server session active');
  } finally {
    await context.close();
  }
  context = await persistent('interrupted-signout');
  try {
    const target = context.pages()[0];
    const privateRequests = await watchPrivateStartup(target);
    await target.route(logoutPath, (route) => route.abort('internetdisconnected'), { times: 1 });
    await target.goto(`${base}/#library`);
    const retry = target.getByRole('button', { name: 'Retry sign-out' });
    const libraryHeading = target.getByRole('heading', { name: 'Library', exact: true });
    await retry.or(libraryHeading).waitFor({ timeout: 3500 });
    assert.equal(await libraryHeading.isVisible(), false, 'reopened browser exposed the library after interrupted sign-out');
    await assertNoPrivateStartup(target, privateRequests);
    assert.equal(await target.getByRole('button', { name: 'Sign in', exact: true }).isEnabled(), false);
    const logout = target.waitForResponse((response) => response.url().endsWith('/auth/logout'));
    await target.getByRole('button', { name: 'Retry sign-out' }).click();
    const response = await logout;
    assert.equal(await response.request().headerValue('x-games-session'), logoutBinding);
    assert.equal(response.status(), 204);
    await target.locator('#login-controls:enabled').waitFor();
    await assertNoPrivateStartup(target, privateRequests);
    assert.equal((await target.request.get(`${base}/api/v1/library`)).status(), 401);
  } finally {
    await context.close();
  }
  console.log('Chromium PASS: interrupted sign-out survives browser restart, keeps private data hidden and retries only the initiating session.');

  const peer = await browser.newPage();
  context = await persistent('signout-peer');
  try {
    const target = context.pages()[0];
    for (const tab of [target, peer]) {
      await tab.goto(`${base}/#library`);
      await tab.locator('#login-controls:enabled').waitFor();
      assert.equal(await submitLogin(tab, admin, adminPassword), 200);
      await tab.getByRole('heading', { name: 'Library', exact: true }).waitFor();
    }
    const initiating = await bindingHeaders(target);
    const distinct = await bindingHeaders(peer);
    assert.notEqual(distinct['X-Games-Session'], initiating['X-Games-Session']);
    await interruptSignOut(target);
    await context.close();
    context = await persistent('signout-peer');
    const reopened = context.pages()[0];
    // Finish a real startup read for the initiating cookie, but replace the
    // cookie before the client can act on that read. The bound POST must not
    // revoke or clear the distinct session now carried by the shared jar.
    const requests = await watchPrivateStartup(reopened);
    const peerCookies = await peer.context().cookies(`${base}/api/v1/auth/session`);
    assert.equal(peerCookies.length, 1);
    await reopened.route('**/api/v1/auth/session', async (route) => {
      const response = await route.fetch({ maxRedirects: 0 });
      assert.equal((await response.json()).sessionId, initiating['X-Games-Session']);
      await context.addCookies(peerCookies);
      await route.fulfill({ response });
    }, { times: 1 });
    const logout = reopened.waitForResponse((response) => response.url().endsWith('/auth/logout'));
    await reopened.goto(`${base}/#library`);
    const response = await logout;
    assert.equal(await response.request().headerValue('x-games-session'), initiating['X-Games-Session']);
    assert.equal(response.status(), 401);
    await reopened.getByText(/browser session changed/i).waitFor();
    await assertNoPrivateStartup(reopened, requests);
    assert.deepEqual(await bindingHeaders(reopened), distinct);
    await reopened.route(logoutPath, () => assert.fail('must not retry sign-out for a different active session'));
    await reopened.reload();
    await reopened.getByRole('heading', { name: 'Library', exact: true }).waitFor();
    assert.deepEqual(await bindingHeaders(peer), distinct);
  } finally {
    await peer.close();
    await context.close();
  }
  console.log('Chromium PASS: stale re-open sign-out cannot revoke a different active cookie or lock it on the next startup.');

  const noStorage = await browser.newPage();
  try {
    await noStorage.goto(`${base}/#library`);
    await noStorage.locator('#login-controls:enabled').waitFor();
    assert.equal(await submitLogin(noStorage, admin, adminPassword), 200);
    await noStorage.getByRole('heading', { name: 'Library', exact: true }).waitFor();
    const binding = await bindingHeaders(noStorage);
    await noStorage.evaluate(() => Object.defineProperty(window, 'localStorage', {
      get() { throw new DOMException('Blocked in this test', 'SecurityError'); },
    }));
    await interruptSignOut(noStorage);
    await noStorage.getByText(/could not save the request.*keep this tab open/i).waitFor();
    assert.deepEqual(await bindingHeaders(noStorage), binding);
    assert.equal(await noStorage.getByRole('button', { name: 'Sign in', exact: true }).isEnabled(), false);
    const logout = noStorage.waitForResponse((response) => response.url().endsWith('/auth/logout'));
    await noStorage.getByRole('button', { name: 'Retry sign-out' }).click();
    assert.equal((await logout).status(), 204);
    await noStorage.locator('#login-controls:enabled').waitFor();
    assert.equal((await noStorage.request.get(`${base}/api/v1/library`)).status(), 401);
  } finally {
    await noStorage.close();
  }
  console.log('Chromium PASS: unavailable browser storage never reports an unconfirmed sign-out as complete.');

  const expires = await browser.newPage();
  expires.on('pageerror', (error) => errors.push(error.message));
  try {
    const start = new Date('2030-01-01T00:00:00Z');
    await expires.clock.install({ time: start });
    await expires.route('**/api/v1/auth/session', (route) => route.fulfill({ status: 200, json: {
      username: 'expiry-reader', admin: false, canUpload: false, sessionId: 'e'.repeat(43), expiresAt: '2030-01-01T00:01:00Z',
    } }));
    await expires.route(/\/api\/v1\/library(?:\?include=nes)?$/, (route) => route.fulfill({ status: 200, json: {
      games: [{ id: 'expiry-game', title: 'Private expiry game', platform: 'gba' }],
    } }));
    await expires.route('**/api/v1/version', (route) => route.fulfill({ status: 200, json: { version: '0.1.0' } }));
    await expires.goto(base);
    await expires.getByText('Private expiry game', { exact: true }).waitFor({ timeout: 3000 });
    await expires.clock.fastForward('01:01');
    await assertSignedOut(expires);
    assert.equal(await expires.locator('#games li').count(), 0);
    console.log('Chromium PASS: expiry deadline clears the private workspace without user input.');
  } finally {
    await expires.close();
  }

  // Keep the replacement tab signed out so it can sign in explicitly, even
  // though both tabs will share the same cookie jar.
  const peerContext = await browser.newContext();
  const stale = await peerContext.newPage();
  const replacement = await peerContext.newPage();
  for (const target of [stale, replacement]) target.on('pageerror', (error) => errors.push(error.message));
  try {
    await replacement.route('**/api/v1/auth/session', (route) => route.fulfill({ status: 401 }), { times: 1 });
    await replacement.goto(`${base}/#settings`);
    await replacement.locator('#login-controls:enabled').waitFor();
    await stale.goto(`${base}/#settings`);
    assert.equal(await submitLogin(stale, admin, adminPassword), 200);
    await stale.getByRole('list', { name: 'Accounts' }).getByText(admin, { exact: true }).waitFor();
    const oldSession = await peerContext.request.get(`${base}/api/v1/auth/session`).then((r) => r.json());
    await stale.locator('#account-password').fill('unsaved-peer-password');
    assert.match(oldSession.sessionId, /^[A-Za-z0-9_-]{43}$/);
    // Deliver an older successful check only after the replacement check has
    // rejected the old workspace. The old reply must not restore the admin UI.
    const oldProbe = Promise.withResolvers();
    const releaseOldProbe = Promise.withResolvers();
    let pendingOldProbe;
    await stale.route('**/api/v1/auth/session', (route) => {
      pendingOldProbe = (async () => {
        try {
          const response = await route.fetch({ maxRedirects: 0, timeout: 8000 });
          oldProbe.resolve(response.status());
          await releaseOldProbe.promise;
          await route.fulfill({ response }).catch(() => {}); // the stale request may be aborted
        } catch (error) {
          oldProbe.reject(error);
        }
      })();
      return pendingOldProbe;
    }, { times: 1 });
    // Explicitly bind this test's replacement login to the active cookie. A
    // signed-out app tab must not borrow a peer workspace's binding on its own.
    await replacement.route('**/api/v1/auth/login', async (route) => {
      await route.continue({ headers: { ...route.request().headers(), 'x-games-session': oldSession.sessionId } });
    }, { times: 1 });
    try {
      await stale.evaluate(() => window.dispatchEvent(new Event('focus')));
      assert.equal(await Promise.race([oldProbe.promise, sleep(2500, 0)]), 200, 'expected a real successful foreground probe');
      assert.equal(await stale.locator('#private-shell').isVisible(), false);
      assert.equal(await submitLogin(replacement, admin, adminPassword), 200);
      await replacement.getByRole('list', { name: 'Accounts' }).getByText(admin, { exact: true }).waitFor();
      await assertSignedOut(stale);
    } finally {
      releaseOldProbe.resolve();
      await pendingOldProbe;
    }
    await assertSignedOut(stale);
    assert.equal(await stale.locator('#account-password').inputValue(), '');
    assert.equal(await stale.locator('#account-list li').count(), 0);

    // Use the replacement cookie with the old workspace binding. Both sessions
    // are admin here, so authorization alone cannot reject a late mutation.
    const currentSession = await peerContext.request.get(`${base}/api/v1/auth/session`).then((r) => r.json());
    assert.notEqual(currentSession.sessionId, oldSession.sessionId);
    const oldHeaders = { ...authHeaders, 'X-Games-Session': oldSession.sessionId };
    assert.equal((await peerContext.request.post(`${base}/api/v1/accounts`, {
      headers: oldHeaders, data: { username: 'late-stale-account', password: regularPassword, canUpload: false },
    })).status(), 401);
    assert.equal((await peerContext.request.post(`${base}/api/v1/auth/logout`, { headers: oldHeaders })).status(), 401);
    const currentHeaders = { 'X-Games-Session': currentSession.sessionId };
    const readback = await peerContext.request.get(`${base}/api/v1/accounts`, { headers: currentHeaders });
    assert.equal(readback.status(), 200);
    assert(!(await readback.json()).accounts.some(({username}) => username === 'late-stale-account'));
    console.log('Chromium PASS: same-cookie replacement clears the stale workspace despite an older successful probe and rejects bound late writes and logout.');
  } finally {
    await peerContext.close();
  }

  const initialRequests = [];
  const recordInitialRequest = (r) => { if (r.url().includes('/api/v1/')) initialRequests.push(new URL(r.url()).pathname); };
  page.on('request', recordInitialRequest);
  await page.goto(`${base}/#settings`);
  assert.equal(await page.title(), 'Games');
  await assertSignedOut(page);
  await page.locator('#login-controls:enabled').waitFor();
  page.off('request', recordInitialRequest);
  assert.deepEqual(initialRequests, ['/api/v1/auth/session', '/api/v1/auth/setup']);
  for (const path of ['library', 'version', 'imports', 'accounts']) {
    assert.equal((await fetch(`${base}/api/v1/${path}`)).status, 401);
  }
  await page.setViewportSize({ width: 320, height: 640 });
  assert.equal(await submitLogin(page, admin, 'wrong password'), 401);
  const wrongLogin = page.getByText('Incorrect username or password.', { exact: true });
  await wrongLogin.waitFor();
  await assertSignedOut(page);
  assert.equal(await page.locator('#login-password').inputValue(), '');
  const dismissLogin = page.getByRole('button', { name: 'Dismiss account message' });
  assert.equal(await dismissLogin.textContent(), '×');
  const [closeBox, messageBox] = await Promise.all([dismissLogin.boundingBox(), wrongLogin.boundingBox()]);
  assert(closeBox.x >= messageBox.x + messageBox.width && closeBox.width >= 44 && closeBox.height >= 44, 'dismiss must sit to the right with a 44px target');
  await dismissLogin.press('Enter');
  assert.equal(await wrongLogin.isVisible(), false);
  await page.setViewportSize({ width: 1280, height: 720 });
  assert.equal(await submitLogin(page, admin, adminPassword), 200);
  const adminHeaders = await bindingHeaders(page);
  await page.getByRole('heading', { name: 'Settings', exact: true }).waitFor();
  await page.getByRole('link', { name: 'Library' }).click();
  const favicon = await page.locator('link[rel="icon"]').getAttribute('href');
  const brand = await page.locator('.brand img').evaluate(async (img) => {
    await img.decode();
    return { src: img.getAttribute('src'), alt: img.alt, width: img.getBoundingClientRect().width };
  });
  assert.deepEqual(brand, { src: favicon, alt: '', width: 32 }, 'use the same decorative icon in the rail and tab');
  await page.getByText('Your library is empty.', { exact: false }).waitFor();
  assert.equal(await page.getByRole('listitem').count(), 0);

  await page.route('**/api/v1/library?include=nes', async (route) => {
    const response = await route.fetch();
    await route.fulfill({ response, headers: { ...response.headers(), 'X-Games-Covers': '1' } });
  });
  const coverFixtureID = createHash('sha256').update('A_Lantern.SFC').digest('hex');
  const missingCoverID = createHash('sha256').update('B Lantern.chd').digest('hex');
  const missingCoverResponse = page.waitForResponse((response) => response.url().endsWith(`/covers/${missingCoverID}`));
  const coverSession = (await bindingHeaders(page))['X-Games-Session'];
  const coverPNG = await page.evaluate(() => document.createElement('canvas').toDataURL('image/png').split(',')[1]);
  const coverBindings = [];
  await page.route('**/api/v1/covers/*', async (route) => {
    coverBindings.push(route.request().headers()['x-games-session']);
    if (!route.request().url().endsWith(`/${coverFixtureID}`)) return route.fulfill({ status: 404 });
    await route.fulfill({ contentType: 'image/png', body: Buffer.from(coverPNG, 'base64') });
  });

  for (const name of ['A_Lantern.SFC', 'B Lantern.chd', 'C & Clover.gba', '<em>Not markup<em>.gba', 'B Lantern.bin']) {
    await writeFile(join(library, name), 'not ROM bytes');
  }
  await symlink(join(library, 'A_Lantern.SFC'), join(library, 'Ignored Link.sfc'));
  await page.getByRole('button', { name: 'Refresh library' }).click();
  await page.getByText('4 games', { exact: true }).waitFor();
  assert.deepEqual(await page.getByRole('listitem').locator('strong').allTextContents(), ['<em>Not markup<em>', 'A Lantern', 'B Lantern', 'C & Clover']);
  assert.equal(await page.locator('#games em').count(), 0);
  const covered = page.getByRole('listitem').filter({ hasText: 'A Lantern' });
  const missing = page.getByRole('listitem').filter({ hasText: 'B Lantern' });
  await covered.locator('img').waitFor({ state: 'visible', timeout: 3000 });
  assert.equal(await covered.locator('img').evaluate(async (img) => { await img.decode(); return img.alt; }), '');
  assert(coverBindings.length && coverBindings.every(binding => binding === coverSession), 'every cover request is bound to the initiating workspace session');
  assert.equal((await missingCoverResponse).status(), 404);
  await missing.locator('.game-icon').waitFor({ state: 'visible' });
  await missing.locator('img').waitFor({ state: 'detached' });
  assert.equal(await missing.getByText('B Lantern', { exact: true }).count(), 1);
  await page.unroute('**/api/v1/library?include=nes');
  await page.unroute('**/api/v1/covers/*');
  console.log('Chromium PASS: the matching cover decodes next to its title and missing art retains the platform icon.');
  const games = await page.request.get(`${base}/api/v1/library`).then((response) => response.json());
  assert.equal(games.games.length, 4);
  assert(games.games.every((game) => Object.keys(game).sort().join(',') === 'id,platform,title'));
  assert.equal((await fetch(`${base}/A_Lantern.SFC`)).status, 404);

  await page.getByRole('searchbox').fill('lantern');
  await page.getByText('2 games of 4', { exact: true }).waitFor();
  await page.getByLabel('Platform', { exact: true }).selectOption('psx');
  await page.getByText('1 game of 4', { exact: true }).waitFor();
  assert.deepEqual(await page.getByRole('listitem').locator('strong').allTextContents(), ['B Lantern']);
  await page.getByLabel('Platform', { exact: true }).selectOption('gba');
  await page.getByText('No games match', { exact: false }).waitFor();
  await page.getByRole('searchbox').fill('');
  await page.getByLabel('Platform', { exact: true }).selectOption('');

  await page.setViewportSize({ width: 320, height: 640 });
  assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), 'unexpected mobile horizontal overflow');
  if (process.env.GAMES_SCREENSHOT) await page.screenshot({ path: process.env.GAMES_SCREENSHOT, fullPage: true });
  const settings = page.getByRole('link', { name: 'Settings' });
  await settings.focus();
  await page.keyboard.press('Enter');
  await page.getByRole('heading', { name: 'Current Version: 0.1.0' }).waitFor();
  assert.equal(await page.evaluate(() => document.activeElement.id), 'settings-title');
  const versionRequest = page.waitForResponse((response) => response.url().endsWith('/api/v1/version'));
  await page.getByRole('button', { name: 'Check for updates' }).click();
  assert((await versionRequest).ok());
  await page.getByText('Update checking is unavailable.', { exact: false }).waitFor();
  await page.getByRole('link', { name: 'Library' }).click();

  await rename(library, `${library}-offline`);
  const failedRequest = page.waitForResponse((response) => new URL(response.url()).pathname === '/api/v1/library');
  await page.getByRole('button', { name: 'Refresh library' }).click();
  assert.equal((await failedRequest).status(), 503);
  await page.getByText('Library unavailable.', { exact: false }).waitFor();
  assert.equal(await page.getByRole('listitem').count(), 0);
  await rename(`${library}-offline`, library);
  await page.getByRole('button', { name: 'Refresh library' }).click();
  await page.getByText('4 games', { exact: true }).waitFor();
  assert.deepEqual(errors, []);
  console.log('Chromium PASS: real empty → nonempty → unavailable → recovered API, search/filter, escaped titles, keyboard Settings, build version, and 320px layout.');

  const uploads = [];
  page.on('request', (r) => { if (r.method() === 'POST' && r.url().endsWith('/api/v1/imports')) uploads.push(r); });
  await page.getByRole('link', { name: 'Add games' }).click();
  await page.getByRole('heading', { name: 'Add games', exact: true }).waitFor();
  await page.getByRole('button', { name: 'Choose files' }).waitFor();
  const uploadFile = (name, data) => ({ name, mimeType: 'application/octet-stream', buffer: Buffer.from(data) });
  await page.locator('#upload-files').setInputFiles([
    uploadFile('Racer_A (Disc 1).chd', 'first disc'), uploadFile('Racer A (Disc 2).chd', 'unrelated disc'),
    uploadFile('Game_A.gba', 'version one'), uploadFile('Game A.gba', 'version two'),
  ]);
  await page.getByText('Game_A.gba', { exact: true }).waitFor();
  assert.equal(await page.getByText('Game A.gba', { exact: true }).count(), 1);
  assert.equal(await page.getByText('2 discs grouped', { exact: true }).count(), 0);
  assert.equal(await page.getByText('Missing or repeated disc number', { exact: true }).count(), 1);
  assert.equal(await page.getByLabel('Upload key', { exact: true }).count(), 0);
  assert.equal(await page.getByRole('button', { name: 'Upload 3 games', exact: true }).isEnabled(), true);
  await page.locator('#upload-files').setInputFiles(Array.from({ length: 33 }, (_, i) => uploadFile(`replacement-${i}.gba`, 'not uploaded')));
  await page.getByText('The previous selection was cleared. Choose at most 32 files per batch.', { exact: true }).waitFor();
  assert.equal(await page.locator('#upload-review').isVisible(), false, 'oversized replacement must clear the previous draft');
  assert.equal(await page.locator('#upload-rows > li').count(), 0);
  assert.equal(await page.locator('#upload-submit').isEnabled(), false);
  await page.getByRole('button', { name: 'Dismiss upload message' }).click();
  assert.equal(await page.locator('#upload-notice-text').isVisible(), false);
  const uploadFiles = [
    ['Island <&> (Disc 2).chd', 'second disc'], ['Island <&> (Disc 1).chd', 'first disc'],
    ['Pocket Draft.bin', 'unknown platform bytes'], ['Not selected.gba', 'excluded bytes'], [`${'x'.repeat(251)}.cue`, 'unsupported'],
  ].map(([name, data]) => uploadFile(name, data));
  await page.locator('#upload-files').setInputFiles(uploadFiles);
  await page.getByText('2 discs grouped', { exact: true }).waitFor();
  assert.deepEqual(await page.locator('#upload-rows > li').filter({ hasText: '2 discs grouped' }).getByText(/\.chd$/).allTextContents(), [
    'Island <&> (Disc 1).chd', 'Island <&> (Disc 2).chd',
  ]);
  await page.getByText('Needs platform', { exact: true }).waitFor();
  await page.getByText('Unsupported file type', { exact: true }).waitFor();

  assert.equal(uploads.length, 0, 'choosing files must not send them');
  await page.getByLabel('Platform for Pocket Draft').selectOption('gba');
  await page.getByRole('checkbox', { name: 'Include Not selected' }).uncheck();
  assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), 'unexpected review overflow');
  assert.equal(await page.getByText(uploadFiles[4].name, { exact: true }).count(), 1);
  if (process.env.GAMES_UPLOAD_SCREENSHOT) await page.screenshot({ path: process.env.GAMES_UPLOAD_SCREENSHOT, fullPage: true });
  await page.getByRole('button', { name: 'Upload 2 games' }).press('Enter');
  await page.getByRole('heading', { name: '2 games added' }).waitFor();
  assert.equal(uploads.length, 1);
  assert.equal(await uploads[0].headerValue('x-games-request'), '1');
  assert.equal(await uploads[0].headerValue('x-games-session'), adminHeaders['X-Games-Session']);
  assert.equal(await uploads[0].headerValue('authorization'), null);
  await page.getByRole('link', { name: 'View library' }).click();
  await page.getByText('6 games', { exact: true }).waitFor();
  assert.equal(await page.locator('#games li').filter({ hasText: 'Island <&>' }).count(), 1);
  assert.equal(await page.locator('#games li').filter({ hasText: 'Pocket Draft' }).count(), 1);
  assert.equal(await page.locator('#games li').filter({ hasText: 'Not selected' }).count(), 0);
  await page.reload();
  await page.getByText('6 games', { exact: true }).waitFor();
  assert.equal(await page.locator('#games li').filter({ hasText: 'Pocket Draft' }).count(), 1);
  assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), 'unexpected upload workflow overflow');
  await page.getByRole('link', { name: 'Add games' }).click();
  await page.getByRole('button', { name: 'Choose files' }).waitFor();
  const dropped = await page.evaluateHandle(() => {
    const payload = new DataTransfer();
    payload.items.add(new File(['unknown platform bytes'], 'Renamed.gba'));
    payload.items.add(new File(['missing disc'], 'Incomplete (Disc 2).chd'));
    return payload;
  });
  await page.locator('#upload-drop').dispatchEvent('drop', { dataTransfer: dropped });
  await page.getByText('Missing or repeated disc number', { exact: true }).waitFor();
  await dropped.dispose();
  await page.getByRole('button', { name: 'Upload 1 game', exact: true }).click();
  await page.getByRole('heading', { name: 'No new games added' }).waitFor();
  await page.getByText('1 duplicate skipped.', { exact: true }).waitFor();
  assert.equal(uploads.length, 2);
  assert.deepEqual(errors, []);
  console.log('Chromium PASS: real upload review, raw-stem CHD grouping and filename order, oversized replacement reset, drag and drop, platform assignment, deselection, dismiss, library readback, duplicate retry, and 320px upload UI.');

  await page.getByRole('link', { name: 'Add games' }).click();
  await page.getByRole('button', { name: 'Choose files' }).waitFor();
  await page.locator('#upload-files').setInputFiles([
    uploadFile('NES Lower.nes', 'lowercase NES fixture'), uploadFile('NES Upper.NES', 'uppercase NES fixture'),
  ]);
  for (const title of ['NES Lower', 'NES Upper']) {
    const row = page.locator('#upload-rows > li').filter({ has: page.getByRole('checkbox', { name: `Include ${title}`, exact: true }) });
    assert.equal(await row.getByText('Ready', { exact: true }).isVisible(), true, `${title} should be ready automatically`);
    assert.equal(await row.getByText('NES', { exact: true }).isVisible(), true);
  }
  await page.getByRole('button', { name: 'Upload 2 games', exact: true }).click();
  await page.getByRole('heading', { name: '2 games added' }).waitFor();
  await page.getByRole('link', { name: 'View library' }).click();
  await page.getByText('8 games', { exact: true }).waitFor();
  await page.getByLabel('Platform', { exact: true }).selectOption('nes');
  assert.deepEqual(await page.locator('#games li strong').allTextContents(), ['NES Lower', 'NES Upper']);
  await page.getByLabel('Platform', { exact: true }).selectOption('');
  console.log('Chromium PASS: automatic .nes and .NES uploads, library readback, and NES filtering.');

  await page.getByRole('link', { name: 'Settings' }).click();
  await page.getByRole('list', { name: 'Accounts' }).getByText(admin, { exact: true }).waitFor();
  const createAccount = page.getByRole('group', { name: 'Create an account' });
  await createAccount.getByLabel('Username').fill(regular.toUpperCase());
  await createAccount.getByLabel('Password').fill(regularPassword);
  await createAccount.getByRole('button', { name: 'Create account' }).click();
  const grant = page.getByRole('checkbox', { name: `Allow uploads for ${regular}` });
  await grant.waitFor();
  assert.equal(await grant.isChecked(), false);
  assert.equal(await createAccount.getByLabel('Password').inputValue(), '');
  await page.getByText(`Created ${regular}.`, { exact: true }).waitFor();
  await page.getByRole('button', { name: 'Dismiss account message' }).click();
  assert.equal(await page.locator('#account-notice').isVisible(), false);

  const reader = await browser.newPage({ viewport: { width: 320, height: 640 } });
  reader.setDefaultTimeout(8000);
  reader.on('pageerror', (error) => errors.push(error.message));
  const readerIGDBRequests = [];
  reader.on('request', (request) => { if (request.url().endsWith('/api/v1/settings/igdb')) readerIGDBRequests.push(request); });
  await reader.goto(`${base}/#settings`);
  await assertSignedOut(reader);
  assert.equal(await submitLogin(reader, regular, regularPassword), 200);
  const readerHeaders = await bindingHeaders(reader);
  await reader.getByRole('heading', { name: 'Settings', exact: true }).waitFor();
  assert.equal(await reader.getByRole('heading', { name: 'Accounts' }).count(), 0);
  assert.equal(await reader.getByRole('region', { name: 'IGDB', exact: true }).count(), 0);
  assert.equal(readerIGDBRequests.length, 0);
  assert.equal((await reader.request.get(`${base}/api/v1/settings/igdb`, { headers: readerHeaders })).status(), 403);
  assert.equal((await reader.request.get(`${base}/api/v1/accounts`)).status(), 403);
  await reader.getByRole('link', { name: 'Library' }).click();
  await reader.getByText('8 games', { exact: true }).waitFor();
  await reader.getByRole('link', { name: 'Add games' }).click();
  const denied = reader.getByText('Your account does not have upload permission.', { exact: false });
  await denied.waitFor();
  assert.equal(await reader.getByRole('button', { name: 'Choose files' }).count(), 0);
  const rejected = await reader.request.post(`${base}/api/v1/imports`, { headers: readerHeaders });
  assert.equal(rejected.status(), 403);
  assert.equal((await rejected.json()).error, 'upload_forbidden');
  await reader.getByRole('button', { name: 'Dismiss upload message' }).click();
  await reader.getByRole('link', { name: 'Library' }).click();
  const permissionRefresh = reader.waitForResponse((response) => response.url().endsWith('/api/v1/auth/session'));
  await reader.getByRole('link', { name: 'Add games' }).click();
  assert((await permissionRefresh).ok());
  await reader.getByText('Checking upload availability…').waitFor({ state: 'hidden' });
  assert.equal(await denied.isVisible(), false);

  await grant.click();
  await page.getByText(`Upload permission updated for ${regular}.`, { exact: true }).waitFor();
  assert.equal(await grant.isChecked(), true);
  const list = await page.request.get(`${base}/api/v1/accounts`).then((response) => response.json());
  assert.deepEqual(list.accounts.find(({username}) => username === regular), { username: regular, admin: false, canUpload: true });
  await reader.getByRole('link', { name: 'Library' }).click();
  await reader.route('**/api/v1/imports', (route) => route.fulfill({ status: 200, json: { enabled: false } }), { times: 1 });
  await reader.getByRole('link', { name: 'Add games' }).click();
  await reader.getByText('Uploads are disabled on this server.', { exact: false }).waitFor();
  assert.equal(await reader.getByRole('button', { name: 'Choose files' }).count(), 0);
  await reader.getByRole('link', { name: 'Library' }).click();
  await reader.getByRole('link', { name: 'Add games' }).click();
  await reader.getByRole('button', { name: 'Choose files' }).waitFor();
  await reader.locator('#upload-files').setInputFiles(uploadFile('Granted.gba', 'upload from a granted non-admin'));
  await reader.getByRole('button', { name: 'Upload 1 game' }).click();
  await reader.getByRole('heading', { name: '1 game added' }).waitFor();
  await reader.getByRole('link', { name: 'View library' }).click();
  await reader.locator('#games').getByText('Granted', { exact: true }).waitFor();

  await reader.getByRole('link', { name: 'Add games' }).click();
  await reader.getByRole('button', { name: 'Choose files' }).waitFor();
  await reader.locator('#upload-files').setInputFiles(uploadFile('Revoked.gba', 'must not be imported'));
  await grant.click();
  await page.locator('#account-list input:enabled:not(:checked)').waitFor();
  const rejectedUpload = reader.waitForResponse((response) => response.url().endsWith('/api/v1/imports') && response.request().method() === 'POST');
  await reader.getByRole('button', { name: 'Upload 1 game' }).click();
  assert.equal((await rejectedUpload).status(), 403);
  await denied.waitFor();
  assert.equal(await reader.locator('#upload-rows li').count(), 0);
  await grant.click();
  await page.locator('#account-list input:enabled:checked').waitFor();
  await reader.getByRole('link', { name: 'Library' }).click();

  // Hold a real upload receipt across sign-out. The pending request must not
  // repopulate the old draft or receipt even if the server already processed it.
  await reader.getByRole('link', { name: 'Add games' }).click();
  await reader.getByRole('button', { name: 'Choose files' }).waitFor();
  await reader.locator('#upload-files').setInputFiles(uploadFile('Granted.gba', 'upload from a granted non-admin'));
  const release = Promise.withResolvers();
  const captured = Promise.withResolvers();
  let pendingReceipt;
  await reader.route('**/api/v1/imports', (route) => {
    pendingReceipt = (async () => {
      try {
        const receipt = await route.fetch({ maxRedirects: 0, timeout: 8000 });
        captured.resolve(receipt.status());
        await release.promise;
        await route.fulfill({ response: receipt }).catch(() => {}); // sign-out cancels the original XHR
      } catch (error) {
        captured.reject(error);
      }
    })();
    return pendingReceipt;
  }, { times: 1 });
  try {
    await reader.getByRole('button', { name: 'Upload 1 game' }).click();
    assert.equal(await captured.promise, 200);
    const logout = reader.waitForResponse((response) => response.url().endsWith('/api/v1/auth/logout'));
    await reader.getByRole('button', { name: 'Sign out' }).click();
    await assertSignedOut(reader);
    assert.equal((await logout).status(), 204);
  } finally {
    release.resolve();
    await pendingReceipt;
  }
  for (const selector of ['#games li', '#upload-rows li', '#upload-added li', '#account-list li']) {
    assert.equal(await reader.locator(selector).count(), 0);
  }
  assert.equal(await reader.locator('#upload-result-title').textContent(), '');
  await reader.reload();
  await assertSignedOut(reader);
  assert.equal((await reader.request.get(`${base}/api/v1/library`)).status(), 401);

  // Revoke via the real server without notifying the administrator's page. On
  // foreground return, keep the old workspace hidden even before auth replies.
  await page.bringToFront();
  await createAccount.getByLabel('Password').fill('unsaved-test-password');
  assert.equal((await page.request.post(`${base}/api/v1/auth/logout`, { headers: adminHeaders })).status(), 204);
  const foregroundProbe = Promise.withResolvers();
  const foregroundRelease = Promise.withResolvers();
  let foregroundRequest;
  await page.route('**/api/v1/auth/session', (route) => {
    foregroundRequest = (async () => {
      foregroundProbe.resolve(route.request());
      await foregroundRelease.promise;
      await route.continue();
    })();
    return foregroundRequest;
  }, { times: 1 });
  try {
    await page.evaluate(() => window.dispatchEvent(new Event('focus')));
    const probe = await Promise.race([foregroundProbe.promise, sleep(2500).then(() => { throw new Error('No foreground session check'); })]);
    assert.equal(await probe.headerValue('x-games-session'), adminHeaders['X-Games-Session']);
    assert.equal(await page.locator('#private-shell').isVisible(), false);
    await page.evaluate(() => window.dispatchEvent(new Event('focus')));
    assert.equal(await page.locator('#private-shell').isVisible(), false);
  } finally {
    foregroundRelease.resolve();
    await foregroundRequest;
  }
  await assertSignedOut(page);
  assert.equal(await page.locator('#account-password').inputValue(), '');
  assert.equal(await page.locator('#account-list li').count(), 0);
  for (const path of ['library', 'version', 'imports', 'accounts']) {
    const request = adminReads.get(`/api/v1/${path}`);
    assert(request, `expected a browser GET for ${path}`);
    assert.equal(await request.headerValue('x-games-session'), adminHeaders['X-Games-Session'], `expected a workspace binding for ${path}`);
  }
  assert.deepEqual(errors, []);
  console.log('Chromium PASS: unauthenticated deep links, wrong login, real sign-in, admin list/create/grant/revoke, read-only rejection, storage notice, upload after grant, sign-out with pending upload, and foreground private-state cleanup on 401.');

  // Keep the real embedded app, but supply contract fixtures over HTTP. Writing
  // before ending the response makes it chunked, without a Content-Length hint.
  let body;
  const fixtures = createHTTPServer((request, response) => {
    if (request.url === '/api/v1/auth/session' || request.url === '/api/v1/version') {
      response.writeHead(200, { 'Content-Type': 'application/json', 'Cache-Control': 'no-store' });
      response.end(JSON.stringify(request.url.endsWith('/session') ? {
        username: 'fixture-reader', admin: false, canUpload: false, sessionId: 'f'.repeat(43), expiresAt: '2099-01-01T00:00:00Z',
      } : { version: '0.1.0' }));
      return;
    }
    if (!['/api/v1/library', '/api/v1/library?include=nes'].includes(request.url)) {
      get(new URL(request.url, base), (upstream) => {
        response.writeHead(upstream.statusCode, upstream.headers);
        upstream.pipe(response);
      }).on('error', () => response.writeHead(502).end());
      return;
    }
    response.writeHead(200, { 'Content-Type': 'application/json', 'Cache-Control': 'no-store' });
    response.write(body.subarray(0, 1024));
    response.end(body.subarray(1024));
  }).listen(0, '127.0.0.1');
  try {
    await once(fixtures, 'listening');
    const encode = (games) => Buffer.from(JSON.stringify({ games }));
    const game = { id: '😀'.repeat(64), title: '😀'.repeat(120), platform: 'gba' };
    const crowded = Array.from({ length: 2000 }, (_, index) => ({ ...game, id: String(index) }));
    const encoded = encode([game]);
    const maxBytes = 1 << 20;
    const atLimit = Buffer.concat([encoded, Buffer.alloc(maxBytes - encoded.length, ' ')]);
    const contractPage = await browser.newPage();
    contractPage.setDefaultTimeout(8000);
    body = atLimit;
    const initialResponse = contractPage.waitForResponse((response) => new URL(response.url()).pathname === '/api/v1/library');
    await contractPage.goto(`http://127.0.0.1:${fixtures.address().port}`);
    const headers = (await initialResponse).headers();
    assert.equal(headers['transfer-encoding'], 'chunked');
    assert.equal(headers['content-length'], undefined);
    await contractPage.getByText('1 game', { exact: true }).waitFor();
    assert.deepEqual(await contractPage.locator('#games strong').allTextContents(), [game.title]);

    const refreshCatalog = async (nextBody) => {
      body = nextBody;
      await contractPage.getByRole('button', { name: 'Refresh library' }).click();
      await contractPage.locator('#refresh:enabled').waitFor();
    };
    await refreshCatalog(encode(crowded));
    assert.equal(await contractPage.locator('#games li').count(), 2000);

    const failures = [];
    for (const [label, invalid] of [
      ['1 MiB + 1 byte', Buffer.concat([atLimit, Buffer.from(' ')])],
      ['2,001 records', encode([...crowded, game])],
      ['duplicate ID', encode([game, { ...game, title: 'Another title' }])],
      ['ID longer than 128 UTF-16 units', encode([{ ...game, id: `${game.id}x` }])],
      ['title longer than 240 UTF-16 units', encode([{ ...game, title: `${game.title}x` }])],
      ['blank ID', encode([{ ...game, id: '  ' }])],
      ['blank title', encode([{ ...game, title: '  ' }])],
      ['control in ID', encode([{ ...game, id: 'game\u007f' }])],
      ['control in title', encode([{ ...game, title: 'Game\u0085' }])],
      ['unknown platform', encode([{ ...game, platform: 'unknown' }])],
      ['missing games array', Buffer.from('{}')],
      ['invalid JSON', Buffer.from('{')],
      ['invalid UTF-8', Buffer.concat([Buffer.from('{"games":[{"id":"1","title":"'), Buffer.from([0xff]), Buffer.from('","platform":"gba"}]}')])],
    ]) {
      await refreshCatalog(invalid);
      const status = await contractPage.locator('#library-notice').textContent();
      const rows = await contractPage.locator('#games li').count();
      if (!status.startsWith('Library unavailable.') || rows !== 0) {
        failures.push(`${label}: ${status} (${rows} rows)`);
      }
    }
    await refreshCatalog(encode([game]));
    assert.deepEqual(await contractPage.locator('#games strong').allTextContents(), [game.title]);
    assert.deepEqual(failures, [], 'malformed catalogs must not be rendered as a valid library');
    console.log('Chromium PASS: catalog byte/record/field bounds, invalid data, and refresh recovery.');
  } finally {
    await new Promise((done, reject) => {
      fixtures.close((error) => error ? reject(error) : done());
      fixtures.closeAllConnections();
    });
  }
} finally {
  try {
    await browser?.close();
  } finally {
    if (server?.pid && server.exitCode === null && server.signalCode === null) {
      const exited = once(server, 'exit');
      server.kill();
      await exited;
    }
    await rm(temp, { force: true, recursive: true });
  }
}
