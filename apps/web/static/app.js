import { setupUpload } from './upload.js';
import { catalogCoverPreferences, loadCoverImage, preferenceOrder, setupCoverPicker } from './cover-picker.js';
import { artworkID, gamePath, platformMark, routeGameID, setupGameDetail } from './game-detail.js';
import { setupIdentifyPicker } from './identify-picker.js';

const $ = (id) => document.getElementById(id);
const platforms = new Map([['nes', 'NES'], ['snes', 'SNES'], ['psx', 'PlayStation'], ['gba', 'Game Boy Advance']]);
const maxCatalogBytes = 1 << 20;
const maxGames = 2000;
let games = null;
let coversEnabled = false;
let coverPreferencesEnabled = false;
let backgroundsEnabled = false;
let backgroundPreferencesEnabled = false;
let libraryFailed = false;
let lastDetailID;
let coverPreferences = new Map();
let coverSnapshotRevision = 0;
let cancelCoverRender;
let refreshCoverThumbnail;
let libraryGeneration = 0;
let session;
const sessionChanges = new BroadcastChannel('games-session-changes');
const signOutKey = (id) => `games.pending-sign-out.${id}`;
let pendingSignOut;
let signOutStorageUnreadable = false;
const accountEntryBlocked = () => Boolean(pendingSignOut || signOutStorageUnreadable);
const retrySignOut = document.createElement('button');
retrySignOut.type = 'button';
retrySignOut.textContent = 'Retry sign-out';
retrySignOut.hidden = true;
$('login-notice').parentElement.after(retrySignOut);

function banner(id, focus) {
  const text = $(id);
  const box = text.parentElement;
  const show = (message = '', error = false) => {
    text.textContent = message;
    box.hidden = !message;
    box.classList.toggle('error', error);
  };
  box.querySelector('button').addEventListener('click', () => {
    show();
    focus()?.focus({preventScroll: true});
  });
  return show;
}

const loginNotice = banner('login-notice', () => !retrySignOut.hidden ? retrySignOut :
  accountEntryBlocked() ? $('sign-in-title') : $($('setup-form').hidden ? 'login-username' : 'setup-username'));
const libraryNotice = banner('library-notice', () => $('refresh').disabled ? $('library-title') : $('refresh'));
const versionNotice = banner('update-status', () => $('check').disabled ? $('settings-title') : $('check'));
const igdbNotice = banner('igdb-notice', () => $('igdb-title'));
const accountNotice = banner('account-notice', () => $('accounts-title'));
const detailNotice = banner('detail-notice', () => $('detail-actions').hidden ? $('game-detail-title') : $('detail-menu-button'));
const coverPicker = setupCoverPicker({$, privateRequest, readJSON, workspaceSession, activeSession,
  publish: (context, id, record, kind) => {
    if (!activeSession(context)) return;
    if (kind === 'background') return gameDetail.publish(context, id, record, kind);
    const previous = coverPreferences.get(id);
    if ((previous ? preferenceOrder(previous) : coverSnapshotRevision) > preferenceOrder(record)) return;
    coverPreferences.set(id, record);
    if ((previous?.selected ?? 'automatic') !== record.selected) refreshCoverThumbnail?.(id);
    gameDetail.publish(context, id, record, kind);
  }, notify: detailNotice,
});
const identifyPicker = setupIdentifyPicker({$});
const gameDetail = setupGameDetail({$, platforms, activeSession, workspaceSession, privateRequest, readJSON, coverPicker, identifyPicker, notice: detailNotice});

function request(path, {method = 'GET', body, context, sessionId = context?.id, cancel, timeout = 8000} = {}) {
  const signal = AbortSignal.any([AbortSignal.timeout(timeout), context?.controller.signal, cancel].filter(Boolean));
  const headers = method === 'GET' ? {} : {'X-Games-Request': '1'};
  if (sessionId) headers['X-Games-Session'] = sessionId;
  if (body !== undefined) headers['Content-Type'] = 'application/json';
  return fetch(path, {method, headers, body: JSON.stringify(body), signal, cache: 'no-store', credentials: 'same-origin', redirect: 'error'});
}

function activeSession(context) {
  if (!context || session !== context) return false;
  if (context.expiresAt > Date.now()) return true;
  clearSession(true);
  return false;
}

function workspaceSession() {
  const context = session;
  if (activeSession(context) && context.ready && !$('private-shell').hidden && !signOutBlocks(context)) return context;
}

function unauthorized(context, status) {
  if (status !== 401 || !activeSession(context)) return false;
  clearSession(true);
  return true;
}

async function privateRequest(context, path, options) {
  if (!activeSession(context)) throw new Error('Inactive session');
  const response = await request(path, {...options, context});
  unauthorized(context, response.status);
  if (!activeSession(context)) throw new Error('Inactive session');
  return response;
}

async function getJSON(context, path, maxBytes) {
  const data = await readJSON(await privateRequest(context, path), maxBytes);
  if (!activeSession(context)) throw new Error('Inactive session');
  return data;
}

async function readJSON(response, maxBytes) {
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

function observeCovers(context) {
  const controller = new AbortController();
  const slots = new Map();
  const byIcon = new WeakMap();
  const ready = [];
  let active = 0;
  async function load({slot, request}) {
    const {id, icon} = slot;
    const signal = AbortSignal.any([controller.signal, request.signal, context.controller.signal]);
    try {
      if (signal.aborted || !activeSession(context)) return;
      const selected = coverPreferences.get(id)?.selected ?? 'automatic';
      const fetchImage = choice => loadCoverImage({context, request: privateRequest, id, selected: choice, signal});
      let image = selected === 'automatic' && !coversEnabled ? undefined : await fetchImage(selected);
      if (!image && selected !== 'automatic' && coversEnabled && !signal.aborted && activeSession(context)) image = await fetchImage('automatic');
      if (image && !signal.aborted && activeSession(context)) {
        icon.append(image);
        icon.classList.add('has-cover');
      }
    } finally {
      active--;
      pump();
    }
  }
  function pump() {
    while (!controller.signal.aborted && active < 4 && ready.length) {
      const entry = ready.shift();
      if (entry.request.signal.aborted) continue;
      active++;
      void load(entry);
    }
  }
  function enqueue(slot) {
    slot.request?.abort();
    slot.request = new AbortController();
    slot.icon.querySelector('img')?.remove();
    slot.icon.classList.remove('has-cover');
    ready.push({slot, request: slot.request});
  }
  const observer = new IntersectionObserver((entries) => {
    for (const {target, isIntersecting} of entries) {
      if (!isIntersecting || controller.signal.aborted) continue;
      observer.unobserve(target);
      enqueue(byIcon.get(target));
    }
    pump();
  }, {rootMargin: '160px'});
  cancelCoverRender = () => {
    controller.abort();
    observer.disconnect();
    ready.length = 0;
  };
  refreshCoverThumbnail = id => {
    const slot = slots.get(id);
    if (!slot?.request) return;
    enqueue(slot);
    pump();
  };
  return (icon, id) => {
    const slot = {icon, id};
    slots.set(id, slot);
    byIcon.set(icon, slot);
    icon.classList.add('cover-slot');
    observer.observe(icon);
  };
}

function renderGames() {
  cancelCoverRender?.();
  cancelCoverRender = undefined;
  refreshCoverThumbnail = undefined;
  const list = $('games');
  list.replaceChildren();
  list.hidden = true;
  if (!games) return;
  const query = $('search').value.trim().toLowerCase();
  const platform = $('platform').value;
  const filtered = games.filter((g) => (!platform || g.platform === platform) && g.title.toLowerCase().includes(query));
  const count = filtered.length;
  $('library-status').hidden = !count;
  $('library-status').textContent = count ? `${count.toLocaleString()} ${count === 1 ? 'game' : 'games'}${count === games.length ? '' : ` of ${games.length.toLocaleString()}`}` : '';
  libraryNotice(games.length === 0 ? 'Your library is empty. Add supported files to the server folder, then refresh.' :
    count === 0 ? 'No games match your search and platform filters.' : '');
  if (!count) return;
  list.hidden = false;
  const rows = document.createDocumentFragment();
  const observeCover = (coversEnabled || coverPreferencesEnabled) && session ? observeCovers(session) : null;
  for (const game of filtered) {
    const row = document.createElement('li');
    const icon = document.createElement('span');
    icon.className = `game-icon ${game.platform}`;
    icon.setAttribute('aria-hidden', 'true');
    icon.textContent = platformMark(game.platform);
    if (observeCover && artworkID(game.id)) observeCover(icon, game.id);
    const title = document.createElement('strong');
    title.textContent = game.title;
    const badge = document.createElement('span');
    badge.className = 'badge';
    badge.textContent = platforms.get(game.platform);
    const link = document.createElement('a');
    link.href = gamePath(game.id);
    link.setAttribute('aria-label', game.title);
    link.setAttribute('aria-description', badge.textContent);
    link.append(icon, title, badge);
    row.append(link);
    rows.append(row);
  }
  list.append(rows);
}

function renderGameDetail(focus = false) {
  const id = routeGameID();
  if (id === undefined || $('game-detail').hidden) return;
  gameDetail.show({id, game: games?.find(game => game.id === id), context: session, loading: games === null && !libraryFailed,
    failed: libraryFailed, focus, cover: coverPreferences.get(id)?.selected ?? 'automatic',
    capabilities: {cover: coversEnabled, background: backgroundsEnabled, coverEdit: coverPreferencesEnabled, backgroundEdit: backgroundPreferencesEnabled}});
}

async function loadLibrary() {
  const context = session;
  if (!context) return;
  const generation = ++libraryGeneration;
  const refresh = $('refresh');
  refresh.disabled = $('search').disabled = $('platform').disabled = true;
  libraryNotice();
  $('library-status').hidden = false;
  $('library-status').textContent = 'Loading library…';
  games = null;
  libraryFailed = false;
  renderGames();
  try {
    const response = await privateRequest(context, '/api/v1/library?include=nes');
    const items = validateCatalog(await readJSON(response, maxCatalogBytes));
    if (generation !== libraryGeneration || !activeSession(context)) return;
    const supportsPreferences = response.headers.get('X-Games-Cover-Preferences') === '1';
    let preferences;
    if (supportsPreferences) {
      try {
        const snapshot = await privateRequest(context, '/api/v1/cover-preferences');
        preferences = catalogCoverPreferences(snapshot, await readJSON(snapshot, 8 << 20));
      } catch {
        // A failed batch read does not hide the library or prevent exact reads.
        // Keep the last confirmed choices for this account, if available.
      }
    }
    if (generation !== libraryGeneration || !activeSession(context)) return;
    coversEnabled = response.headers.get('X-Games-Covers') === '1';
    coverPreferencesEnabled = supportsPreferences;
    backgroundsEnabled = response.headers.get('X-Games-Backgrounds') === '1';
    backgroundPreferencesEnabled = response.headers.get('X-Games-Background-Preferences') === '1';
    if (!supportsPreferences) {
      coverPreferences.clear();
      coverSnapshotRevision = 0;
    } else if (preferences && preferences.revision >= coverSnapshotRevision) {
      const {records, revision} = preferences;
      for (const [id, current] of coverPreferences) {
        const incoming = records.get(id);
        if (preferenceOrder(current) > (incoming ? preferenceOrder(incoming) : revision)) records.set(id, current);
      }
      // Keep the watermark even for titles not in this catalog. A missing
      // record says it was absent from this account's entire snapshot.
      coverPreferences = records;
      coverSnapshotRevision = revision;
    }
    games = items;
    renderGames();
    renderGameDetail(document.activeElement === $('detail-back'));
    $('search').disabled = $('platform').disabled = false;
  } catch {
    if (generation !== libraryGeneration) return;
    $('library-status').hidden = true;
    libraryNotice('Library unavailable. Check the server folder or connection, then refresh.', true);
    libraryFailed = true;
    renderGameDetail();
  } finally {
    if (generation === libraryGeneration) refresh.disabled = false;
  }
}

async function loadVersion(manual = false) {
  const context = session;
  if (!context || (manual && $('check').disabled)) return;
  $('check').disabled = true;
  $('version').textContent = 'Checking…';
  versionNotice();
  try {
    const {version} = await getJSON(context, '/api/v1/version');
    if (typeof version !== 'string' || !/^\d+\.\d+\.\d+(?:[-+][\w.-]+)?$/.test(version)) throw new Error('Invalid version');
    if (context === session) $('version').textContent = version;
  } catch {
    if (context === session) $('version').textContent = 'Unavailable';
  } finally {
    if (context === session) {
      versionNotice($('version').textContent === 'Unavailable' ? 'Could not read the running server version.' : 'Update checking is unavailable. No release channel is configured.');
      $('check').disabled = false;
    }
  }
}

const upload = setupUpload({ $, platforms, getJSON, getAccount: refreshAccount, unauthorized, banner, identifyPicker, privateRequest, readJSON,
  workspaceSession, activeSession, onImported: () => {
  $('search').value = $('platform').value = '';
  void loadLibrary();
} });

function validateAccount(account) {
  if (typeof account?.username !== 'string' || !/^[a-z0-9_-]{3,64}$/.test(account.username) ||
      typeof account.admin !== 'boolean' || typeof account.canUpload !== 'boolean') throw new Error('Invalid account');
  return account;
}

function validateSession(data) {
  const {username, admin, canUpload} = validateAccount(data);
  const id = data.sessionId;
  if (typeof id !== 'string' || !/^[A-Za-z0-9_-]{43}$/.test(id) || typeof data.expiresAt !== 'string' ||
      !/^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?Z$/.test(data.expiresAt)) throw new Error('Invalid session');
  const expiresAt = Date.parse(data.expiresAt);
  if (!Number.isFinite(expiresAt) || expiresAt <= Date.now()) throw new Error('Invalid session');
  return {id, expiresAt, account: {username, admin, canUpload}};
}

function verifySession(context, data) {
  const {id, expiresAt, account} = validateSession(data);
  if (id !== context.id || account.username !== context.account.username || account.admin !== context.account.admin) {
    throw new Error('Session changed');
  }
  if (expiresAt < context.expiresAt) {
    context.expiresAt = expiresAt;
    scheduleExpiry(context);
  }
  return account;
}

async function refreshAccount(context) {
  const data = await getJSON(context, '/api/v1/auth/session');
  try {
    return verifySession(context, data);
  } catch (error) {
    if (activeSession(context)) clearSession(true);
    throw error;
  }
}

const igdbPath = '/api/v1/settings/igdb';
const igdbSources = new Set(['none', 'environment', 'saved']);
let igdbSource;
let igdbBusy = false;

function updateIGDBSave() {
  $('igdb-save').disabled = !$('igdb-client-id').value.trim() || !$('igdb-client-secret').value.trim();
}

function clearIGDBDraft() {
  $('igdb-form').reset();
  updateIGDBSave();
}

function renderIGDB(method) {
  const status = $('igdb-status');
  const state = igdbBusy || !igdbSource ? 'unknown' : igdbSource === 'none' ? 'disconnected' : 'connected';
  status.dataset.state = state;
  status.textContent = igdbBusy ? (method === 'PUT' ? 'Testing…' : method === 'DELETE' ? 'Disconnecting…' : 'Checking…') :
    state === 'connected' ? 'Connected' : state === 'disconnected' ? 'Not connected' : 'Status unknown';
  $('igdb-controls').disabled = igdbBusy || !igdbSource;
  $('igdb-refresh').setAttribute('aria-disabled', String(igdbBusy));
  $('igdb-disconnect').hidden = !igdbSource || igdbSource === 'none';
}

function resetIGDB() {
  igdbSource = undefined;
  igdbBusy = false;
  $('igdb-panel').hidden = true;
  clearIGDBDraft();
  igdbNotice();
  renderIGDB();
}

async function manageIGDB({context = session, method = 'GET', body} = {}) {
  if (!activeSession(context) || !context.account.admin || $('igdb-panel').hidden || igdbBusy) return;
  const writing = method !== 'GET';
  if (writing && (!igdbSource || $('settings').hidden || context !== workspaceSession())) return;
  const focus = document.activeElement;
  igdbBusy = true;
  if (writing) igdbNotice();
  renderIGDB(method);
  try {
    const response = await privateRequest(context, igdbPath, {method, body, timeout: 12000});
    if (!activeSession(context)) return;
    if (response.status === 403) {
      resetIGDB();
      if (workspaceSession() === context && !$('settings').hidden) $('settings-title').focus({preventScroll: true});
      return;
    }
    if (writing && response.status === 409) {
      igdbSource = undefined;
      clearIGDBDraft();
      igdbNotice('The IGDB connection changed in another session. Refresh IGDB status before trying again.', true);
      return;
    }
    if (response.status === 503) {
      igdbSource = undefined;
      igdbNotice('IGDB settings storage is unavailable. Refresh IGDB status before trying again.', true);
      return;
    }
    if (method === 'PUT' && response.status === 400) {
      igdbNotice('The IGDB credentials were rejected. Check the Client ID and Client Secret.', true);
      return;
    }
    if (method === 'PUT' && response.status === 502) {
      igdbNotice('IGDB is unavailable. Try again later.', true);
      return;
    }
    const {configured, source} = await readJSON(response, 1024);
    if (!activeSession(context)) return;
    if (!igdbSources.has(source) || configured !== (source !== 'none') ||
        (method === 'PUT' && source !== 'saved') || (method === 'DELETE' && source !== 'none')) throw new Error('Invalid IGDB status');
    igdbSource = source;
    if (writing) clearIGDBDraft();
  } catch {
    if (!activeSession(context)) return;
    igdbSource = undefined;
    igdbNotice(writing ? 'Could not confirm the IGDB change. Refresh IGDB status before trying again.' :
      'Could not load IGDB configuration. Refresh IGDB status to try again.', true);
  } finally {
    if (activeSession(context)) {
      igdbBusy = false;
      renderIGDB();
      if (writing && !$('igdb-panel').hidden && !$('settings').hidden && !$('private-shell').hidden &&
          (document.activeElement === document.body ||
            (document.activeElement === focus && focus.matches(':disabled, [hidden]')))) {
        $('igdb-refresh').focus({preventScroll: true});
      }
    }
  }
}

$('igdb-refresh').addEventListener('click', () => {
  const context = workspaceSession();
  if (!context?.account.admin || $('settings').hidden || $('igdb-panel').hidden || igdbBusy) return;
  igdbNotice();
  void manageIGDB({context});
});

$('igdb-form').addEventListener('input', updateIGDBSave);
$('igdb-form').addEventListener('submit', (event) => {
  event.preventDefault();
  const context = workspaceSession();
  if (!context || $('igdb-controls').disabled || $('igdb-save').disabled || $('settings').hidden) return;
  void manageIGDB({context, method: 'PUT', body: {
    clientId: $('igdb-client-id').value,
    clientSecret: $('igdb-client-secret').value,
  }});
});

$('igdb-disconnect').addEventListener('click', () => {
  const context = workspaceSession();
  if (!context?.account.admin || $('settings').hidden || $('igdb-panel').hidden || igdbBusy || !igdbSource || igdbSource === 'none') return;
  if (window.confirm('Disconnect IGDB for this server? This removes any saved IGDB credentials and stops live IGDB searches. Existing game matches are kept.')) {
    void manageIGDB({context, method: 'DELETE'});
  }
});

let accountsBusy = false;
function setAccountsBusy(busy) {
  accountsBusy = busy;
  $('create-controls').disabled = $('refresh-accounts').disabled = busy;
  for (const control of $('account-list').querySelectorAll('input')) control.disabled = busy;
}

function renderAccounts(context, accounts) {
  $('account-list').replaceChildren(...accounts.map((account) => {
    const row = document.createElement('li');
    const name = document.createElement('strong');
    name.textContent = account.username;
    row.append(name);
    if (account.admin) {
      row.append(account.canUpload ? 'Administrator · Uploads allowed' : 'Administrator');
    } else {
      const label = document.createElement('label');
      label.className = 'account-option';
      const toggle = document.createElement('input');
      toggle.type = 'checkbox';
      toggle.checked = account.canUpload;
      toggle.setAttribute('aria-label', `Allow uploads for ${account.username}`);
      toggle.addEventListener('change', () => {
        const canUpload = toggle.checked;
        toggle.checked = account.canUpload;
        void manageAccounts(`/api/v1/accounts/${encodeURIComponent(account.username)}`, 'PATCH', {canUpload}, account.username, context);
      });
      label.append(toggle, 'Allow uploads');
      row.append(label);
    }
    return row;
  }));
  setAccountsBusy(accountsBusy);
}

async function manageAccounts(path, method, body, username, context = session) {
  if (!activeSession(context) || !context.account.admin || accountsBusy || (method && context !== workspaceSession())) return;
  setAccountsBusy(true);
  accountNotice();
  let confirmed = '';
  try {
    if (method) {
      const response = await privateRequest(context, path, {method, body});
      if (response.status === 409) {
        const {error} = await response.json();
        if (!activeSession(context)) return;
        const message = {
          account_exists: 'That username already exists.',
          account_update_busy: 'Another account change is in progress. Try again shortly.',
          account_limit: 'The server has reached its account limit.',
        };
        if (Object.hasOwn(message, error)) {
          accountNotice(message[error], true);
          return;
        }
      }
      if (response.status !== (method === 'POST' ? 201 : 200)) throw new Error('Account change failed');
      const updated = validateAccount(await readJSON(response));
      if (!activeSession(context)) return;
      if (updated.username !== username || updated.admin || updated.canUpload !== body.canUpload) throw new Error('Unexpected account');
      confirmed = method === 'POST' ? `Created ${username}.` : `Upload permission updated for ${username}.`;
      if (method === 'POST') $('create-account').reset();
    }
    const {accounts} = await getJSON(context, '/api/v1/accounts');
    if (context !== session) return;
    if (!Array.isArray(accounts)) throw new Error('Invalid accounts');
    renderAccounts(context, accounts.map(validateAccount));
    accountNotice(confirmed);
  } catch {
    if (context !== session) return;
    if (confirmed) $('account-list').replaceChildren();
    accountNotice(confirmed ? `${confirmed} Could not refresh the account list.` : method ?
      'Could not confirm the account change. Refresh accounts before retrying.' : 'Could not load accounts. Try refreshing the list.', true);
  } finally {
    if (context === session) {
      setAccountsBusy(false);
      if (method && !$('settings').hidden && document.activeElement === document.body) $('accounts-title').focus({preventScroll: true});
    }
  }
}

function clearSession(moveFocus = false) {
  const previous = session;
  session = undefined;
  $('private-shell').hidden = true;
  $('sign-in').hidden = false;
  clearTimeout(previous?.expiryTimer);
  previous?.controller.abort();
  libraryGeneration++;
  coverPicker.close(false);
  identifyPicker.close();
  gameDetail.clear();
  coversEnabled = coverPreferencesEnabled = false;
  backgroundsEnabled = backgroundPreferencesEnabled = libraryFailed = false;
  lastDetailID = undefined;
  coverPreferences.clear();
  coverSnapshotRevision = 0;
  games = null;
  renderGames();
  $('search').value = $('platform').value = '';
  $('refresh').disabled = $('search').disabled = $('platform').disabled = true;
  $('library-status').textContent = '';
  libraryNotice();
  $('version').textContent = 'Checking…';
  $('check').disabled = true;
  versionNotice();
  upload.reset();
  resetIGDB();
  $('account-list').replaceChildren();
  $('create-account').reset();
  $('accounts-panel').hidden = true;
  setAccountsBusy(false);
  accountNotice();
  $('login-form').reset();
  loginNotice();
  if (moveFocus) $('sign-in-title').focus();
}

function scheduleExpiry(context) {
  clearTimeout(context.expiryTimer);
  // Browser timers are signed 32-bit; check the actual deadline after waking.
  context.expiryTimer = setTimeout(() => {
    if (activeSession(context)) scheduleExpiry(context);
  }, Math.max(0, Math.min(2 ** 31 - 1, context.expiresAt - Date.now())));
}

function holdSignOut(id) {
  if (pendingSignOut) return;
  $('login-controls').disabled = true;
  clearSession(true);
  pendingSignOut = {id, busy: false};
}

function showUnconfirmedSignOut(durable) {
  loginNotice(durable ? 'The server did not confirm sign-out. Retry before leaving a shared device.' :
    'The server did not confirm sign-out, and this browser could not save the request. Keep this tab open and retry before leaving a shared device.', true);
  retrySignOut.hidden = false;
}

function signOutBlocks(context) {
  if (accountEntryBlocked()) return true;
  try {
    if (localStorage.getItem(signOutKey(context.id)) === null) return false;
  } catch {
    signOutStorageUnreadable = true;
    $('login-controls').disabled = true;
    clearSession(true);
    loginNotice('Games could not check for a pending sign-out. Allow site storage and reload to continue.', true);
    return true;
  }
  holdSignOut(context.id);
  showUnconfirmedSignOut(true);
  return true;
}

async function finishSignOut() {
  const intent = pendingSignOut;
  if (!intent || intent.busy) return;
  retrySignOut.hidden = true;
  if (document.activeElement === document.body) $('sign-in-title').focus();
  intent.busy = true;
  const key = signOutKey(intent.id);
  let durable = false;
  try {
    // The binding ID is not the HttpOnly credential. Independent keys prevent
    // a stale tab from overwriting or deleting another session's intent.
    localStorage.setItem(key, '1');
    durable = localStorage.getItem(key) === '1';
  } catch { /* Still attempt server revocation; don't claim it if unconfirmed. */ }
  try {
    const response = await request('/api/v1/auth/logout', {method: 'POST', sessionId: intent.id});
    if (response.status === 204) {
      try { localStorage.removeItem(key); } catch { /* A stale marker cannot match a new session. */ }
      sessionChanges.postMessage('changed');
      loginNotice();
    } else if (response.status === 401 && (await response.json()).error === 'authentication_required') {
      // A peer replaced the cookie. Leave that session alone, and leave the
      // marker in place in case the initiating cookie is presented again.
      loginNotice('The browser session changed. Reload to continue with the current session.', true);
    } else throw new Error('Sign-out unconfirmed');
    pendingSignOut = undefined;
    $('login-controls').disabled = false;
  } catch {
    showUnconfirmedSignOut(durable);
  } finally {
    intent.busy = false;
  }
}

function revalidateWorkspace(context, restart = false) {
  if (!activeSession(context) || signOutBlocks(context)) return Promise.resolve(false);
  const previous = context.validation;
  if (!restart && previous && !previous.done && !previous.suspended) return previous.result;
  const shell = $('private-shell');
  const focus = previous && !previous.done ? previous.focus : document.activeElement;
  coverPicker.suspend();
  identifyPicker.suspend();
  gameDetail.closeMenu();
  shell.hidden = true;
  const check = {focus, done: false};
  context.validation = check;
  check.result = (async () => {
    try {
      const data = await readJSON(await request('/api/v1/auth/session', {context}));
      if (!activeSession(context)) return false;
      if (context.validation !== check) return context.validation.result;
      if (signOutBlocks(context)) return false;
      verifySession(context, data);
      if (context.ready && !document.hidden && !check.suspended) {
        shell.hidden = false;
        if (!$('game-detail').hidden) coverPicker.resume(context);
        identifyPicker.resume();
        if (document.activeElement === document.body && shell.contains(focus)) focus.focus({preventScroll: true});
      }
      return true;
    } catch {
      if (!activeSession(context)) return false;
      if (context.validation !== check) return context.validation.result;
      clearSession(true);
      return false;
    } finally {
      check.done = true;
      check.focus = null;
    }
  })();
  return check.result;
}

async function startSession(details, moveFocus) {
  if (signOutBlocks(details)) return;
  const context = session = {...details, controller: new AbortController()};
  scheduleExpiry(context);
  // A concurrent login can replace the cookie before this response is read.
  if (!await revalidateWorkspace(context) || !activeSession(context) || signOutBlocks(context)) return;
  context.ready = true;
  $('login-form').reset();
  loginNotice();
  $('sign-in').hidden = true;
  $('private-shell').hidden = document.hidden || context.validation.suspended || !context.validation.done;
  $('accounts-panel').hidden = !context.account.admin;
  $('igdb-panel').hidden = !context.account.admin;
  navigate(moveFocus);
  void loadLibrary();
  void loadVersion();
}

function navigate(moveFocus = false) {
  if (!activeSession(session) || !session.ready) return;
  const navigation = ['library', 'add-games', 'settings'];
  const screens = [...navigation, 'game-detail'];
  const hash = location.hash.slice(1);
  const detailID = routeGameID();
  const destination = detailID !== undefined ? 'game-detail' : navigation.includes(hash) ? hash : 'library';
  const leavingDetail = destination !== 'game-detail' && !$('game-detail').hidden;
  const enteringDetail = destination === 'game-detail' && $('game-detail').hidden;
  if (destination !== 'add-games' && !$('add-games').hidden) identifyPicker.close();
  if (destination !== 'game-detail') {
    coverPicker.leave();
    gameDetail.clear();
  }
  for (const id of screens) $(id).hidden = id !== destination;
  for (const id of navigation) {
    const link = document.querySelector(`a[href="#${id}"]`);
    if (id === destination) link.setAttribute('aria-current', 'page');
    else if (id === 'library' && destination === 'game-detail') link.setAttribute('aria-current', 'location');
    else link.removeAttribute('aria-current');
  }
  if (destination === 'add-games') void upload.load(session);
  if (destination === 'settings' && session.account.admin) {
    void manageAccounts();
    void manageIGDB();
  } else {
    clearIGDBDraft();
  }
  if (destination === 'game-detail') {
    if ((enteringDetail || lastDetailID !== detailID) && moveFocus) window.scrollTo(0, 0);
    lastDetailID = detailID;
    renderGameDetail(moveFocus);
    if (workspaceSession()) coverPicker.resume(session);
  } else if (moveFocus) {
    const previousGame = destination === 'library' && leavingDetail && [...$('games').querySelectorAll('a')].find(link => link.hash === gamePath(lastDetailID));
    (previousGame || $(`${destination}-title`)).focus();
  }
}

$('search').addEventListener('input', renderGames);
$('platform').addEventListener('change', renderGames);
$('refresh').addEventListener('click', loadLibrary);
$('check').addEventListener('click', () => loadVersion(true));
window.addEventListener('hashchange', () => navigate(true));
const checkForeground = () => { if (!document.hidden && session) void revalidateWorkspace(session); };
const suspendWorkspace = () => {
  coverPicker.suspend();
  identifyPicker.suspend();
  gameDetail.closeMenu();
  $('private-shell').hidden = true;
  if (session?.validation) session.validation.suspended = true;
};
window.addEventListener('focus', checkForeground);
window.addEventListener('pageshow', (event) => { if (event.persisted) checkForeground(); });
window.addEventListener('pagehide', () => {
  clearIGDBDraft();
  suspendWorkspace();
});
document.addEventListener('visibilitychange', () => {
  if (document.hidden) suspendWorkspace();
  else checkForeground();
});
sessionChanges.addEventListener('message', (event) => {
  // The notification carries no account, session or workspace data. A newer
  // notification supersedes any validation already in flight.
  if (event.data === 'changed' && session) void revalidateWorkspace(session, true);
});
window.addEventListener('storage', (event) => {
  if (session && event.key === signOutKey(session.id) && event.newValue === '1') {
    holdSignOut(session.id);
    showUnconfirmedSignOut(true);
  }
});

$('refresh-accounts').addEventListener('click', () => manageAccounts());
$('create-account').addEventListener('submit', (event) => {
  event.preventDefault();
  const context = workspaceSession();
  if (!context?.account.admin || accountsBusy) return;
  const username = $('account-username').value.toLowerCase();
  const password = $('account-password').value;
  const bytes = new TextEncoder().encode(password).length;
  if (bytes < 12 || bytes > 256) {
    accountNotice('Use a password of 12–256 UTF-8 bytes.', true);
    $('account-password').focus();
    return;
  }
  $('account-password').value = '';
  void manageAccounts('/api/v1/accounts', 'POST', {username, password, canUpload: $('account-upload').checked}, username, context);
});

function showAccountEntry(setup) {
  $('setup-form').hidden = !setup;
  $('setup-controls').disabled = !setup;
  $('login-form').hidden = setup;
  $('login-controls').disabled = setup;
  $('sign-in-title').textContent = setup ? 'Create your first account' : 'Sign in';
}

const setupPath = '/api/v1/auth/setup';
const accountStorageMessage = 'Games accounts are unavailable. Check the server logs and account volume configuration.';
const operatorSetupMessage = 'First-run setup is restricted on this server. Ask the server operator to create the administrator account.';

async function checkSetup() {
  const response = await request(setupPath);
  if (response.status === 503) throw new Error(accountStorageMessage);
  if (response.status === 403 && (await response.json()).error === 'setup_requires_operator') throw new Error(operatorSetupMessage);
  const data = await readJSON(response);
  if (typeof data?.required !== 'boolean') throw new Error('Invalid setup status');
  return data.required;
}

$('setup-form').addEventListener('submit', async (event) => {
  event.preventDefault();
  const controls = $('setup-controls');
  if (controls.disabled || session) return;
  const username = $('setup-username').value.toLowerCase();
  const password = $('setup-password').value;
  if (password !== $('setup-confirm').value) {
    loginNotice('Passwords do not match.', true);
    $('setup-confirm').focus();
    return;
  }
  const bytes = new TextEncoder().encode(password).length;
  if (bytes < 12 || bytes > 256) {
    loginNotice('Use a password of 12–256 UTF-8 bytes.', true);
    $('setup-password').focus();
    return;
  }
  controls.disabled = true;
  $('setup-password').value = $('setup-confirm').value = '';
  loginNotice();
  let retryAllowed = true;
  const signInAfterSetup = (message) => {
    $('setup-form').reset();
    showAccountEntry(false);
    $('login-username').value = username;
    loginNotice(message);
    $('login-password').focus();
  };
  try {
    const response = await request(setupPath, {method: 'POST', body: {username, password}});
    if (response.status === 409) {
      if (!await checkSetup()) signInAfterSetup('First-run setup is complete. Sign in to continue.');
      else loginNotice('Account setup is in progress. Try again shortly.', true);
      return;
    }
    if (response.status === 400) {
      loginNotice('Use a valid username and a password of 12–256 UTF-8 bytes.', true);
      return;
    }
    if (response.status !== 201) throw new Error('Account creation unconfirmed');
    const created = validateAccount(await readJSON(response));
    if (created.username !== username || !created.admin || !created.canUpload) throw new Error('Unexpected administrator');
    signInAfterSetup('Administrator account created. Sign in to continue.');
  } catch {
    const required = await checkSetup().catch(() => undefined);
    if (required === false) signInAfterSetup('First-run setup is complete. Sign in to continue.');
    else if (required === true) loginNotice('Could not create the account. Check the server logs before trying again.', true);
    else {
      retryAllowed = false;
      loginNotice('Could not confirm account creation. Reload Games to check setup before trying again.', true);
    }
  } finally {
    if (retryAllowed && !$('setup-form').hidden) {
      controls.disabled = false;
      $('setup-password').focus();
    }
  }
});

$('login-form').addEventListener('submit', async (event) => {
  event.preventDefault();
  const controls = $('login-controls');
  if (controls.disabled || session) return;
  const username = $('login-username').value;
  const password = $('login-password').value;
  $('login-password').value = '';
  controls.disabled = true;
  loginNotice();
  try {
    const response = await request('/api/v1/auth/login', {method: 'POST', body: {username, password}});
    if (response.status === 401) {
      const {error} = await response.json();
      loginNotice(error === 'authentication_required' ?
        'Another tab has an active session. Reload to continue, or sign out there before switching accounts.' :
        'Incorrect username or password.', true);
    } else if (response.status === 429) loginNotice('Too many sign-in attempts. Try again later.', true);
    else if (response.status === 503) loginNotice(accountStorageMessage, true);
    else {
      if (response.ok) sessionChanges.postMessage('changed');
      await startSession(validateSession(await readJSON(response)), true);
    }
  } catch {
    loginNotice('Could not sign in. Check the server connection and try again.', true);
  } finally {
    if (!accountEntryBlocked()) {
      controls.disabled = false;
      if (!session) $('login-password').focus();
    }
  }
});

$('logout').addEventListener('click', () => {
  const context = session;
  // An explicit logout is still permitted when browser storage just failed.
  if (!activeSession(context) || !context.ready || $('private-shell').hidden) return;
  holdSignOut(context.id);
  void finishSignOut();
});
retrySignOut.addEventListener('click', finishSignOut);

async function restoreSession() {
  try {
    const response = await request('/api/v1/auth/session');
    if (response.status === 401) showAccountEntry(await checkSetup());
    else {
      await startSession(validateSession(await readJSON(response)), false);
      if (pendingSignOut) await finishSignOut();
    }
  } catch (error) {
    loginNotice([accountStorageMessage, operatorSetupMessage].includes(error.message) ? error.message : 'Could not check your session. Sign in to try again.', true);
  } finally {
    if ($('setup-form').hidden && !accountEntryBlocked()) $('login-controls').disabled = false;
  }
}

void restoreSession();
