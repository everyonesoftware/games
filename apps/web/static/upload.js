import {maxMatchPayload} from './identify-picker.js';

const endpoint = '/api/v1/imports';
const detected = new Map([['nes', 'nes'], ['sfc', 'snes'], ['smc', 'snes'], ['chd', 'psx'], ['pbp', 'psx'], ['gba', 'gba']]);
const generic = new Set(['bin', 'rom']);
const discSuffix = /^(.+?)\s*\((?:disc|disk)\s+([0-9]+)\)$/i;
const errors = new Map([
  ['origin_not_allowed', 'Open Games Server directly over private HTTPS or on localhost.'],
  ['upload_limit', 'The selection exceeds the server’s upload limits.'],
  ['invalid_batch', 'The server rejected this batch. Check the files and try again.'],
  ['invalid_match', 'A selected database match is no longer available. Clear it or choose a different match, then retry.'],
  ['upload_busy', 'Another upload is in progress. Try again when it finishes.'],
  ['storage_unavailable', 'Upload storage is unavailable. Ask the server operator to check it.'],
  ['library_unavailable', 'The library is unavailable. Nothing was added by this request.'],
  ['library_full', 'This batch would exceed the library limit. Nothing was added.'],
]);
const uncertain = 'The server did not confirm the upload. Check the library before retrying. A retry skips files it already imported.';
const element = (tag, text = '') => Object.assign(document.createElement(tag), {textContent: text});
const displayTitle = (stem) => stem.replaceAll('_', ' ').trim().replace(/\s+/gu, ' ').slice(0, 240).replace(/[\uD800-\uDBFF]$/, '').trim();
const plural = (n, word) => `${n} ${word}${n === 1 ? '' : 's'}`;
const sizeLabel = (n) => n >= 2 ** 30 ? `${(n / 2 ** 30).toLocaleString(undefined, {maximumFractionDigits: 1})} GiB` :
  n >= 2 ** 20 ? `${(n / 2 ** 20).toLocaleString(undefined, {maximumFractionDigits: 1})} MiB` :
  n >= 1024 ? `${(n / 1024).toLocaleString(undefined, {maximumFractionDigits: 1})} KiB` : `${n} B`;

function reviewRows(files, maxFileBytes) {
  const rows = [], grouped = new Map();
  for (const file of files) {
    const dot = file.name.lastIndexOf('.');
    const ext = dot > 0 ? file.name.slice(dot + 1).toLowerCase() : '';
    const stem = dot > 0 ? file.name.slice(0, dot) : file.name;
    const title = displayTitle(stem);
    const platform = detected.get(ext) ?? '';
    const row = { title: title || file.name, platform, needsPlatform: !platform, files: [file], include: true };
    if (new TextEncoder().encode(file.name).length > 255 || /[\\/\p{Cc}]/u.test(file.name) || file.name.startsWith('.') || !title) row.issue = 'Unsupported filename';
    else if (!platform && !generic.has(ext)) row.issue = 'Unsupported file type';
    else if (!file.size) row.issue = 'Empty file';
    else if (file.size > maxFileBytes) row.issue = 'File exceeds the size limit';
    const disc = ext === 'chd' && !row.issue && stem.match(discSuffix);
    const base = disc && displayTitle(disc[1]);
    if (!base) { rows.push(row); continue; }
    const key = disc[1];
    if (!grouped.has(key)) {
      row.title = base;
      row.discs = [];
      grouped.set(key, row);
      rows.push(row);
    }
    grouped.get(key).discs.push({number: Number(disc[2]), file});
  }
  for (const row of grouped.values()) {
    row.discs.sort((a, b) => a.number - b.number);
    row.files = row.discs.map(({file}) => file);
    if (!row.discs.every(({number}, i) => number === i + 1)) row.issue = 'Missing or repeated disc number';
  }
  return rows;
}

export function setupUpload({ $, platforms, getJSON, getAccount, workspaceSession, activeSession, unauthorized, banner, onImported, identifyPicker, privateRequest, readJSON }) {
  const fileInput = $('upload-files');
  const pick = $('pick-files');
  const drop = $('upload-drop');
  const review = $('upload-review');
  const reviewTitle = $('review-title');
  const summary = $('upload-summary');
  const submit = $('upload-submit');
  const progress = $('upload-progress');
  const progressText = $('upload-progress-text');
  const result = $('upload-result');
  let limits, draftContext, checking = false, busy = false, rows = [];
  let transfer, generation = 0, availabilityIssue = '';
  const visible = () => Boolean(workspaceSession()) && !$('add-games').hidden;
  const focus = (node) => { if (visible()) node.focus(); };
  const notice = banner('upload-notice-text', () => !result.hidden ? $('upload-result-title') :
    !review.hidden ? reviewTitle : !pick.disabled && !drop.hidden ? pick : $('add-games-title'));
  const denied = 'Your account does not have upload permission. Ask an administrator to grant access.';
  const disabled = 'Uploads are disabled on this server. Ask the server operator to configure upload storage.';

  const selected = () => rows.filter((row) => row.include && row.platform && !row.issue);
  const matchLookup = async (context, platform, title, cancel, q) => {
    const params = new URLSearchParams({platform, title});
    if (q !== undefined) params.set('q', q);
    return readJSON(await privateRequest(context, `/api/v1/game-matches?${params}`, {cancel}), maxMatchPayload);
  };
  const clearRows = () => {
    for (const row of rows) row.lookup?.abort();
    rows = [];
  };
  function updateSummary() {
    const games = selected();
    const files = games.flatMap((row) => row.files);
    const bytes = files.reduce((total, file) => total + file.size, 0);
    const tooLarge = files.length > limits.maxFiles || bytes > limits.maxBytes;
    summary.textContent = `${plural(games.length, 'game')} selected · ${sizeLabel(bytes)}${tooLarge ? ' · Deselect games to fit the batch limit.' : ''}`;
    submit.textContent = `Upload ${plural(games.length, 'game')}`;
    submit.disabled = checking || busy || !games.length || tooLarge;
  }

  function renderReview() {
    const list = $('upload-rows');
    review.hidden = rows.length === 0;
    if (review.hidden) {
      list.replaceChildren();
      updateSummary();
      return;
    }
    list.replaceChildren(...rows.map((row) => {
      const li = element('li');
      const name = element('div');
      const choice = element('input');
      choice.type = 'checkbox';
      choice.setAttribute('aria-label', `Include ${row.title}`);
      const label = element('label');
      label.append(choice, element('strong', row.title));
      const details = element('small', row.discs && !row.issue && row.files.length > 1 ? `${row.files.length} discs grouped` : plural(row.files.length, 'file'));
      name.append(label, details, ...row.files.map((file) => element('small', file.name)));
      const status = element('span');
      status.className = 'upload-badge';
      const match = element('div');
      match.className = 'upload-match';
      const matchText = element('div');
      const identify = element('button', 'Identify');
      const clear = element('button', 'Clear match');
      identify.type = clear.type = 'button';
      identify.setAttribute('aria-label', `Identify ${row.title}`);
      match.append(matchText, identify, clear);
      const updateMatch = () => {
        match.hidden = !limits?.identify || !row.platform || Boolean(row.issue);
        const resolved = row.match || row.preview?.suggested;
        if (resolved) {
          const dates = row.match ? [resolved.primaryRelease].filter(Boolean) : resolved.releases;
          const releases = dates?.map(release => `${release.label} (${release.date.slice(0, 4)})`).join(', ');
          matchText.replaceChildren(element('strong', resolved.title));
          if (releases) matchText.append(element('small', releases));
        } else matchText.textContent = row.preview?.ambiguous ? 'Multiple database matches' : row.preview ? 'No database match' :
          row.lookupError ? 'Could not check the database' : 'Checking the database…';
        clear.hidden = !row.match;
      };
      async function preview() {
        row.lookup?.abort();
        row.preview = undefined;
        row.lookupError = false;
        updateMatch();
        if (match.hidden) return;
        const lookup = row.lookup = new AbortController();
        try {
          const data = await matchLookup(draftContext, row.platform, row.title, lookup.signal);
          if (lookup.signal.aborted) return;
          row.preview = data;
        } catch {
          if (lookup.signal.aborted) return;
          row.lookupError = true;
        }
        updateMatch();
      }
      identify.addEventListener('click', () => {
        const context = workspaceSession();
        const platform = row.platform;
        if (!context || context !== draftContext || !visible() || !platform || busy) return;
        const owns = () => activeSession(context) && !$('add-games').hidden && rows.includes(row) && row.platform === platform;
        identifyPicker.open({title:row.title, platform:platforms.get(platform), trigger:identify,
          owns,
          active:() => owns() && workspaceSession() === context,
          search:async (q, cancel) => {
            const data = await matchLookup(context, platform, row.title, cancel, q);
            return {...data, current:row.match?.id ?? data.current};
          },
          save: async entry => entry,
          applied: entry => { row.match = entry; updateMatch(); },
        });
      });
      clear.addEventListener('click', () => {row.match = undefined; updateMatch(); focus(identify);});
      const updateRow = () => {
        choice.disabled = Boolean(row.issue || !row.platform);
        choice.checked = Boolean(row.include && row.platform && !row.issue);
        status.textContent = row.issue ?? (!row.platform ? 'Needs platform' : row.include ? 'Ready' : 'Not selected');
        status.dataset.warning = String(Boolean(row.issue || !row.platform));
        updateSummary();
      };
      choice.addEventListener('change', () => { row.include = choice.checked; updateRow(); });
      let platformControl;
      if (row.needsPlatform && !row.issue) {
        platformControl = element('select');
        platformControl.setAttribute('aria-label', `Platform for ${row.title}`);
        for (const [value, label] of [['', 'Choose platform'], ...platforms]) platformControl.add(new Option(label, value));
        platformControl.value = row.platform;
        platformControl.addEventListener('change', () => {
          row.platform = platformControl.value;
          row.include = Boolean(row.platform);
          row.match = undefined;
          updateRow();
          void preview();
        });
      } else platformControl = element('span', platforms.get(row.platform) ?? '—');
      li.append(name, platformControl, status, match);
      updateRow();
      void preview();
      return li;
    }));
  }

  function choose(files) {
    // A native file picker can return just as its window regains focus.
    if (!activeSession(draftContext) || $('add-games').hidden || checking || busy || !limits || !files.length) return;
    if (files.length > limits.maxFiles) {
      const clearedDraft = rows.length > 0;
      clearRows();
      renderReview();
      notice(`${clearedDraft ? 'The previous selection was cleared. ' : ''}Choose at most ${limits.maxFiles} files per batch.`, true);
      return;
    }
    notice();
    result.hidden = true;
    clearRows();
    rows = reviewRows(files, limits.maxFileBytes);
    renderReview();
    focus(reviewTitle);
  }

  pick.addEventListener('click', () => fileInput.click());
  fileInput.addEventListener('change', () => {
    choose(Array.from(fileInput.files));
    fileInput.value = '';
  });
  drop.addEventListener('dragover', (event) => {
    if (!event.dataTransfer.types.includes('Files')) return;
    event.preventDefault();
    event.dataTransfer.dropEffect = checking || busy || !limits ? 'none' : 'copy';
    if (!checking && !busy && limits) drop.dataset.active = 'true';
  });
  drop.addEventListener('dragleave', (event) => {
    if (!drop.contains(event.relatedTarget)) delete drop.dataset.active;
  });
  drop.addEventListener('drop', (event) => {
    event.preventDefault();
    delete drop.dataset.active;
    choose(Array.from(event.dataTransfer.files));
  });
  function post(body, context) {
    return new Promise((resolve, reject) => {
      const xhr = transfer = new XMLHttpRequest();
      xhr.open('POST', endpoint);
      xhr.setRequestHeader('X-Games-Request', '1');
      xhr.setRequestHeader('X-Games-Session', context.id);
      xhr.responseType = 'json';
      xhr.timeout = 21 * 60 * 1000;
      xhr.upload.addEventListener('progress', (event) => {
        if (transfer !== xhr || !event.lengthComputable) return;
        progress.value = event.loaded / event.total;
        progressText.textContent = event.loaded === event.total ? 'Finishing import…' : `Uploading… ${Math.floor(progress.value * 100)}%`;
      });
      xhr.addEventListener('load', () => resolve({status: xhr.status, data: xhr.response}));
      for (const event of ['error', 'timeout', 'abort']) xhr.addEventListener(event, reject);
      xhr.send(body);
    });
  }

  submit.addEventListener('click', async () => {
    const context = workspaceSession();
    if (!context || context !== draftContext || $('add-games').hidden || checking || busy || !limits || submit.disabled) return;
    const current = generation;
    busy = true;
    notice();
    const games = selected();
    const payload = new FormData();
    payload.append('manifest', JSON.stringify({games: games.map(({title, platform, files, match}) => ({title, platform, files: files.map((file) => file.name), matchId:match?.id}))}));
    for (const row of games) for (const file of row.files) payload.append('file', file);
    $('upload-controls').disabled = pick.disabled = true;
    submit.disabled = true;
    $('upload-transfer').hidden = false;
    progress.removeAttribute('value');
    progressText.textContent = 'Uploading…';
    focus(progressText);
    try {
      const {status, data} = await post(payload, context);
      if (current !== generation || !activeSession(context) || unauthorized(context, status)) return;
      if (status !== 200 && status !== 201) {
        if (data?.error === 'upload_forbidden' || data?.error === 'uploads_disabled') {
          unavailable(data.error === 'upload_forbidden' ? denied : disabled);
          focus($('add-games-title'));
        } else notice(errors.get(data?.error) ?? uncertain, true);
        return;
      }
      if (!Array.isArray(data?.added) || !Number.isSafeInteger(data.skipped) || data.skipped < 0 || data.added.length + data.skipped !== games.length ||
          data.added.some((g) => typeof g?.id !== 'string' || typeof g?.title !== 'string' || !platforms.has(g.platform)) ||
          (status === 201) !== (data.added.length > 0)) throw new Error('Invalid receipt');
      $('upload-result-title').textContent = data.added.length ? `${plural(data.added.length, 'game')} added` : 'No new games added';
      $('upload-skipped').textContent = data.skipped ? `${plural(data.skipped, 'duplicate')} skipped.` : '';
      const items = $('upload-added');
      items.replaceChildren(...data.added.map((g) => element('li', `${g.title} · ${platforms.get(g.platform)}`)));
      items.hidden = !data.added.length;
      result.hidden = false;
      clearRows();
      renderReview();
      focus($('upload-result-title'));
      onImported();
    } catch {
      if (current === generation) notice(uncertain, true);
    } finally {
      if (current === generation) {
        transfer = undefined;
        busy = false;
        $('upload-controls').disabled = pick.disabled = false;
        $('upload-transfer').hidden = true;
        if (!review.hidden) { updateSummary(); focus(submit.disabled ? reviewTitle : submit); }
      }
    }
  });

  function reset() {
    generation++;
    availabilityIssue = '';
    transfer?.abort();
    transfer = limits = draftContext = undefined;
    checking = busy = false;
    clearRows();
    fileInput.value = '';
    drop.hidden = review.hidden = result.hidden = $('upload-transfer').hidden = true;
    delete drop.dataset.active;
    $('upload-controls').disabled = pick.disabled = false;
    submit.disabled = true;
    submit.textContent = 'Upload games';
    progress.removeAttribute('value');
    for (const id of ['upload-availability', 'upload-limits', 'upload-rows', 'upload-summary',
      'upload-result-title', 'upload-skipped', 'upload-added', 'upload-progress-text']) $(id).replaceChildren();
    notice();
  }

  function unavailable(message) {
    if (availabilityIssue !== message) {
      reset();
      availabilityIssue = message;
      notice(message, true);
    }
    $('upload-availability').textContent = '';
  }

  async function load(context) {
    if (checking || busy || !activeSession(context)) return;
    const current = generation;
    checking = true;
    drop.hidden = true;
    const availability = $('upload-availability');
    availability.textContent = 'Checking upload availability…';
    if (limits) updateSummary();
    try {
      const account = await getAccount(context);
      if (current !== generation) return;
      if (!account.canUpload) return unavailable(denied);
      const capability = await getJSON(context, endpoint);
      if (current !== generation) return;
      if (capability?.enabled === false) return unavailable(disabled);
      if (capability?.enabled !== true) throw new Error('Invalid capabilities');
      if (!window.isSecureContext) return unavailable('Open Games Server over private HTTPS or on localhost to upload files.');
      if (![capability.maxFiles, capability.maxFileBytes, capability.maxBytes].every((value) => Number.isSafeInteger(value) && value > 0)) throw new Error('Invalid limits');
      limits = capability;
      draftContext = context;
      $('upload-limits').textContent = `Up to ${limits.maxFiles} files · ${sizeLabel(limits.maxFileBytes)} per file · ${sizeLabel(limits.maxBytes)} per batch`;
      if (availabilityIssue) notice();
      availabilityIssue = '';
      availability.textContent = 'Select files to review before uploading.';
      drop.hidden = false;
    } catch {
      if (current !== generation) return;
      reset();
      notice('Could not check upload availability. Reopen Add games to try again.', true);
    } finally {
      if (current === generation) {
        checking = false;
        if (limits) updateSummary();
      }
    }
  }
  return {load, reset};
}
