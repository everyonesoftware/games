const automatic = 'automatic';

const maxCustomImages = 8;
const suggestedRegions = new Map([
  ['suggestion:usa', 'North America'], ['suggestion:world', 'World'],
  ['suggestion:europe', 'Europe'], ['suggestion:japan', 'Japan'],
]);
const imagePath = (kind, id) => `/api/v1/${kind === 'background' ? 'backgrounds' : 'covers'}/${encodeURIComponent(id)}`;
const preferencePath = (kind, id) => `/api/v1/${kind}-preferences/${encodeURIComponent(id)}`;

function customSource(value) {
  // Require an explicit HTTPS authority before the browser normalizes a link.
  if (!/^https:\/\/[^/?#]+/i.test(value) || /[\s\u0000-\u001f\u007f\\]/u.test(value) ||
      /^https:\/\/[^/?#]*@/i.test(value) || /%(?![\da-f]{2})/i.test(value) || value.length > 2048) return;
  try {
    const url = new URL(value);
    if (url.protocol === 'https:' && !url.username && !url.password && url.origin !== location.origin && url.href.length <= 2048) return url;
  } catch { /* Not an absolute URL. */ }
}

function parsePreference(record) {
  if (!Number.isSafeInteger(record?.revision) || record.revision < 0 || !Array.isArray(record.urls) || record.urls.length > maxCustomImages ||
      record.urls.some(url => typeof url !== 'string' || !url || url.length > 2048) ||
      new Set(record.urls).size !== record.urls.length ||
      ![automatic, ...suggestedRegions.keys(), ...record.urls.map(url => `url:${url}`)].includes(record.selected)) {
    throw new Error('Invalid cover preferences');
  }
  return {selected: record.selected, urls: record.urls, revision: record.revision};
}

function coverReadRevision(response) {
  const value = response.headers.get('X-Games-Cover-Revision');
  if (!/^\d+$/.test(value ?? '') || !Number.isSafeInteger(Number(value))) throw new Error('Invalid cover snapshot revision');
  return Number(value);
}

export const preferenceOrder = record => record.observedRevision ?? record.revision;

export function catalogCoverPreferences(response, data) {
  if (!data?.games || typeof data.games !== 'object' || Array.isArray(data.games)) throw new Error('Invalid cover preferences');
  const revision = coverReadRevision(response);
  const records = new Map();
  for (const [id, value] of Object.entries(data.games)) {
    const record = parsePreference(value);
    if (!record.revision || record.revision > revision) throw new Error('Invalid cover snapshot');
    records.set(id, record);
  }
  return {revision, records};
}

async function decodedImage(src, signal) {
  signal.throwIfAborted();
  const image = new Image();
  image.alt = '';
  image.referrerPolicy = 'no-referrer';
  const stop = () => image.removeAttribute('src');
  signal.addEventListener('abort', stop, {once: true});
  try {
    image.src = src;
    await image.decode();
    signal.throwIfAborted();
    if (!image.naturalWidth || !image.naturalHeight) throw new Error('Missing image dimensions');
    return image;
  } catch (error) {
    stop();
    throw error;
  } finally {
    signal.removeEventListener('abort', stop);
  }
}

export async function loadCoverImage({context, request, id, selected = automatic, signal, kind = 'cover'}) {
  try {
    if (selected.startsWith('url:')) {
      const src = selected.slice(4);
      if (!customSource(src)) return;
      return await decodedImage(src, AbortSignal.any([signal, AbortSignal.timeout(8000)]));
    }
    const option = selected === automatic ? '' : `?option=${encodeURIComponent(selected)}`;
    const response = await request(context, imagePath(kind, id) + option, {cancel: signal, timeout: 13000});
    if (!response.ok || response.headers.get('Content-Type') !== 'image/png') return;
    const blob = await response.blob();
    signal.throwIfAborted();
    const url = URL.createObjectURL(blob);
    try {
      return await decodedImage(url, signal);
    } finally {
      URL.revokeObjectURL(url);
    }
  } catch {
    // Artwork errors should not prevent use of the library or picker.
  }
}

export async function readArtworkPreference({request, readJSON, context, id, kind, signal}) {
  const response = await request(context, preferencePath(kind, id), {cancel: signal});
  const record = parsePreference(await readJSON(response, 1 << 17));
  const observedRevision = coverReadRevision(response);
  if (record.revision > observedRevision) throw new Error('Invalid artwork snapshot');
  return record.revision === 0 ? {...record, observedRevision} : record;
}

const equalUrls = (a, b) => a.length === b.length && a.every((url, i) => url === b[i]);
const equalChoice = (a, b) => a.selected === b.selected && equalUrls(a.urls, b.urls);
const element = (tag, className, text = '') => {
  const node = document.createElement(tag);
  if (className) node.className = className;
  if (text) node.textContent = text;
  return node;
};

export function setupCoverPicker({$, privateRequest, readJSON, workspaceSession, activeSession, publish, notify}) {
  const dialog = $('cover-picker');
  const input = $('cover-image-url');
  const tiles = $('cover-tiles');
  const currentArt = $('cover-current-art');
  const saveButton = $('cover-save');
  let editing;
  const live = edit => editing === edit && activeSession(edit.context);

  function fieldMessage(text = '', error = false) {
    const status = $('cover-url-status');
    status.textContent = text;
    status.classList.toggle('cover-error', error);
    if (error) input.setAttribute('aria-invalid', 'true');
    else input.removeAttribute('aria-invalid');
  }

  function saveMessage(text = '', error = false) {
    const status = $('cover-save-status');
    status.textContent = text;
    status.classList.toggle('cover-error', error);
  }

  function displayName(edit, id) {
    if (id === automatic) return 'Automatic';
    if (id.startsWith('url:')) return 'Custom image';
    return edit.options.get(id) ?? suggestedRegions.get(id);
  }

  function fillArt(edit, holder, selected, {fallback = false, decoded} = {}) {
    holder.replaceChildren(element('span', 'cover-placeholder', 'No artwork'));
    if (decoded) {
      holder.replaceChildren(decoded);
      return;
    }
    const controller = new AbortController();
    const signal = AbortSignal.any([controller.signal, edit.controller.signal]);
    const load = choice => loadCoverImage({context: edit.context, request: privateRequest, id: edit.game.id, selected: choice, signal, kind: edit.kind});
    void (async () => {
      let image = await load(selected);
      if (!image && fallback && selected !== automatic && !signal.aborted && live(edit)) image = await load(automatic);
      if (image && !signal.aborted && live(edit)) holder.replaceChildren(image);
    })();
    return controller;
  }

  function renderCurrent(edit) {
    const selected = edit.saved.selected;
    if (edit.renderedCurrent !== selected) {
      edit.currentController?.abort();
      edit.currentController = fillArt(edit, currentArt, selected, {fallback: true});
      edit.renderedCurrent = selected;
    }
    $('cover-current-label').textContent = displayName(edit, selected);
    $('cover-current-mode').textContent = selected === automatic ? 'Automatically selected' : `Saved ${edit.kind} choice`;
  }

  function addTile(edit, id, decoded) {
    const cell = element('div', 'cover-cell');
    const label = element('label', 'cover-choice');
    const radio = element('input', 'cover-radio');
    radio.type = 'radio';
    radio.name = 'cover';
    radio.value = id;
    const tile = element('span', 'cover-tile');
    const art = element('span', 'cover-art');
    art.setAttribute('aria-hidden', 'true');
    const check = element('span', 'cover-check', '✓');
    check.setAttribute('aria-hidden', 'true');
    const caption = element('span', 'cover-caption');
    const title = element('strong');
    const note = element('small');
    caption.append(title, note);
    tile.append(art, check, caption);
    label.append(radio, tile);
    cell.append(label);
    let remove;
    if (id.startsWith('url:')) {
      const url = id.slice(4);
      const host = customSource(url)?.hostname;
      note.textContent = host ?? 'Image link unavailable';
      remove = element('button', 'cover-remove', '× Remove');
      remove.type = 'button';
      remove.addEventListener('click', () => removeImage(edit, url));
      cell.append(remove);
    } else {
      note.textContent = id === automatic ? 'Let Games choose' : suggestedRegions.get(id);
    }
    const artController = fillArt(edit, art, id, {decoded});
    return {cell, title, radio, remove, artController};
  }

  function renderChoices(edit, added) {
    const ids = [automatic, ...edit.options.keys()];
    const savedOrDraft = [edit.saved.selected, edit.draft.selected];
    for (const id of savedOrDraft) if (suggestedRegions.has(id) && !ids.includes(id)) ids.push(id);
    for (const url of edit.draft.urls) ids.push(`url:${url}`);
    const desired = new Set(ids);
    for (const [id, tile] of edit.tiles) {
      if (desired.has(id)) continue;
      tile.artController?.abort();
      tile.cell.remove();
      edit.tiles.delete(id);
    }
    let before = tiles.firstElementChild;
    let imageIndex = 0;
    for (const id of ids) {
      if (!edit.tiles.has(id)) edit.tiles.set(id, addTile(edit, id, added?.id === id ? added.image : undefined));
      const tile = edit.tiles.get(id);
      tile.title.textContent = displayName(edit, id);
      tile.radio.setAttribute('aria-label', tile.title.textContent);
      if (tile.remove) {
        imageIndex++;
        const host = customSource(id.slice(4))?.hostname;
        tile.radio.setAttribute('aria-label', `Custom image ${imageIndex}${host ? ` from ${host}` : ''}`);
        tile.remove.setAttribute('aria-label', `Remove custom image ${imageIndex}${host ? ` from ${host}` : ''}`);
      }
      if (tile.cell !== before) tiles.insertBefore(tile.cell, before);
      before = tile.cell.nextElementSibling;
    }
    $('cover-option-count').textContent = ids.length;
  }

  function update(edit) {
    const ready = Boolean(edit.saved);
    const locked = edit.busy || Boolean(edit.reconcile);
    const linksChanged = ready && !equalUrls(edit.saved.urls, edit.draft.urls);
    const choiceChanged = ready && edit.saved.selected !== edit.draft.selected;
    const blocked = !ready || locked || Boolean(edit.validation);
    input.disabled = !ready || locked;
    input.readOnly = Boolean(edit.validation);
    $('cover-add-image').disabled = blocked;
    $('cover-add-image').textContent = edit.validation ? 'Checking image…' : 'Add image';
    $('cover-close').disabled = $('cover-cancel').disabled = edit.busy && ready;
    $('cover-choices').disabled = locked;
    for (const [id, tile] of edit.tiles) {
      tile.radio.checked = id === edit.draft.selected;
      if (tile.remove) tile.remove.disabled = blocked;
    }
    saveButton.disabled = blocked || (!linksChanged && !choiceChanged);
    saveButton.textContent = edit.busy && ready ? (edit.reconcile ? 'Checking…' : 'Saving…') : linksChanged ? 'Save changes' : `Save ${edit.kind}`;
    $('cover-check-again').hidden = edit.busy || (ready && !edit.reconcile);
    $('cover-draft-label').textContent = !ready ? (edit.busy ? `Loading saved ${edit.kind}…` : '') :
      choiceChanged ? `Selected: ${displayName(edit, edit.draft.selected)}` : linksChanged ? `${edit.label} options changed` : 'No unsaved changes';
  }

  function apply(edit, record) {
    edit.saved = record;
    edit.draft = {selected: record.selected, urls: [...record.urls]};
    publish(edit.context, edit.game.id, record, edit.kind);
    renderCurrent(edit);
    renderChoices(edit);
  }

  function close(restore = true) {
    const edit = editing;
    if (!edit) return;
    editing = undefined;
    edit.controller.abort();
    dialog.close();
    currentArt.replaceChildren();
    tiles.replaceChildren();
    $('cover-picker-game').textContent = '';
    $('cover-url-form').reset();
    if (restore && edit.launcher.isConnected) edit.launcher.focus({preventScroll: true});
  }

  // Discard the editor on navigation, but let an explicit write already sent
  // to the server settle under its original account's request signal.
  function leave() {
    const edit = editing;
    if (edit?.busy && edit.saved) edit.detached = true;
    if (edit?.confirmedRecord && activeSession(edit.context)) {
      publish(edit.context, edit.game.id, edit.confirmedRecord, edit.kind);
    }
    close(false);
  }

  // Close the native top layer without disposing the edit or aborting its
  // requests. In particular, a PUT may already have reached the server.
  function suspend() {
    if (!editing || !dialog.open) return;
    editing.suspension = {focus: document.activeElement, scroll: $('cover-body').scrollTop};
    dialog.close();
  }

  function resume(context) {
    const edit = editing;
    if (!edit?.suspension || edit.context !== context || workspaceSession() !== context) return;
    const {focus, scroll} = edit.suspension;
    edit.suspension = undefined;
    if (edit.confirmedRecord) return confirmed(edit, edit.confirmedRecord);
    dialog.showModal();
    $('cover-body').scrollTop = scroll;
    if (dialog.contains(focus)) focus.focus({preventScroll: true});
  }

  async function readExact(edit, reconciling = false) {
    return readArtworkPreference({request: privateRequest, readJSON, context: edit.context, id: edit.game.id,
      kind: edit.kind, signal: reconciling ? undefined : edit.controller.signal});
  }

  async function loadOptions(edit) {
    const status = $('cover-options-status');
    try {
      const response = await privateRequest(edit.context, `${imagePath(edit.kind, edit.game.id)}/options`, {cancel: edit.controller.signal, timeout: 13000});
      const {options} = await readJSON(response, 16384);
      if (!Array.isArray(options) || options.length > suggestedRegions.size) throw new Error('Invalid cover options');
      const found = new Map();
      for (const option of options) {
        if (!suggestedRegions.has(option?.id) || found.has(option.id) || typeof option.label !== 'string' || !option.label.trim() || option.label.length > 120) throw new Error('Invalid cover option');
        found.set(option.id, option.label);
      }
      if (!live(edit)) return;
      edit.options = found;
      status.textContent = found.size ? '' : `No suggested ${edit.kind}s found.`;
      if (edit.saved) {
        renderCurrent(edit);
        renderChoices(edit);
        update(edit);
      }
    } catch {
      if (live(edit)) status.textContent = 'Suggestions are unavailable. You can still add or use custom images.';
    }
  }

  function confirmed(edit, record) {
    if (edit.detached) {
      publish(edit.context, edit.game.id, record, edit.kind);
      return;
    }
    if (edit.suspension) {
      edit.confirmedRecord = record;
      return;
    }
    const changed = edit.saved.selected !== record.selected;
    publish(edit.context, edit.game.id, record, edit.kind);
    close();
    notify(changed ? (record.selected === automatic ? `Automatic ${edit.kind} restored.` : `${edit.label} saved.`) : `${edit.label} options saved.`);
  }

  async function checkRecord(edit) {
    edit.busy = true;
    update(edit);
    saveMessage(edit.reconcile ? `Checking the saved ${edit.kind}…` : '');
    try {
      const fresh = await readExact(edit, Boolean(edit.reconcile));
      if (edit.detached) {
        publish(edit.context, edit.game.id, fresh, edit.kind);
        return;
      }
      if (!live(edit)) return;
      if (!edit.reconcile) {
        apply(edit, fresh);
        return;
      }
      const {sent, conflict} = edit.reconcile;
      edit.reconcile = undefined;
      if (!conflict && fresh.revision > sent.revision && equalChoice(fresh, sent)) return confirmed(edit, fresh);
      if (!conflict && fresh.revision === edit.saved.revision && equalChoice(fresh, edit.saved)) {
        saveMessage('The change was not saved. Review your draft and try again.', true);
        return;
      }
      apply(edit, fresh);
      fieldMessage();
      saveMessage(`${edit.label} preferences changed elsewhere. The latest choices are shown; make your changes again.`, true);
    } catch {
      if (live(edit)) saveMessage(edit.reconcile ? 'Could not confirm the save. Check again before retrying.' : `Could not load saved ${edit.kind} preferences. Check again.`, true);
    } finally {
      if (live(edit)) {
        edit.busy = false;
        update(edit);
        if (dialog.open && (document.activeElement === document.body || document.activeElement === dialog)) {
          ($('cover-check-again').hidden ? $('cover-picker-title') : $('cover-check-again')).focus({preventScroll: true});
        }
      }
    }
  }

  async function save(edit) {
    if (!edit || saveButton.disabled || workspaceSession() !== edit.context) return;
    const sent = {...edit.draft, revision: edit.saved.revision};
    edit.busy = true;
    saveMessage();
    update(edit);
    let conflict = false;
    try {
      const response = await privateRequest(edit.context, preferencePath(edit.kind, edit.game.id), {
        method: 'PUT', body: sent,
      });
      if (response.status === 409) conflict = (await response.json()).error === 'cover_conflict';
      const fresh = parsePreference(await readJSON(response, 1 << 17));
      if (!live(edit) && !(edit.detached && activeSession(edit.context))) return;
      if (fresh.revision <= sent.revision || !equalChoice(fresh, sent)) throw new Error('Unexpected cover preference');
      confirmed(edit, fresh);
    } catch {
      if (edit.detached && activeSession(edit.context)) {
        try {
          const fresh = await readExact(edit, true);
          publish(edit.context, edit.game.id, fresh, edit.kind);
        } catch { /* A later explicit reload can re-read an unconfirmed write. */ }
        return;
      }
      if (!live(edit)) return;
      edit.reconcile = {sent, conflict};
      await checkRecord(edit);
    }
  }

  function removeImage(edit, url) {
    if (!live(edit) || !edit.saved || edit.busy || edit.reconcile || edit.validation) return;
    edit.draft.urls = edit.draft.urls.filter(item => item !== url);
    const removed = `url:${url}`;
    if (edit.draft.selected === removed) {
      const saved = edit.saved.selected;
      edit.draft.selected = saved === removed || (saved.startsWith('url:') && !edit.draft.urls.includes(saved.slice(4))) ? automatic : saved;
    }
    renderChoices(edit);
    update(edit);
    saveMessage();
    fieldMessage(edit.saved.selected === removed && edit.draft.selected === automatic ?
      `Image removed from options. Saving will restore the automatic ${edit.kind}.` : 'Image removed from options. Save changes to keep the removal.');
    input.focus();
  }

  $('cover-url-form').addEventListener('submit', async event => {
    event.preventDefault();
    const edit = editing;
    if (!edit?.saved || $('cover-add-image').disabled || workspaceSession() !== edit.context) return;
    const fail = message => { fieldMessage(message, true); input.focus(); };
    const url = customSource(input.value.trim())?.href;
    if (!url) return fail('Enter a direct HTTPS image URL on another site, without a username or password.');
    if (edit.draft.urls.includes(url)) return fail('That image URL is already in the options.');
    if (edit.draft.urls.length >= maxCustomImages) return fail('You can keep up to eight custom images for each game. Remove a link before adding another.');
    edit.validation = true;
    fieldMessage('Checking the image…');
    update(edit);
    let image;
    try {
      image = await decodedImage(url, AbortSignal.any([edit.controller.signal, AbortSignal.timeout(8000)]));
    } catch { /* A public, decodable image is required. */ }
    if (!live(edit)) return;
    edit.validation = false;
    if (!image) {
      update(edit);
      return fail('Could not load an image from that link. Try a direct URL to a public image.');
    }
    edit.draft.urls.push(url);
    input.value = '';
    const id = `url:${url}`;
    renderChoices(edit, {id, image});
    update(edit);
    saveMessage();
    fieldMessage(`Image added to ${edit.kind} options. Select it to use it as the ${edit.kind}.`);
    edit.tiles.get(id).radio.focus();
  });

  input.addEventListener('input', () => fieldMessage());
  tiles.addEventListener('change', event => {
    const edit = editing;
    if (!edit?.saved || !live(edit) || edit.busy || edit.reconcile || !edit.tiles.has(event.target.value)) return;
    edit.draft.selected = event.target.value;
    saveMessage();
    update(edit);
  });
  const cancel = () => { if (!editing?.busy || !editing.saved) close(); };
  $('cover-cancel').addEventListener('click', cancel);
  $('cover-close').addEventListener('click', cancel);
  dialog.addEventListener('cancel', event => { event.preventDefault(); cancel(); });
  $('cover-save').addEventListener('click', () => void save(editing));
  $('cover-check-again').addEventListener('click', () => {
    if (editing && !editing.busy && workspaceSession() === editing.context) void checkRecord(editing);
  });

  function open(game, platform, launcher, kind = 'cover') {
    const context = workspaceSession();
    if (!context || editing) return;
    const label = kind === 'cover' ? 'Cover' : 'Background';
    const edit = editing = {context, game, launcher, kind, label, controller: new AbortController(), options: new Map(), tiles: new Map()};
    dialog.classList.toggle('background-picker', kind === 'background');
    $('cover-picker-title').textContent = kind === 'cover' ? 'Change cover art' : 'Change background';
    $('cover-close').setAttribute('aria-label', `Close ${kind} picker`);
    $('cover-current-title').textContent = `Current ${kind}`;
    $('cover-options-label').textContent = `${label} options`;
    $('cover-legend').textContent = `${label} options for this game`;
    $('cover-url-help').textContent = `Paste a direct HTTPS image link. Images load in your browser. Adding one won’t replace your current ${kind}.`;
    $('cover-picker-game').textContent = `${game.title} · ${platform}`;
    $('cover-current-label').textContent = '';
    $('cover-current-mode').textContent = '';
    $('cover-option-count').textContent = '';
    $('cover-options-status').textContent = `Looking for suggested ${kind}s…`;
    fieldMessage();
    saveMessage();
    void checkRecord(edit);
    void loadOptions(edit);
    dialog.showModal();
    $('cover-body').scrollTop = 0;
    $('cover-picker-title').focus();
  }

  return {open, close, leave, suspend, resume};
}
