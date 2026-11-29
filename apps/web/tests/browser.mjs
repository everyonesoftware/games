import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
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
  const uploadKey = 'synthetic-browser-upload-key-001';
  const listener = createServer().listen(0, '127.0.0.1');
  await once(listener, 'listening');
  const { port } = listener.address();
  await new Promise((done, reject) => listener.close((error) => error ? reject(error) : done()));
  const base = `http://127.0.0.1:${port}`;
  server = spawn(resolve(executable), ['-listen', `127.0.0.1:${port}`, '-library', library], { stdio: 'inherit', env: { ...process.env, GAMES_IMPORT_DIR: imports, GAMES_UPLOAD_TOKEN: uploadKey } });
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
  await page.goto(base);
  assert.equal(await page.title(), 'Games');
  const favicon = await page.locator('link[rel="icon"]').getAttribute('href');
  const brand = await page.locator('.brand img').evaluate(async (img) => {
    await img.decode();
    return { src: img.getAttribute('src'), alt: img.alt, width: img.getBoundingClientRect().width };
  });
  assert.deepEqual(brand, { src: favicon, alt: '', width: 32 }, 'use the same decorative icon in the rail and tab');
  await page.getByText('Your library is empty.', { exact: false }).waitFor();
  assert.equal(await page.getByRole('listitem').count(), 0);

  for (const name of ['A_Lantern.SFC', 'B Lantern.chd', 'C & Clover.gba', '<em>Not markup<em>.gba', 'B Lantern.bin']) {
    await writeFile(join(library, name), 'not ROM bytes');
  }
  await symlink(join(library, 'A_Lantern.SFC'), join(library, 'Ignored Link.sfc'));
  await page.getByRole('button', { name: 'Refresh library' }).click();
  await page.getByText('4 games', { exact: true }).waitFor();
  assert.deepEqual(await page.getByRole('listitem').locator('strong').allTextContents(), ['<em>Not markup<em>', 'A Lantern', 'B Lantern', 'C & Clover']);
  assert.equal(await page.locator('#games em').count(), 0);
  const games = await fetch(`${base}/api/v1/library`).then((response) => response.json());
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
  const failedRequest = page.waitForResponse((response) => response.url().endsWith('/api/v1/library'));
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
  await page.getByLabel('Upload key', { exact: true }).fill(uploadKey);
  assert.equal(await page.getByRole('button', { name: 'Upload 3 games', exact: true }).isEnabled(), true);
  await page.locator('#upload-files').setInputFiles(Array.from({ length: 33 }, (_, i) => uploadFile(`replacement-${i}.gba`, 'not uploaded')));
  await page.getByText('The previous selection was cleared. Choose at most 32 files per batch.', { exact: true }).waitFor();
  assert.equal(await page.locator('#upload-review').isVisible(), false, 'oversized replacement must clear the previous draft');
  assert.equal(await page.locator('#upload-rows > li').count(), 0);
  assert.equal(await page.locator('#upload-key').inputValue(), '');
  assert.equal(await page.locator('#upload-submit').isEnabled(), false);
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
  assert.equal(await page.locator('#upload-key').inputValue(), '', 'a new review must not reuse the old key');
  assert.equal(uploads.length, 0, 'choosing files must not send them');
  await page.getByLabel('Platform for Pocket Draft').selectOption('gba');
  await page.getByRole('checkbox', { name: 'Include Not selected' }).uncheck();
  assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), 'unexpected review overflow');
  assert.equal(await page.getByText(uploadFiles[4].name, { exact: true }).count(), 1);
  if (process.env.GAMES_UPLOAD_SCREENSHOT) await page.screenshot({ path: process.env.GAMES_UPLOAD_SCREENSHOT, fullPage: true });
  await page.getByLabel('Upload key', { exact: true }).fill('wrong');
  await page.getByRole('button', { name: 'Upload 2 games' }).press('Enter');
  await page.getByText('The upload key was rejected.', { exact: true }).waitFor();
  await page.getByRole('button', { name: 'Dismiss upload message', exact: true }).click();
  assert.equal(await page.getByText('The upload key was rejected.', { exact: true }).isVisible(), false);
  await page.getByLabel('Upload key', { exact: true }).fill(uploadKey);
  await page.getByRole('button', { name: 'Upload 2 games' }).click();
  await page.getByRole('heading', { name: '2 games added' }).waitFor();
  assert.equal(uploads.length, 2);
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
  await page.getByLabel('Upload key', { exact: true }).fill(uploadKey);
  await page.getByRole('button', { name: 'Upload 1 game', exact: true }).click();
  await page.getByRole('heading', { name: 'No new games added' }).waitFor();
  await page.getByText('1 duplicate skipped.', { exact: true }).waitFor();
  assert.equal(uploads.length, 3);
  assert.deepEqual(errors, []);
  console.log('Chromium PASS: real upload review, raw-stem CHD grouping and filename order, oversized replacement reset, drag and drop, platform assignment, deselection, rejected key, dismiss, library readback, duplicate retry, and 320px upload UI.');

  // Keep the real embedded app, but supply contract fixtures over HTTP. Writing
  // before ending the response makes it chunked, without a Content-Length hint.
  let body;
  const fixtures = createHTTPServer((request, response) => {
    if (request.url !== '/api/v1/library') {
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
    const initialResponse = contractPage.waitForResponse((response) => response.url().endsWith('/api/v1/library'));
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
      const status = await contractPage.locator('#library-status').textContent();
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
