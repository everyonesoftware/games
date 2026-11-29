import { setupUpload } from './upload.js';

const $ = (id) => document.getElementById(id);
const platforms = new Map([['snes', 'SNES'], ['psx', 'PlayStation'], ['gba', 'Game Boy Advance']]);
const maxCatalogBytes = 1 << 20;
const maxGames = 2000;
let games = null;
let libraryGeneration = 0;

async function getJSON(path, maxBytes) {
  const response = await fetch(path, {signal: AbortSignal.timeout(8000), cache: 'no-store'});
  if (!response.ok || response.headers.get('content-type')?.split(';')[0] !== 'application/json') throw new Error('Invalid server response');
  if (maxBytes === undefined) return response.json();
  if (!response.body) throw new Error('Missing response body');

  // Bound the bytes delivered to the browser, even without Content-Length.
  const bytes = new Uint8Array(maxBytes);
  const reader = response.body.getReader();
  let size = 0;
  try {
    while (true) {
      const {done, value} = await reader.read();
      if (done) break;
      if (value.byteLength > maxBytes - size) {
        void reader.cancel().catch(() => {});
        throw new Error('Catalog byte limit exceeded');
      }
      bytes.set(value, size);
      size += value.byteLength;
    }
  } finally {
    reader.releaseLock();
  }
  return JSON.parse(new TextDecoder('utf-8', {fatal: true}).decode(bytes.subarray(0, size)));
}

function validCatalogText(value, maxUnits) {
  return typeof value === 'string' && value.length <= maxUnits &&
    !/^\p{White_Space}*$/u.test(value) && !/\p{Cc}/u.test(value);
}

function validateCatalog(data) {
  if (!Array.isArray(data?.games) || data.games.length > maxGames) throw new Error('Invalid library');
  const ids = new Set();
  for (const game of data.games) {
    if (!validCatalogText(game?.id, 128) || !validCatalogText(game.title, 240) ||
        !platforms.has(game.platform) || ids.has(game.id)) throw new Error('Invalid library');
    ids.add(game.id);
  }
  return data.games;
}

function renderGames() {
  const list = $('games');
  list.replaceChildren();
  list.hidden = true;
  if (!games) return;
  const query = $('search').value.trim().toLowerCase();
  const platform = $('platform').value;
  const filtered = games.filter((g) => (!platform || g.platform === platform) && g.title.toLowerCase().includes(query));
  const count = filtered.length;
  $('library-status').classList.remove('error');
  $('library-status').textContent = games.length === 0 ? 'Your library is empty. Add supported files to the server folder, then refresh.' :
    count === 0 ? 'No games match your search and platform filters.' : `${count.toLocaleString()} ${count === 1 ? 'game' : 'games'}${count === games.length ? '' : ` of ${games.length.toLocaleString()}`}`;
  if (!count) return;
  list.hidden = false;
  const rows = document.createDocumentFragment();
  for (const game of filtered) {
    const row = document.createElement('li');
    const icon = document.createElement('span');
    icon.className = `game-icon ${game.platform}`;
    icon.setAttribute('aria-hidden', 'true');
    icon.textContent = {snes: '16', psx: 'CD', gba: '32'}[game.platform];
    const title = document.createElement('strong');
    title.textContent = game.title;
    const badge = document.createElement('span');
    badge.className = 'badge';
    badge.textContent = platforms.get(game.platform);
    row.append(icon, title, badge);
    rows.append(row);
  }
  list.append(rows);
}

async function loadLibrary() {
  const generation = ++libraryGeneration;
  const refresh = $('refresh');
  refresh.disabled = $('search').disabled = $('platform').disabled = true;
  $('library-status').classList.remove('error');
  $('library-status').textContent = 'Loading library…';
  games = null;
  renderGames();
  try {
    const items = validateCatalog(await getJSON('/api/v1/library', maxCatalogBytes));
    if (generation !== libraryGeneration) return;
    games = items;
    renderGames();
    $('search').disabled = $('platform').disabled = false;
  } catch {
    if (generation !== libraryGeneration) return;
    $('library-status').classList.add('error');
    $('library-status').textContent = 'Library unavailable. Check the server folder or connection, then refresh.';
  } finally {
    if (generation === libraryGeneration) refresh.disabled = false;
  }
}

async function loadVersion(manual = false) {
  $('check').disabled = true;
  $('version').textContent = 'Checking…';
  if (manual) $('update-status').textContent = 'Reading the running server version…';
  try {
    const {version} = await getJSON('/api/v1/version');
    if (typeof version !== 'string' || !/^\d+\.\d+\.\d+(?:[-+][\w.-]+)?$/.test(version)) throw new Error('Invalid version');
    $('version').textContent = version;
  } catch {
    $('version').textContent = 'Unavailable';
  } finally {
    $('update-status').textContent = 'Update checking is unavailable. No release channel is configured.';
    $('check').disabled = false;
  }
}

const loadUpload = setupUpload({ $, platforms, getJSON, onImported: () => {
  $('search').value = $('platform').value = '';
  void loadLibrary();
} });

function navigate(moveFocus = false) {
  const screens = ['library', 'add-games', 'settings'];
  const hash = location.hash.slice(1);
  const destination = screens.includes(hash) ? hash : 'library';
  for (const id of screens) {
    $(id).hidden = id !== destination;
    const link = document.querySelector(`a[href="#${id}"]`);
    if (id === destination) link.setAttribute('aria-current', 'page');
    else link.removeAttribute('aria-current');
  }
  if (destination === 'add-games') void loadUpload();
  if (moveFocus) $(`${destination}-title`).focus();
}

$('search').addEventListener('input', renderGames);
$('platform').addEventListener('change', renderGames);
$('refresh').addEventListener('click', loadLibrary);
$('check').addEventListener('click', () => loadVersion(true));
window.addEventListener('hashchange', () => navigate(true));
navigate();
loadLibrary();
loadVersion();
