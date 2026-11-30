import {loadCoverImage, preferenceOrder, readArtworkPreference} from './cover-picker.js';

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

export function setupGameDetail({$, platforms, activeSession, workspaceSession, privateRequest, readJSON, coverPicker, notice}) {
  const menu = $('detail-menu');
  const trigger = $('detail-menu-button');
  const actions = $('detail-actions');
  let view;

  function paintMetadata(data, game, state) {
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
    view?.controller.abort();
    view = undefined;
    notice();
    $('detail-content').hidden = true;
    $('detail-state').hidden = true;
    $('game-detail-title').textContent = '';
    $('detail-cover').replaceChildren();
    $('detail-background').replaceChildren();
    $('detail-description').textContent = '';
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
        const response = await privateRequest(context, `/api/v1/game-details/${encodeURIComponent(id)}`, {cancel: signal});
        const data = response.status === 404 ? null : await readJSON(response, maxMetadataPayload);
        if (live(current)) paintMetadata(data, game);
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
  for (const kind of ['cover', 'background']) {
    $(`detail-edit-${kind}`).addEventListener('click', () => {
      if (!view || !live(view)) return;
      closeMenu(true);
      coverPicker.open(view.game, platforms.get(view.game.platform), trigger, kind);
    });
  }
  return {show, clear, publish, closeMenu};
}
