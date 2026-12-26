import { apiGet, apiPost, resolveApiUrl } from './api.js';
import { camelotRelation, isHarmonicMatch } from './camelot.js';
import { formatTime, h, clear, mount } from './dom.js';
import { icon } from './icons.js';
import { saveCloudCrate } from './profile-sync.js';

const SOURCES = [
  { id: 'all', label: 'All' },
  { id: 'demo', label: 'Demo Synth' },
  { id: 'local_file', label: 'Local Files' },
  { id: 'library', label: 'Server Library' },
];

let dialogRoot = null;
let appCtx = null;

const crateState = {
  source: 'all',
  query: '',
  harmonicOnly: false,
  loading: false,
  error: null,
  results: [],
  selectedIndex: 0,
  debounceTimer: null,
  abortCtrl: null,
};

let dom = null;

function activeReferenceDeck() {
  const decks = appCtx?.store?.getState()?.decks;
  if (!decks) return null;
  if (decks.A?.playing && decks.A?.track) return decks.A;
  if (decks.B?.playing && decks.B?.track) return decks.B;
  return decks.A?.track ? decks.A : decks.B?.track ? decks.B : null;
}

function getBadgeInfo(track) {
  if (track.source === 'demo' || track.playable_reason === 'demo_synth') {
    return { text: 'Demo Synth', cls: 'badge badge-info' };
  }
  if (track.source === 'local_file') {
    if (track.playable_reason === 'drm_m4p') {
      return { text: 'M4P DRM', cls: 'badge badge-alert' };
    }
    return { text: 'Local File', cls: 'badge badge-live' };
  }
  const reason = track.playable_reason;
  if (reason === 'drm_m4p') {
    return { text: 'M4P DRM', cls: 'badge badge-alert' };
  }
  if (reason === 'transcode') {
    return { text: 'Transcode', cls: 'badge badge-info' };
  }
  if (reason === 'unsupported') {
    return { text: 'Unsupported', cls: 'badge badge-alert' };
  }
  return { text: 'Native', cls: 'badge badge-live' };
}

function filterAndRank(items) {
  const q = crateState.query.trim().toLowerCase();
  const ref = activeReferenceDeck();
  const refKey = ref?.keyCamelot || '';
  const refBpm = Number(ref?.effectiveBpm || ref?.bpm || 0);

  let list = items.filter((t) => {
    if (!q) return true;
    const hay = `${t.artist || ''} ${t.title || ''} ${t.album || ''} ${t.genre || ''} ${t.key_camelot || ''} ${t.bpm || ''}`.toLowerCase();
    return hay.includes(q);
  });

  if (crateState.harmonicOnly && refKey) {
    list = list.filter((t) => isHarmonicMatch(refKey, t.key_camelot || '', refBpm, Number(t.bpm || 0)));
  }
  return list;
}

export async function searchCrateItems(opts = {}) {
  const source = opts.source || crateState.source;
  const query = opts.query != null ? opts.query : crateState.query;
  const st = appCtx?.store?.getState();
  const demo = Array.isArray(st?.demoTracks) ? st.demoTracks : [];
  const local = Array.isArray(st?.localFiles) ? st.localFiles : [];

  let lib = [];
  if (source === 'all' || source === 'library') {
    try {
      const qp = new URLSearchParams({ limit: '80' });
      if (query.trim()) qp.set('q', query.trim());
      if (crateState.harmonicOnly) {
        const ref = activeReferenceDeck();
        if (ref?.keyCamelot) qp.set('harmonic_of', ref.keyCamelot);
      }
      const res = await apiGet(`api/tracks?${qp.toString()}`, { signal: opts.signal });
      if (Array.isArray(res?.tracks)) {
        lib = res.tracks.map((t) => ({ ...t, source: t.source || 'library' }));
      }
    } catch {
      // Server library offline or empty; local & demo continue seamlessly
    }
  }

  let combined = [];
  if (source === 'demo') combined = demo;
  else if (source === 'local_file') combined = local;
  else if (source === 'library') combined = lib;
  else combined = [...local, ...lib, ...demo];

  return filterAndRank(combined);
}

async function runSearch() {
  if (crateState.abortCtrl) {
    crateState.abortCtrl.abort();
  }
  const ctrl = new AbortController();
  crateState.abortCtrl = ctrl;
  crateState.loading = true;
  crateState.error = null;
  renderResults();

  try {
    const items = await searchCrateItems({ signal: ctrl.signal });
    if (crateState.abortCtrl !== ctrl) return;
    crateState.results = items;
    crateState.selectedIndex = 0;
    crateState.loading = false;
    appCtx?.actions?.setCrateItems(items);
    renderResults();
  } catch (err) {
    if (err?.name === 'AbortError') return;
    crateState.loading = false;
    crateState.error = err.message || 'Search failed';
    renderResults();
  }
}

function scheduleSearch() {
  if (crateState.debounceTimer) clearTimeout(crateState.debounceTimer);
  crateState.debounceTimer = setTimeout(() => {
    crateState.debounceTimer = null;
    runSearch();
  }, 140);
}

function loadSelectedToDeck(deckId, track) {
  if (!track) return;
  appCtx?.loadDeck?.(deckId, track);
  dialogRoot?.close?.();
}

function updateSourceChips() {
  if (!dom?.chipsWrap) return;
  for (const btn of dom.chipsWrap.querySelectorAll('button[data-source]')) {
    const active = btn.dataset.source === crateState.source;
    btn.className = active ? 'chip active' : 'chip';
    btn.setAttribute('aria-pressed', active ? 'true' : 'false');
  }
  if (dom.harmonicBtn) {
    dom.harmonicBtn.className = crateState.harmonicOnly ? 'chip active' : 'chip';
    dom.harmonicBtn.setAttribute('aria-pressed', crateState.harmonicOnly ? 'true' : 'false');
  }
}

function renderResults() {
  if (!dom?.resultsList) return;
  clear(dom.resultsList);

  if (crateState.loading) {
    dom.resultsList.appendChild(h('p', { class: 'deck-track-artist' }, 'Scanning crate...'));
    return;
  }
  if (crateState.error) {
    dom.resultsList.appendChild(h('div', { class: 'badge badge-alert' }, crateState.error));
  }
  if (!crateState.results.length) {
    dom.resultsList.appendChild(
      h('p', { class: 'deck-track-artist' }, 'No tracks matched. Try clearing filters or opening a local music folder.'),
    );
    return;
  }

  const ref = activeReferenceDeck();
  const refKey = ref?.keyCamelot || '';

  crateState.results.forEach((track, idx) => {
    const selected = idx === crateState.selectedIndex;
    const badge = getBadgeInfo(track);
    const bpmVal = Number(track.bpm);
    const bpmText = Number.isFinite(bpmVal) && bpmVal > 0 ? `${Math.round(bpmVal * 10) / 10} BPM` : 'Auto BPM';
    const keyText = track.key_camelot || '';
    const rel = refKey && keyText ? camelotRelation(refKey, keyText) : null;
    const durSec = Number(track.duration_sec ?? (track.duration_ms ? track.duration_ms / 1000 : 0));
    const durText = durSec > 0 ? formatTime(durSec) : '';

    const row = h('div', {
      class: `crate-row${selected ? ' active' : ''}${rel && rel !== 'CLASH' ? ' harmonic-glow' : ''}`,
      role: 'option',
      'aria-selected': selected ? 'true' : 'false',
      dataset: { idx: String(idx) },
      onClick: () => {
        crateState.selectedIndex = idx;
        highlightSelection();
      },
    });

    const meta = h('div', { class: 'deck-meta' }, [
      h('div', { class: 'deck-track-title' }, `${track.artist || 'Unknown'} - ${track.title || 'Untitled'}`),
      h('div', { class: 'row-actions' }, [
        h('span', { class: badge.cls }, badge.text),
        h('span', { class: 'deck-track-artist tabular' }, `${bpmText}${keyText ? ` | ${keyText}` : ''}${durText ? ` | ${durText}` : ''}`),
        rel ? h('span', { class: rel === 'CLASH' ? 'badge badge-alert' : 'badge badge-live' }, rel) : null,
      ]),
    ]);

    const actionsWrap = h('div', { class: 'row-actions' });
    if (track.playable_reason === 'drm_m4p' || track.playable_reason === 'unsupported') {
      actionsWrap.appendChild(h('span', { class: 'badge badge-alert' }, 'Blocked'));
    } else {
      actionsWrap.appendChild(
        h(
          'button',
          {
            type: 'button',
            class: 'btn btn-primary btn-sm',
            onClick: (ev) => {
              ev.stopPropagation();
              loadSelectedToDeck('A', track);
            },
          },
          'Deck A',
        ),
      );
      actionsWrap.appendChild(
        h(
          'button',
          {
            type: 'button',
            class: 'btn btn-secondary btn-sm',
            onClick: (ev) => {
              ev.stopPropagation();
              loadSelectedToDeck('B', track);
            },
          },
          'Deck B',
        ),
      );
      actionsWrap.appendChild(
        h(
          'button',
          {
            type: 'button',
            class: 'btn btn-ghost btn-sm',
            onClick: (ev) => {
              ev.stopPropagation();
              appCtx?.enqueueTrack?.(track);
              appCtx?.toast?.(`Queued ${track.title || 'track'}`, 'info');
            },
          },
          [icon('plus', 14), 'Queue'],
        ),
      );
    }

    row.appendChild(meta);
    row.appendChild(actionsWrap);
    dom.resultsList.appendChild(row);
  });
}

function highlightSelection() {
  if (!dom?.resultsList) return;
  const rows = dom.resultsList.querySelectorAll('[role="option"]');
  rows.forEach((el, idx) => {
    const isSel = idx === crateState.selectedIndex;
    el.setAttribute('aria-selected', isSel ? 'true' : 'false');
    el.classList.toggle('active', isSel);
    if (isSel) {
      el.scrollIntoView({ block: 'nearest' });
    }
  });
}

function handleDialogKeydown(ev) {
  const count = crateState.results.length;
  if (ev.key === 'ArrowDown' && count > 0) {
    ev.preventDefault();
    crateState.selectedIndex = (crateState.selectedIndex + 1) % count;
    highlightSelection();
    return;
  }
  if (ev.key === 'ArrowUp' && count > 0) {
    ev.preventDefault();
    crateState.selectedIndex = (crateState.selectedIndex - 1 + count) % count;
    highlightSelection();
    return;
  }
  if (ev.key === 'Enter' && count > 0) {
    const active = crateState.results[crateState.selectedIndex];
    if (active) {
      ev.preventDefault();
      loadSelectedToDeck('A', active);
    }
    return;
  }

  const inInput = ev.target === dom?.searchInput;
  if ((!inInput || ev.altKey) && (ev.key === '1' || ev.key === '2') && count > 0) {
    const active = crateState.results[crateState.selectedIndex];
    if (active) {
      ev.preventDefault();
      loadSelectedToDeck(ev.key === '1' ? 'A' : 'B', active);
    }
  }
}

function buildDialog() {
  if (!dialogRoot) return;
  clear(dialogRoot);

  const searchInput = h('input', {
    type: 'search',
    class: 'search-input',
    placeholder: 'Search artist, title, BPM, or Camelot key (Cmd+K)',
    'aria-label': 'Search Crate',
    onInput: (ev) => {
      crateState.query = ev.target.value;
      appCtx?.actions?.setCrateQuery(crateState.query);
      scheduleSearch();
    },
  });

  const chipsWrap = h(
    'div',
    { class: 'chip-group', role: 'group', 'aria-label': 'Crate sources' },
    SOURCES.map((src) =>
      h(
        'button',
        {
          type: 'button',
          class: src.id === crateState.source ? 'chip active' : 'chip',
          dataset: { source: src.id },
          'aria-pressed': src.id === crateState.source ? 'true' : 'false',
          onClick: () => {
            crateState.source = src.id;
            updateSourceChips();
            runSearch();
          },
        },
        src.label,
      ),
    ),
  );

  const harmonicBtn = h(
    'button',
    {
      type: 'button',
      class: crateState.harmonicOnly ? 'chip active' : 'chip',
      'aria-pressed': crateState.harmonicOnly ? 'true' : 'false',
      onClick: () => {
        crateState.harmonicOnly = !crateState.harmonicOnly;
        updateSourceChips();
        runSearch();
      },
    },
    [icon('sparkles', 14), 'Harmonic Match'],
  );

  const localFolderBtn = h(
    'button',
    {
      type: 'button',
      class: 'btn btn-secondary btn-sm',
      onClick: () => appCtx?.openLocalFolderPicker?.().then(() => runSearch()),
    },
    [icon('folder', 14), 'Open Folder'],
  );

  const localFilesBtn = h(
    'button',
    {
      type: 'button',
      class: 'btn btn-secondary btn-sm',
      onClick: () => appCtx?.openLocalFilePicker?.().then(() => runSearch()),
    },
    [icon('upload', 14), 'Pick Files'],
  );

  const reconnectBtn = h(
    'button',
    {
      type: 'button',
      class: 'btn btn-secondary btn-sm hidden',
      onClick: () => appCtx?.reconnectSavedFolder?.().then(() => runSearch()),
    },
    [icon('refresh', 14), 'Reconnect Folder'],
  );

  const clearLocalBtn = h(
    'button',
    {
      type: 'button',
      class: 'btn btn-ghost btn-sm hidden',
      onClick: () => appCtx?.clearLocalLibrary?.().then(() => runSearch()),
    },
    'Clear Local',
  );

  const demoMixBtn = h(
    'button',
    {
      type: 'button',
      class: 'btn btn-primary btn-sm',
      onClick: async () => {
        await appCtx?.loadDemoMix?.();
        dialogRoot.close();
      },
    },
    [icon('music', 14), 'Load Demo Mix (A + B)'],
  );

  const cloudSyncBtn = h(
    'button',
    {
      type: 'button',
      class: 'btn btn-secondary btn-sm',
      onClick: async () => {
        const st = appCtx?.store?.getState();
        if (!st?.auth?.authenticated) {
          window.location.assign(resolveApiUrl('auth/login'));
          return;
        }
        const tracksToSave = (st.crate?.queue || []).length > 0
          ? st.crate.queue
          : [st.decks?.A?.track, st.decks?.B?.track].filter(Boolean);
        try {
          const saved = await saveCloudCrate(appCtx, `Crate ${new Date().toISOString().slice(0, 10)}`, tracksToSave);
          appCtx?.toast?.(`Saved "${saved?.name || 'Crate'}" to cloud profile`, 'live');
          syncLocalButtons();
        } catch (err) {
          appCtx?.toast?.(`Cloud crate save failed: ${err.message}`, 'alert');
        }
      },
    },
    [icon('cloud', 14), 'Save Cloud Crate'],
  );

  const scanBtn = h(
    'button',
    {
      type: 'button',
      class: 'btn btn-ghost btn-sm',
      onClick: async () => {
        try {
          await apiPost('api/library/scan', {});
          appCtx?.toast?.('Server library scan started', 'live');
          setTimeout(() => runSearch(), 600);
        } catch (err) {
          appCtx?.toast?.(`Scan unavailable: ${err.message}`, 'alert');
        }
      },
    },
    [icon('refresh', 14), 'Scan Server'],
  );

  const resultsList = h('div', {
    class: 'crate-list',
    role: 'listbox',
    'aria-label': 'Crate tracks',
  });

  const inner = h(
    'div',
    { class: 'crate-dialog-inner', onKeydown: handleDialogKeydown },
    [
      h('div', { class: 'crate-dialog-head' }, [
        h('div', { class: 'row-actions' }, [
          icon('search', 18),
          h('h2', { class: 'panel-card-title' }, 'SoundHub Crate & Local Loader'),
        ]),
        h(
          'button',
          {
            type: 'button',
            class: 'btn btn-ghost btn-sm',
            'aria-label': 'Close crate dialog',
            onClick: () => dialogRoot.close(),
          },
          icon('close', 16),
        ),
      ]),
      h('div', { class: 'crate-dialog-body' }, [
        searchInput,
        h('div', { class: 'toolbar' }, [chipsWrap, harmonicBtn]),
        h('div', { class: 'toolbar' }, [demoMixBtn, localFolderBtn, reconnectBtn, localFilesBtn, clearLocalBtn, cloudSyncBtn, scanBtn]),
        h(
          'div',
          { class: 'deck-track-artist' },
          'Shortcuts: Up/Down select, Enter or 1 load Deck A, 2 load Deck B, Esc close. Local files stay on your device (zero server upload).',
        ),
        resultsList,
      ]),
    ],
  );

  dialogRoot.addEventListener('close', () => {
    appCtx?.actions?.setCrateOpen(false);
  });

  dom = { searchInput, chipsWrap, harmonicBtn, reconnectBtn, clearLocalBtn, cloudSyncBtn, resultsList };
  dialogRoot.appendChild(inner);
}

function syncLocalButtons() {
  const st = appCtx?.store?.getState();
  const hasLocal = Array.isArray(st?.localFiles) && st.localFiles.length > 0;
  const saved = st?.savedLocalFolder;
  if (dom?.reconnectBtn) {
    dom.reconnectBtn.classList.toggle('hidden', !saved || hasLocal);
    if (saved?.name) {
      dom.reconnectBtn.textContent = `Reconnect ${saved.name}`;
    }
  }
  if (dom?.clearLocalBtn) {
    dom.clearLocalBtn.classList.toggle('hidden', !hasLocal && !saved);
  }
  if (dom?.cloudSyncBtn) {
    const isAuth = Boolean(st?.auth?.authenticated);
    clear(dom.cloudSyncBtn);
    if (isAuth) {
      const count = Array.isArray(st?.cloudCrates) ? st.cloudCrates.length : 0;
      mount(dom.cloudSyncBtn, [icon('cloud', 14), `Save Cloud Crate (${count})`]);
    } else if (st?.auth?.oauthConfigured) {
      mount(dom.cloudSyncBtn, [icon('logIn', 14), 'Sign in to Sync Crates']);
    } else {
      dom.cloudSyncBtn.classList.add('hidden');
    }
  }
}

export function initCrateDialog(dialogEl, ctx) {
  dialogRoot = dialogEl;
  appCtx = ctx;
  buildDialog();
  syncLocalButtons();
}

export function openCrate(initialQuery = '', initialSource = '') {
  if (!dialogRoot) return;
  if (typeof initialQuery === 'string' && initialQuery.length > 0) {
    crateState.query = initialQuery;
    if (dom?.searchInput) dom.searchInput.value = initialQuery;
  }
  if (typeof initialSource === 'string' && SOURCES.some((s) => s.id === initialSource)) {
    crateState.source = initialSource;
    updateSourceChips();
  }
  syncLocalButtons();
  appCtx?.actions?.setCrateOpen(true);
  if (!dialogRoot.open) {
    dialogRoot.showModal();
  }
  dom?.searchInput?.focus();
  runSearch();
}
