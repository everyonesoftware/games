const recordID = /^[A-Za-z0-9_-]{1,80}$/;
const text = (value, max) => typeof value === 'string' && value.length <= max && value.trim() ? value : '';
const validRelease = release => text(release?.label, 128) && typeof release.date === 'string' && /^\d{4}-\d{2}-\d{2}$/.test(release.date);
const releaseLabel = release => release.label.replace(/^Family Computer(?= · |$)/i, 'Family Computer (Famicom)');

// Up to 30 candidates with 32 release labels each, including JSON escaping.
export const maxMatchPayload = 1 << 20;

export function setupIdentifyPicker({$}) {
  const picker = $('identify-picker');
  const form = $('identify-search');
  const query = $('identify-query');
  const results = $('identify-results');
  const options = $('identify-options');
  const scrollBody = picker.querySelector('.identify-body');
  const save = $('identify-save');
  const dismiss = [$('identify-close'), $('identify-cancel')];
  const searchStatus = $('identify-results-status');
  const saveStatus = $('identify-save-status');
  let editing;
  const live = draft => editing === draft && draft.owns();

  function close(restore = false) {
    if (!editing) return;
    const draft = editing;
    editing = undefined;
    draft.controller.abort();
    picker.close();
    options.replaceChildren();
    query.value = $('identify-game').textContent = searchStatus.textContent = saveStatus.textContent = '';
    if (restore && draft.active()) draft.trigger.focus({preventScroll: true});
  }

  function suspend() {
    if (!editing || !picker.open) return;
    editing.suspension = {focus: document.activeElement, scroll: scrollBody.scrollTop};
    picker.close();
  }

  function resume() {
    const draft = editing;
    if (!draft?.suspension || !draft.active()) return;
    const {focus, scroll} = draft.suspension;
    draft.suspension = undefined;
    if (draft.confirmed) {
      apply(draft, draft.confirmed.data);
      return;
    }
    picker.showModal();
    scrollBody.scrollTop = scroll;
    if (picker.contains(focus) && !focus.disabled && !focus.closest('[inert]')) focus.focus({preventScroll: true});
  }

  function apply(draft, data) {
    if (!live(draft)) return;
    if (draft.suspension) {
      draft.confirmed = {data};
      return;
    }
    close(true);
    draft.applied(data);
  }

  async function searchMatches(draft) {
    draft.searchController?.abort();
    const search = draft.searchController = new AbortController();
    const terms = query.value.trim();
    const stillSearching = () => live(draft) && draft.searchController === search;
    draft.selected = undefined;
    options.replaceChildren();
    save.disabled = true;
    saveStatus.textContent = '';
    searchStatus.textContent = terms ? 'Searching…' : 'Enter a title to search.';
    if (!terms) return;
    try {
      const signal = AbortSignal.any([draft.controller.signal, search.signal]);
      const {current, matches, more, source} = await draft.search(terms, signal);
      if (!stillSearching()) return;
      if (!Array.isArray(matches) || matches.length > 30) throw new Error('Invalid match results');
      for (const entry of matches) {
        const title = text(entry?.title, 960);
        if (!title || typeof entry.id !== 'string' || !recordID.test(entry.id)) continue;
        const label = document.createElement('label');
        label.className = 'identify-option';
        const radio = document.createElement('input');
        radio.type = 'radio';
        radio.name = 'identify-option';
        radio.disabled = entry.id === current;
        radio.addEventListener('change', () => {
          if (!live(draft) || !draft.active() || draft.saving) return;
          draft.selected = entry;
          save.disabled = false;
          saveStatus.textContent = '';
        });
        const description = document.createElement('span');
        const name = document.createElement('strong');
        const primary = validRelease(entry.primaryRelease) ? entry.primaryRelease : null;
        name.textContent = primary ? `${title} (${primary.date.slice(0, 4)})` : title;
        description.append(name);
        if (entry.exactTitle === true) {
          const exact = document.createElement('span');
          exact.className = 'identify-exact-title';
          exact.textContent = 'Exact title match';
          description.append(exact);
        }
        const info = [text(entry.developer, 256), primary ? releaseLabel(primary) : `No ${draft.platform} release date listed`];
        const meta = document.createElement('small');
        if (radio.disabled) info.push('Current match');
        meta.textContent = info.filter(Boolean).join(' · ');
        description.append(meta);
        label.append(radio, description);
        const option = document.createElement('div');
        option.className = 'identify-candidate';
        option.append(label);
        const other = Array.isArray(entry.releases) ? entry.releases.slice(0, 32).filter(release =>
          validRelease(release) && (release.label !== primary?.label || release.date !== primary?.date)) : [];
        if (other.length) {
          const disclosure = document.createElement('details');
          const summary = document.createElement('summary');
          summary.textContent = 'Other releases';
          summary.setAttribute('aria-label', `Other releases for ${name.textContent}`);
          const list = document.createElement('ul');
          for (const release of other) {
            const item = document.createElement('li');
            item.textContent = `${releaseLabel(release)} (${release.date.slice(0, 4)})`;
            list.append(item);
          }
          disclosure.append(summary, list);
          option.append(disclosure);
        }
        options.append(option);
      }
      const count = options.childElementCount;
      const attribution = source === 'IGDB' ? ' from IGDB' : '';
      searchStatus.textContent = !count ? `No matches${attribution}. Try a shorter title or different search terms.` :
        more ? `Showing ${count} matches${attribution}. Narrow your search to see more specific results.` : `${count} ${count === 1 ? 'match' : 'matches'}${attribution}`;
    } catch {
      if (stillSearching()) searchStatus.textContent = 'Could not search the game database. Try again.';
    }
  }

  form.addEventListener('submit', event => {
    event.preventDefault();
    if (editing?.active() && !editing.saving) void searchMatches(editing);
  });
  for (const button of dismiss) button.addEventListener('click', () => close(true));
  picker.addEventListener('cancel', event => {
    event.preventDefault();
    if (!editing?.saving) close(true);
  });
  save.addEventListener('click', async () => {
    const draft = editing;
    if (!draft || !draft.selected || draft.saving || !live(draft) || !draft.active()) return;
    draft.saving = save.disabled = form.inert = results.inert = true;
    for (const button of dismiss) button.disabled = true;
    saveStatus.textContent = 'Saving match…';
    try {
      const data = await draft.save(draft.selected, draft.controller.signal);
      apply(draft, data);
    } catch {
      if (!live(draft)) return;
      draft.saving = save.disabled = form.inert = results.inert = false;
      for (const button of dismiss) button.disabled = false;
      saveStatus.textContent = 'Could not confirm the match was saved. Try again.';
    }
  });

  function open(configuration) {
    if (editing) return;
    const draft = editing = {...configuration, controller: new AbortController()};
    $('identify-game').textContent = `${draft.title} · ${draft.platform}`;
    query.value = draft.title;
    form.inert = results.inert = false;
    for (const button of dismiss) button.disabled = false;
    picker.showModal();
    query.focus();
    query.select();
    void searchMatches(draft);
  }
  return {open, close, suspend, resume};
}
