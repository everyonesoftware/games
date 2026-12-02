import {loadCoverImage, preferenceOrder, readArtworkPreference} from './cover-picker.js';
import {maxMatchPayload} from './identify-picker.js';

export const gamePath = id => `#game/${encodeURIComponent(id)}`;
export const routeGameID = () => {
  if (!location.hash.startsWith('#game/')) return;
  try { return decodeURIComponent(location.hash.slice(6)); } catch { return ''; }
};
export const artworkID = id => /^(?:upload-)?[a-f0-9]{64}$/.test(id);
export const platformMark = platform => ({nes: '8', snes: '16', psx: 'CD', gba: '32'})[platform];
const dateFormat = new Intl.DateTimeFormat(undefined, {dateStyle: 'medium', timeZone: 'UTC'});
// Allow worst-case JSON escaping of the server's bounded metadata fields.
const maxMetadataPayload = 128 << 10;
const text = (value, max) => typeof value === 'string' && value.length <= max && value.trim() ? value : '';

export function setupGameDetail({$, platforms, activeSession, workspaceSession, privateRequest, readJSON, coverPicker, identifyPicker, notice}) {
  const menu = $('detail-menu');
  const trigger = $('detail-menu-button');
  const actions = $('detail-actions');
  const identify = $('detail-identify');
  let view;

  function paintMetadata(data, game, state) {
    const match = text(data?.matchedTitle, 960);
    $('game-detail-title').textContent = match || game.title;
    $('detail-match').textContent = match;
    $('detail-match-label').textContent = data?.source === 'IGDB' ? 'IGDB match' : 'Database match';
    $('detail-match-label').hidden = $('detail-match').hidden = !match;
    const description = text(data?.description, 12000);
    $('detail-description').textContent = description || (state === 'loading' ? 'Loading game metadata…' :
      state === 'error' ? 'Game metadata is temporarily unavailable.' : 'No description available.');
    const labels = Array.isArray(data?.platforms) ? data.platforms.slice(0, 32).map(value => text(value, 160)).filter(Boolean) : [];
    const platform = platforms.get(game.platform);
    $('detail-platforms').textContent = labels.length ? labels.join(', ') : platform;
    const developer = text(data?.developer, 256);
    $('detail-developer').textContent = developer;
    $('detail-developer-label').hidden = $('detail-developer').hidden = !developer;
    const releases = $('detail-releases');
    releases.replaceChildren();
    for (const release of Array.isArray(data?.releases) ? data.releases.slice(0, 32) : []) {
      const label = text(release?.label, 240);
      if (!label || typeof release.date !== 'string' || !/^\d{4}-\d{2}-\d{2}$/.test(release.date)) continue;
      const date = new Date(release.date);
      if (!Number.isFinite(+date) || date.toISOString().slice(0, 10) !== release.date) continue;
      const row = document.createElement('div');
      row.className = 'detail-release';
      const name = document.createElement('span');
      name.textContent = label;
      const time = document.createElement('time');
      time.dateTime = release.date;
      time.textContent = dateFormat.format(date);
      row.append(name, time);
      releases.append(row);
    }
    if (!releases.childElementCount) releases.textContent = state === 'loading' ? 'Loading…' : state === 'error' ? 'Unavailable' : 'No release dates available.';
  }

  const live = current => view === current && !current.controller.signal.aborted && activeSession(current.context);
  const detailPath = id => `/api/v1/game-details/${encodeURIComponent(id)}`;
  function paintArt(current, kind, selected, enabled) {
    const old = current.art[kind];
    if (old?.selected === selected && old.enabled === enabled) return;
    old?.controller.abort();
    const controller = new AbortController();
    current.art[kind] = {controller, selected, enabled};
    const signal = AbortSignal.any([controller.signal, current.controller.signal]);
    const holder = $(`detail-${kind}`);
    holder.querySelector('img')?.remove();
    holder.classList.remove('has-cover');
    const load = choice => loadCoverImage({context: current.context, request: privateRequest, id: current.game.id, kind, selected: choice, signal});
    void (async () => {
      let image = selected === 'automatic' && !enabled ? undefined : await load(selected);
      if (!image && selected !== 'automatic' && enabled && !signal.aborted && live(current)) image = await load('automatic');
      if (image && !signal.aborted && live(current)) {
        holder.append(image);
        holder.classList.add('has-cover');
      }
    })();
  }

  function publish(context, id, record, kind) {
    if (view?.game.id !== id || view.context !== context || !live(view)) return;
    if (kind === 'background') {
      if (view.background && preferenceOrder(view.background) > preferenceOrder(record)) return;
      view.background = record;
    }
    paintArt(view, kind, record.selected, view.capabilities[kind]);
  }

  function clear() {
    closeMenu();
    if (view) identifyPicker.close();
    view?.controller.abort();
    view = undefined;
    notice();
    $('detail-content').hidden = true;
    $('detail-state').hidden = true;
    $('game-detail-title').textContent = '';
    $('detail-cover').replaceChildren();
    $('detail-background').replaceChildren();
    $('detail-description').textContent = '';
    $('detail-match').textContent = '';
    $('detail-platforms').textContent = '';
    $('detail-platform-tag').textContent = '';
    $('detail-releases').replaceChildren();
    $('detail-developer').textContent = '';
  }

  function show({id, game, context, loading, failed, focus, capabilities, cover}) {
    if (view?.game.id === id && (loading || (game && view.game.title === game.title && view.game.platform === game.platform &&
      Object.keys(capabilities).every(key => capabilities[key] === view.capabilities[key])))) {
      if (!loading && artworkID(id)) paintArt(view, 'cover', cover, capabilities.cover);
      if (focus) $('game-detail-title').focus({preventScroll: true});
      return;
    }
    const hadView = Boolean(view);
    if (hadView) coverPicker.leave();
    clear();
    if (!game) {
      $('detail-state').hidden = false;
      $('detail-state').textContent = failed ? 'Could not load the library. Go back and try refreshing it.' : loading ? 'Loading game…' : 'This game is not in your library.';
      if (focus || hadView) $('detail-back').focus({preventScroll: true});
      return;
    }
    const current = view = {game, context, capabilities, controller: new AbortController(), art: {}};
    const {signal} = current.controller;
    $('detail-content').hidden = false;
    $('game-detail-title').textContent = game.title;
    $('detail-platform-tag').textContent = platforms.get(game.platform);
    const placeholder = document.createElement('span');
    placeholder.className = `game-icon ${game.platform}`;
    placeholder.textContent = platformMark(game.platform);
    $('detail-cover').classList.remove('has-cover');
    $('detail-cover').append(placeholder);
    const supported = artworkID(id);
    $('detail-edit-cover').hidden = !supported || !capabilities.coverEdit;
    $('detail-edit-background').hidden = !supported || !capabilities.backgroundEdit;
    identify.hidden = true;
    actions.hidden = $('detail-edit-cover').hidden && $('detail-edit-background').hidden;
    paintMetadata(null, game, 'loading');
    if (focus || hadView) $('game-detail-title').focus({preventScroll: true});
    if (supported) {
      paintArt(current, 'cover', cover, capabilities.cover);
      if (capabilities.backgroundEdit) {
        void readArtworkPreference({request: privateRequest, readJSON, context, id, kind: 'background', signal})
          .then(record => { if (live(current)) publish(context, id, record, 'background'); }, () => {
            if (live(current) && !current.background) paintArt(current, 'background', 'automatic', capabilities.background);
          });
      } else paintArt(current, 'background', 'automatic', capabilities.background);
    }
    void (async () => {
      try {
        const response = await privateRequest(context, `${detailPath(id)}?match=1`, {cancel: signal});
        const data = response.status === 404 ? null : await readJSON(response, maxMetadataPayload);
        if (live(current)) {
          paintMetadata(data, game);
          current.identifySource = response.headers.get('X-Games-Identify-Source') === 'IGDB' ? 'IGDB' : '';
          identify.hidden = response.headers.get('X-Games-Identify') !== '1';
          actions.hidden = items().length === 0;
        }
      } catch {
        if (live(current)) paintMetadata(null, game, 'error');
      }
    })();
  }

  function closeMenu(restore = false) {
    if (menu.hidden) return;
    trigger.setAttribute('aria-expanded', 'false');
    menu.hidden = true;
    if (restore) trigger.focus();
  }
  const items = () => [...menu.querySelectorAll('button:not([hidden])')];
  function openMenu(last = false) {
    const choices = items();
    if (!choices.length || !workspaceSession()) return;
    trigger.setAttribute('aria-expanded', 'true');
    menu.hidden = false;
    (last ? choices.at(-1) : choices[0]).focus();
  }
  trigger.addEventListener('click', () => menu.hidden ? openMenu() : closeMenu(true));
  trigger.addEventListener('keydown', event => {
    if (event.key !== 'ArrowUp' && event.key !== 'ArrowDown') return;
    event.preventDefault();
    openMenu(event.key === 'ArrowUp');
  });
  menu.addEventListener('keydown', event => {
    const choices = items();
    const index = choices.indexOf(event.target);
    switch (event.key) {
      case 'ArrowDown': choices[(index + 1) % choices.length].focus(); break;
      case 'ArrowUp': choices[(index - 1 + choices.length) % choices.length].focus(); break;
      case 'Home': choices[0].focus(); break;
      case 'End': choices.at(-1).focus(); break;
      case 'Escape': closeMenu(true); break;
      case 'Tab': if (!event.shiftKey) return; closeMenu(true); break;
      default: return;
    }
    event.preventDefault();
  });
  actions.addEventListener('focusout', event => { if (!actions.contains(event.relatedTarget)) closeMenu(); });
  document.addEventListener('click', event => { if (!actions.contains(event.target)) closeMenu(); });
  identify.addEventListener('click', () => {
    const current = view;
    if (!current || !live(current) || !workspaceSession() || identify.hidden) return;
    const {context, game} = current;
    const path = detailPath(game.id);
    const source = current.identifySource;
    closeMenu(true);
    identifyPicker.open({title: game.title, platform: platforms.get(game.platform), trigger,
      owns: () => live(current),
      active: () => live(current) && workspaceSession() === context,
      search: async (terms, cancel) => {
        const params = new URLSearchParams({q:terms});
        if (source) params.set('source', source);
        return readJSON(await privateRequest(context, `${path}/matches?${params}`, {cancel}), maxMatchPayload);
      },
      save: async (match, cancel) => {
        const operation = Array.from(crypto.getRandomValues(new Uint8Array(16)), byte => byte.toString(16).padStart(2,'0')).join('');
        let response;
        try {
          const body = {matchId:match.id, operation};
          if (source) body.source = source;
          response = await privateRequest(context, path, {method:'PUT', body, cancel});
          return await readJSON(response, maxMetadataPayload);
        } catch (error) {
          if ((response && !response.ok) || cancel.aborted || !live(current)) throw error;
          // A lost response is confirmed only by this write's operation,
          // not a previous selection of the same record.
          const reply = await privateRequest(context, `${path}?match=1`, {cancel});
          if (reply.headers.get('X-Games-Match-Id') !== match.id || reply.headers.get('X-Games-Match-Operation') !== operation ||
              (reply.headers.get('X-Games-Match-Source') ?? '') !== source) throw error;
          return readJSON(reply, maxMetadataPayload);
        }
      },
      applied: data => {
        paintMetadata(data, game);
        notice('Match updated. Game file and saves are unchanged.');
      },
    });
  });
  for (const kind of ['cover', 'background']) {
    $(`detail-edit-${kind}`).addEventListener('click', () => {
      if (!view || !live(view)) return;
      closeMenu(true);
      coverPicker.open(view.game, platforms.get(view.game.platform), trigger, kind);
    });
  }
  return {show, clear, publish, closeMenu};
}
