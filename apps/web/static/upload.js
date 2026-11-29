const endpoint = '/api/v1/imports';
const detected = new Map([['sfc', 'snes'], ['smc', 'snes'], ['chd', 'psx'], ['pbp', 'psx'], ['gba', 'gba']]);
const generic = new Set(['bin', 'rom']);
const discSuffix = /^(.+?)\s*\((?:disc|disk)\s+([0-9]+)\)$/i;
const errors = new Map([
  ['uploads_disabled', 'Uploads are disabled on this server.'],
  ['wrong_upload_key', 'The upload key was rejected.'],
  ['origin_not_allowed', 'Open Games Server directly over private HTTPS or on localhost.'],
  ['upload_limit', 'The selection exceeds the server’s upload limits.'],
  ['invalid_batch', 'The server rejected this batch. Check the files and try again.'],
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

export function setupUpload({ $, platforms, getJSON, onImported }) {
  const fileInput = $('upload-files');
  const pick = $('pick-files');
  const drop = $('upload-drop');
  const review = $('upload-review');
  const reviewTitle = $('review-title');
  const key = $('upload-key');
  const summary = $('upload-summary');
  const submit = $('upload-submit');
  const progress = $('upload-progress');
  const progressText = $('upload-progress-text');
  const result = $('upload-result');
  const noticeBox = $('upload-notice');
  const noticeText = $('upload-notice-text');
  const closeNotice = $('dismiss-upload-notice');
  let limits, checking = false, busy = false, rows = [];
  const visible = () => !$('add-games').hidden;
  const focus = (node) => { if (visible()) node.focus(); };
  const notice = (message = '') => {
    noticeBox.hidden = !message;
    noticeText.textContent = message;
  };
  closeNotice.addEventListener('click', () => {
    notice();
    focus(!result.hidden ? $('upload-result-title') : !review.hidden && !key.disabled ? key : !pick.disabled && !drop.hidden ? pick : $('add-games-title'));
  });

  const selected = () => rows.filter((row) => row.include && row.platform && !row.issue);
  function updateSummary() {
    const games = selected();
    const files = games.flatMap((row) => row.files);
    const bytes = files.reduce((total, file) => total + file.size, 0);
    const tooLarge = files.length > limits.maxFiles || bytes > limits.maxBytes;
    summary.textContent = `${plural(games.length, 'game')} selected · ${sizeLabel(bytes)}${tooLarge ? ' · Deselect games to fit the batch limit.' : ''}`;
    submit.textContent = `Upload ${plural(games.length, 'game')}`;
    submit.disabled = busy || !games.length || tooLarge || !key.value.trim();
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
          updateRow();
        });
      } else platformControl = element('span', platforms.get(row.platform) ?? '—');
      li.append(name, platformControl, status);
      updateRow();
      return li;
    }));
  }

  function choose(files) {
    if (busy || !limits?.enabled || !files.length) return;
    if (files.length > limits.maxFiles) {
      const clearedDraft = rows.length > 0;
      rows = [];
      key.value = '';
      renderReview();
      notice(`${clearedDraft ? 'The previous selection was cleared. ' : ''}Choose at most ${limits.maxFiles} files per batch.`);
      return;
    }
    notice();
    result.hidden = true;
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
    event.dataTransfer.dropEffect = busy || !limits?.enabled ? 'none' : 'copy';
    if (!busy && limits?.enabled) drop.dataset.active = 'true';
  });
  drop.addEventListener('dragleave', (event) => {
    if (!drop.contains(event.relatedTarget)) delete drop.dataset.active;
  });
  drop.addEventListener('drop', (event) => {
    event.preventDefault();
    delete drop.dataset.active;
    choose(Array.from(event.dataTransfer.files));
  });
  key.addEventListener('input', () => { if (limits?.enabled) updateSummary(); });

  function post(body, secret) {
    return new Promise((resolve, reject) => {
      const xhr = new XMLHttpRequest();
      xhr.open('POST', endpoint);
      xhr.setRequestHeader('Authorization', `Bearer ${secret}`);
      xhr.responseType = 'json';
      xhr.timeout = 21 * 60 * 1000;
      xhr.upload.addEventListener('progress', (event) => {
        if (!event.lengthComputable) return;
        progress.value = event.loaded / event.total;
        progressText.textContent = event.loaded === event.total ? 'Finishing import…' : `Uploading… ${Math.floor(progress.value * 100)}%`;
      });
      xhr.addEventListener('load', () => resolve({status: xhr.status, data: xhr.response}));
      for (const event of ['error', 'timeout', 'abort']) xhr.addEventListener(event, reject);
      xhr.send(body);
    });
  }

  submit.addEventListener('click', async () => {
    if (busy || submit.disabled) return;
    busy = true;
    notice();
    const games = selected();
    const payload = new FormData();
    payload.append('manifest', JSON.stringify({games: games.map(({title, platform, files}) => ({title, platform, files: files.map((file) => file.name)}))}));
    for (const row of games) for (const file of row.files) payload.append('file', file);
    const secret = key.value.trim();
    key.value = '';
    $('upload-controls').disabled = pick.disabled = true;
    submit.disabled = true;
    $('upload-transfer').hidden = false;
    progress.removeAttribute('value');
    progressText.textContent = 'Uploading…';
    focus(progressText);
    try {
      const {status, data} = await post(payload, secret);
      if (status !== 200 && status !== 201) {
        notice(errors.get(data?.error) ?? uncertain);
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
      rows = [];
      renderReview();
      focus($('upload-result-title'));
      onImported();
    } catch {
      notice(uncertain);
    } finally {
      busy = false;
      $('upload-controls').disabled = pick.disabled = false;
      $('upload-transfer').hidden = true;
      if (!review.hidden) { updateSummary(); focus(key); }
    }
  });

  return async function loadUpload() {
    if (limits?.enabled || checking) return;
    checking = true;
    drop.hidden = true;
    const availability = $('upload-availability');
    availability.textContent = 'Checking upload availability…';
    availability.hidden = false;
    try {
      const capability = await getJSON(endpoint);
      if (capability?.enabled !== true) {
        availability.textContent = 'Uploads are disabled on this server. Ask the server operator to enable bulk upload.';
        return;
      }
      if (!window.isSecureContext) {
        availability.textContent = 'Open Games Server over private HTTPS or on localhost to upload files.';
        return;
      }
      if (![capability.maxFiles, capability.maxFileBytes, capability.maxBytes].every((value) => Number.isSafeInteger(value) && value > 0)) throw new Error('Invalid limits');
      limits = capability;
      $('upload-limits').textContent = `Up to ${limits.maxFiles} files · ${sizeLabel(limits.maxFileBytes)} per file · ${sizeLabel(limits.maxBytes)} per batch`;
      availability.hidden = false;
      availability.textContent = 'Select files to review before uploading.';
      drop.hidden = false;
    } catch {
      availability.textContent = 'Could not check if uploads are enabled. Reopen Add games to try again.';
    } finally {
      checking = false;
    }
  };
}
