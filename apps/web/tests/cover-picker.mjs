import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { createHash, randomBytes } from 'node:crypto';
import { once } from 'node:events';
import { mkdir, mkdtemp, rm, writeFile } from 'node:fs/promises';
import { createServer } from 'node:net';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import { setTimeout as sleep } from 'node:timers/promises';
import { pathToFileURL } from 'node:url';

if (!process.argv[2]) throw new Error('Usage: node tests/cover-picker.mjs /path/to/built/games');
const executable = resolve(process.argv[2]);
const modulePath = process.env.PLAYWRIGHT_MODULE;
const { chromium } = await import(modulePath ? pathToFileURL(resolve(modulePath)).href : 'playwright');
const scratch = await mkdtemp(join(tmpdir(), 'games-cover-picker-'));
const library = join(scratch, 'library');
const accounts = join(scratch, 'accounts');
const source = 'Moon Harbor.sfc';
const gameId = createHash('sha256').update(source).digest('hex');
const otherSource = 'Pocket Trail.gba';
const otherId = createHash('sha256').update(otherSource).digest('hex');
const origin = 'https://covers.example.test';
const customURL = `${origin}/cover.svg`;
const customArt = '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 60 75"><rect width="60" height="75" fill="#172f56"/><circle cx="30" cy="30" r="20" fill="#c9b2ff"/><path d="M0 75V57l30-29 30 29v18z" fill="#274472"/></svg>';
const username = 'cover-admin';
const password = randomBytes(24).toString('hex');
let browser, games;
try {
  await mkdir(library);
  await mkdir(accounts, { mode: 0o700 });
  await writeFile(join(library, source), 'synthetic test title');
  await writeFile(join(library, otherSource), 'another synthetic test title');
  const listener = createServer().listen(0, '127.0.0.1');
  await once(listener, 'listening');
  const { port } = listener.address();
  await new Promise((done, reject) => listener.close(error => error ? reject(error) : done()));
  const base = `http://127.0.0.1:${port}`;
  const prefsPath = `/api/v1/cover-preferences/${gameId}`;
  async function start() {
    games = spawn(executable, ['-listen', `127.0.0.1:${port}`, '-library', library], {
      stdio: 'inherit', env: { ...process.env, GAMES_AUTH_DIR: accounts, GAMES_DISABLE_COVERS: '0', GAMES_ALLOWED_HOST: '', GAMES_UPLOAD_DIR: '', GAMES_IMPORT_DIR: '' },
    });
    for (let n = 0; n < 50; n++) {
      assert.equal(games.exitCode, null, 'Games Server exited before starting');
      if (await fetch(`${base}/healthz`, { signal: AbortSignal.timeout(500) }).then(r => r.ok, () => false)) return;
      await sleep(100);
    }
    assert.fail('Games Server did not start');
  }
  async function stop() {
    if (games?.exitCode !== null || games?.signalCode !== null) return;
    const exit = once(games, 'exit');
    games.kill();
    await exit;
  }
  await start();
  assert.equal((await fetch(`${base}/api/v1/auth/setup`, {
    method: 'POST', headers: { 'Content-Type': 'application/json', 'X-Games-Request': '1' },
    body: JSON.stringify({ username, password }),
  })).status, 201);
  browser = await chromium.launch({ ...(process.env.CHROME_BIN ? { executablePath: process.env.CHROME_BIN } : {}), chromiumSandbox: true });
  const page = await browser.newPage({ viewport: {width:1280,height:780} });
  page.setDefaultTimeout(6000);
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  const png = Buffer.from(await page.evaluate(() => {
    const c = document.createElement('canvas');
    c.width = 60; c.height = 75;
    c.getContext('2d').fillRect(0, 0, 60, 75);
    return c.toDataURL().split(',')[1];
  }), 'base64');
  // Deterministic provider fixtures only; preference reads and writes use the real server.
  const coverIDs = `(?:${gameId}|${otherId})`;
  await page.route(new RegExp(`/api/v1/covers/${coverIDs}/options$`), async route => {
    assert.ok(route.request().headers()['x-games-session']);
    await route.fulfill({ json: { options:[{ id:'suggestion:japan', label:'Japanese box' }] } });
  });
  await page.route(new RegExp(`/api/v1/covers/${coverIDs}(?:\\?.*)?$`), async route => {
    assert.ok(route.request().headers()['x-games-session']);
    await route.fulfill({ contentType:'image/png', body:png });
  });
  await page.route(`${origin}/**`, async route => {
    assert.equal(route.request().resourceType(), 'image');
    assert.equal(route.request().headers().referer, undefined);
    if (route.request().url() !== customURL) return route.fulfill({ contentType:'text/html', body:'not an image' });
    await route.fulfill({ contentType:'image/svg+xml', body:customArt });
  });
  let writes = 0, exactReads = 0;
  page.on('request', request => {
    if (new URL(request.url()).pathname !== prefsPath) return;
    if (request.method() === 'PUT') writes++;
    if (request.method() === 'GET') exactReads++;
  });
  const entryFor = name => page.getByRole('link', {name, exact:true});
  const launcher = entryFor('Moon Harbor');
  const panelMenu = page.getByRole('button', {name:'Game artwork actions'});
  const goLibrary = async () => {
    if (await page.locator('#game-detail').isVisible()) await page.getByRole('link', {name:'Back to Library'}).click();
    await page.getByRole('heading', {name:'Library', exact:true}).waitFor();
  };
  const currentThumb = page.locator('#games li').filter({ hasText:'Moon Harbor' }).locator('img');
  const picker = page.getByRole('dialog', { name:'Change cover art' });
  const action = name => picker.getByRole('button', {name, exact:true});
  const option = name => picker.getByRole('radio', {name});
  const add = async url => {
    await picker.getByLabel('Custom image URL').fill(url);
    await action('Add image').click();
  };
  const doLogin = async () => {
    await page.goto(base);
    await page.locator('#login-username').fill(username);
    await page.locator('#login-password').fill(password);
    await page.getByRole('button', { name:'Sign in', exact:true }).click();
    await launcher.waitFor();
  };
  const readPreference = async () => {
    const session = await page.request.get(`${base}/api/v1/auth/session`).then(r => r.json());
    const response = await page.request.get(base + prefsPath, { headers: { 'X-Games-Session':session.sessionId } });
    assert(response.ok(), `Preference read failed (${response.status()})`);
    return response.json();
  };
  const openArtwork = async (title, name, kind) => {
    const heading = page.getByRole('heading', {name:title, exact:true});
    if (!await heading.isVisible()) {
      await goLibrary();
      await entryFor(title).click();
      await heading.waitFor();
    }
    await panelMenu.click();
    await page.getByRole('menuitem', {name, exact:true}).click();
    const dialog = page.getByRole('dialog', {name, exact:true});
    await dialog.waitFor();
    if (kind === 'cover') await action('Add image').waitFor();
    return dialog;
  };
  const open = (title = 'Moon Harbor') => openArtwork(title, 'Change cover art', 'cover');
  const choose = async name => {
    const radio = option(name);
    const value = await radio.getAttribute('value');
    const label = picker.locator('label').filter({ has: page.locator(`input[type="radio"][value=${JSON.stringify(value)}]`) });
    // Prefer a visible native label/card; keyboard activation still exercises the real radio.
    if (await label.count() === 1) await label.click();
    else { await radio.focus(); await page.keyboard.press('Space'); }
    assert.ok(await radio.isChecked());
  };
  const foreground = async (trigger, whileChecking) => {
    const arrived = Promise.withResolvers();
    const release = Promise.withResolvers();
    let pending;
    await page.route('**/api/v1/auth/session', route => pending = (async () => {
      arrived.resolve();
      await release.promise;
      await route.continue();
    })(), {times: 1});
    try {
      await trigger();
      await Promise.race([arrived.promise, sleep(3500).then(() => assert.fail('No foreground session check'))]);
      await whileChecking();
    } finally {
      release.resolve();
      await pending;
    }
  };
  const visibility = hidden => page.evaluate(hidden => {
    Object.defineProperty(document, 'hidden', {configurable: true, value: hidden});
    try { document.dispatchEvent(new Event('visibilitychange')); }
    finally { delete document.hidden; }
  }, hidden);
  const focusWindow = () => page.evaluate(() => window.dispatchEvent(new Event('focus')));
  const assertPrivateHidden = async () => {
    assert.equal(await page.locator('#private-shell').isVisible(), false, 'workspace is visible before session validation');
    assert.equal(await page.locator('#cover-picker').evaluate(dialog => dialog.matches(':modal')), false, 'picker remains in the top layer before session validation');
    assert.equal(await page.locator('#cover-picker').isVisible(), false, 'picker is visible before session validation');
  };
  await doLogin();
  await currentThumb.waitFor({ state:'visible' });
  const entry = launcher;
  assert.equal(await entry.count(), 1, 'a game title links to its dedicated detail page');
  await entry.click();
  await page.getByRole('heading', {name:'Moon Harbor', exact:true}).waitFor();
  assert.ok(await panelMenu.isVisible());
  await panelMenu.press('Enter');
  assert.equal(await page.getByRole('menuitem', {name:'Change cover art'}).evaluate(item => item === document.activeElement), true);
  await page.keyboard.press('Escape');
  assert.equal(await panelMenu.evaluate(button => button === document.activeElement), true);
  await page.goBack();
  await launcher.waitFor();
  assert.equal((await readPreference()).selected, 'automatic');
  await open();
  await option(/Japanese box/i).waitFor({ state:'attached' });
  await choose(/Japanese box/i);
  const committed = Promise.withResolvers();
  const releaseSave = Promise.withResolvers();
  let pendingSave;
  await page.route(`**${prefsPath}`, route => pendingSave = (async () => {
    assert.equal(route.request().method(), 'PUT');
    const response = await route.fetch();
    committed.resolve(response.status());
    await releaseSave.promise;
    await route.fulfill({response});
  })(), {times: 1});
  try {
    await action('Save cover').click();
    assert.equal(await Promise.race([committed.promise, sleep(3500).then(() => assert.fail('No cover save reached the server'))]), 200);
    await visibility(true);
    await assertPrivateHidden();
    await foreground(() => visibility(false), assertPrivateHidden);
    await action('Saving…').waitFor({timeout: 2500}).catch(() => assert.fail('same-session foreground return discarded the pending save'));
    assert.ok(await action('Saving…').isDisabled());
    await foreground(focusWindow, async () => {
      await assertPrivateHidden();
      releaseSave.resolve();
      await pendingSave;
      await assertPrivateHidden();
    });
  } finally {
    releaseSave.resolve();
    await pendingSave;
  }
  await picker.waitFor({ state:'hidden' });
  await page.getByText('Cover saved.', {exact:true}).waitFor();
  assert.equal(writes, 1, 'foreground checks must not replay the save');
  const first = await readPreference();
  assert.equal(first.selected, 'suggestion:japan');
  // Saving another game advances the owner-wide counter without changing Moon Harbor's record.
  await open('Pocket Trail');
  await option(/Japanese box/i).waitFor({state:'attached'});
  await choose(/Japanese box/i);
  await action('Save cover').click();
  await picker.waitFor({state:'hidden'});
  assert.deepEqual(await readPreference(), first);
  await page.setViewportSize({width:360,height:700});
  await open();
  await add(`${origin}/bad.html`);
  await picker.getByText(/couldn.t load|could not|couldn.t open|isn.t an image|did not load|not load/i).first().waitFor();
  await add(customURL);
  await option(/custom image|custom link/i).waitFor({ state:'attached' });
  assert.equal(writes, 1, 'adding an unsaved link must not write');
  assert.ok(await option(/Japanese box/i).isChecked(), 'adding a link must not change selection');
  assert(await picker.evaluate(el => el.scrollWidth <= el.clientWidth), 'the phone picker must not overflow horizontally');
  await choose(/custom image|custom link/i);
  const urlField = picker.getByLabel('Custom image URL');
  const unsubmitted = `${origin}/another`;
  await urlField.fill(unsubmitted);
  await visibility(true);
  await assertPrivateHidden();
  await foreground(() => visibility(false), assertPrivateHidden);
  await picker.waitFor({timeout: 2500}).catch(() => assert.fail('same-session foreground return discarded the cover draft'));
  assert.equal(await urlField.inputValue(), unsubmitted);
  assert.ok(await option(/custom image|custom link/i).isChecked());
  assert.ok(await urlField.evaluate(input => input === document.activeElement));
  // A window focus can revalidate even without a preceding visibility change.
  await foreground(focusWindow, assertPrivateHidden);
  await picker.waitFor();
  assert.equal(await urlField.inputValue(), unsubmitted);
  assert.ok(await option(/custom image|custom link/i).isChecked());
  await action('Cancel').click();
  await open();
  assert.equal(await option(/custom image|custom link/i).count(), 0);
  await add(customURL);
  await choose(/custom image|custom link/i);
  const readsBeforeSave = exactReads;
  const oldBatch = Promise.withResolvers();
  const releaseBatch = Promise.withResolvers();
  let pendingBatch;
  await page.route('**/api/v1/cover-preferences', route => pendingBatch = (async () => {
    const response = await route.fetch();
    oldBatch.resolve(await response.json());
    await releaseBatch.promise;
    await route.fulfill({response});
  })(), {times:1});
  // Hold a real pre-save batch read until the picker confirms the write.
  await page.locator('#refresh').evaluate(button => button.click());
  try {
    const batch = await Promise.race([oldBatch.promise, sleep(3500).then(() => assert.fail('No cover preference batch read'))]);
    assert.equal(batch.games[gameId].revision, first.revision);
    await action('Save changes').click();
    await picker.waitFor({state:'hidden'});
    const savedLink = await readPreference();
    assert.equal(savedLink.selected, `url:${customURL}`);
    assert.ok(savedLink.revision > first.revision + 1, 'the save should use an owner-wide revision');
    assert.equal(exactReads, readsBeforeSave, 'a matching successful save must not reconcile an owner-wide revision jump');
  } finally {
    releaseBatch.resolve();
    await pendingBatch;
  }
  await goLibrary();
  await currentThumb.waitFor({state:'visible'});
  assert.equal(await currentThumb.getAttribute('src'), customURL);
  assert.ok(await currentThumb.evaluate(async img => { await img.decode(); return img.naturalWidth > 0; }));
  await stop();
  await start();
  await doLogin();
  assert.deepEqual((await readPreference()).urls, [customURL]);
  await open();
  assert.ok(await option(/custom image|custom link/i).isChecked());
  await picker.getByRole('button', { name:/^Remove custom image/i }).click();
  assert.ok(await option(/^Automatic/i).isChecked());
  await action('Save changes').click();
  await picker.waitFor({ state:'hidden' });
  const final = await readPreference();
  assert.equal(final.selected, 'automatic');
  assert.deepEqual(final.urls, []);
  assert.equal(writes, 3);
  // Model a later batch after quota reclamation, which represents this game
  // by absence rather than a positive revision. An earlier PUT reply must
  // not resurrect the cover after that batch has been rendered.
  await open();
  await add(customURL);
  await choose(/custom image|custom link/i);
  const staleCommit = Promise.withResolvers();
  const releaseStaleCommit = Promise.withResolvers();
  let deferredCommit;
  await page.route(`**${prefsPath}`, route => deferredCommit = (async () => {
    const response = await route.fetch();
    staleCommit.resolve(await response.json());
    await releaseStaleCommit.promise;
    await route.fulfill({response});
  })(), {times:1});
  try {
    await action('Save changes').click();
    const earlier = await Promise.race([staleCommit.promise, sleep(3500).then(() => assert.fail('No held cover save'))]);
    await page.route('**/api/v1/cover-preferences', async route => {
      const response = await route.fetch();
      const batch = await response.json();
      delete batch.games[gameId];
      await route.fulfill({response, headers:{...response.headers(), 'x-games-cover-revision':String(earlier.revision + 1)}, json:batch});
    }, {times:1});
    await page.route('**/api/v1/library?include=nes', async route => {
      const response = await route.fetch();
      const data = await response.json();
      await route.fulfill({response, json:{games:data.games.filter(game => game.id !== gameId)}});
    }, {times:1});
    await page.locator('#refresh').evaluate(button => button.click());
    await page.getByText('1 game', {exact:true}).waitFor({state:'attached'});
    releaseStaleCommit.resolve();
    await deferredCommit;
    await picker.waitFor({state:'hidden'});
    await page.getByText('This game is not in your library.').waitFor();
    await goLibrary();
    assert.equal(await launcher.count(), 0);
    await page.route('**/api/v1/cover-preferences', route => route.fulfill({status:503}), {times:1});
    await page.locator('#refresh').click();
    await currentThumb.waitFor({state:'visible'});
    assert.match(await currentThumb.getAttribute('src'), /^blob:/, 'the older save must not resurrect artwork omitted by a newer batch');
  } finally {
    releaseStaleCommit.resolve();
    await deferredCommit;
  }
  await open();
  await choose(/custom image|custom link/i);
  await urlField.fill(unsubmitted);
  await visibility(true);
  const {sessionId} = await page.request.get(`${base}/api/v1/auth/session`).then(r => r.json());
  assert.equal((await page.request.post(`${base}/api/v1/auth/logout`, {
    headers: {'X-Games-Request': '1', 'X-Games-Session': sessionId},
  })).status(), 204);
  await foreground(() => visibility(false), assertPrivateHidden);
  await page.getByRole('heading', {name:'Sign in'}).waitFor();
  await assertPrivateHidden();
  assert.equal(await page.locator('#cover-image-url').inputValue(), '');
  assert.equal(await page.locator('#cover-tiles').locator('input').count(), 0);
  assert.equal(writes, 4, 'session loss must not write a draft after the four explicit saves');
  assert.deepEqual(errors, []);
  console.log('Chromium PASS: cover draft and pending save survive foreground revalidation without exposing the picker; Cancel and session loss discard drafts; saved covers survive restart and removing the active link restores automatic.');
} finally {
  await browser?.close();
  if (games?.exitCode === null && games?.signalCode === null) {
    const exit = once(games, 'exit');
    games.kill();
    await exit;
  }
  await rm(scratch, { recursive:true, force:true });
}
