import { apiGet, apiPost, resolveApiUrl } from './api.js';
import { camelotRelation, isHarmonicMatch } from './camelot.js';
import { formatTime, h, clear, mount } from './dom.js';
import { icon } from './icons.js';
import { saveCloudCrate } from './profile-sync.js';

const TABS = [
  { id: 'library', label: 'Library' },
  { id: 'stream', label: 'Stream' },
  { id: 'spotify', label: 'Spotify Link' },
  { id: 'media_server', label: 'Media Server' },
  { id: 'demo', label: 'Demo' },
  { id: 'local_file', label: 'Local Files' },
];

let dialogRoot = null;
let appCtx = null;

const crateState = {
  tab: 'stream',
  userPickedTab: false,
  targetDeck: null, // 'A' | 'B' | null
  onPickForBeatbox: null,
  query: '',
  harmonicOnly: false,
  loading: false,
  error: null,
  results: [],
  playlists: [],
  selectedPlaylistId: null,
  spotifyUrl: '',
  spotifyMeta: null,
  discoveredServers: [],
  discovering: false,
  dlnaFolderStack: [],
  dlnaActiveServer: null,
  dlnaFolders: [],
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
  if (track.source === 'audius') {
    return { text: 'Audius', cls: 'badge badge-live' };
  }
  if (track.source === 'subsonic') {
    return { text: 'Media Server', cls: 'badge badge-live' };
  }
  if (track.source === 'dlna') {
    return { text: 'LAN DLNA', cls: 'badge badge-live' };
  }
  if (track.source === 'preview' || track.playable_reason === 'preview_30s') {
    return { text: '30s Preview', cls: 'badge badge-info' };
  }
  if (track.playable_reason === 'unmatched') {
    return { text: 'Unmatched', cls: 'badge badge-alert' };
  }
  if (track.source === 'local_file') {
    if (track.playable_reason === 'drm_m4p') {
      return { text: 'M4P DRM', cls: 'badge badge-alert' };
    }
    return { text: 'Local File', cls: 'badge badge-live' };
  }
  const reason = track.playable_reason;
  if (reason === 'drm_m4p') return { text: 'M4P DRM', cls: 'badge badge-alert' };
  if (reason === 'transcode') return { text: 'Transcode', cls: 'badge badge-info' };
  if (reason === 'unsupported') return { text: 'Unsupported', cls: 'badge badge-alert' };
  if (track.catalog_source === 'sftp') return { text: 'NAS', cls: 'badge badge-live' };
  return { text: 'Library', cls: 'badge badge-live' };
}

function libraryTrackTotal() {
  return Number(appCtx?.store?.getState()?.status?.library?.total_tracks || 0);
}

function hasServerLibrary() {
  const st = appCtx?.store?.getState();
  const caps = st?.capabilities || {};
  return libraryTrackTotal() > 0 || Boolean(caps.localLibrary || caps.sftpLibrary || caps.gcsLibrary);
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
  const source = opts.source || crateState.tab;
  const query = opts.query != null ? opts.query : crateState.query;
  const st = appCtx?.store?.getState();
  const demo = Array.isArray(st?.demoTracks) ? st.demoTracks : [];
  const local = Array.isArray(st?.localFiles) ? st.localFiles : [];

  if (source === 'demo') return filterAndRank(demo);
  if (source === 'local_file') return filterAndRank(local);

  if (source === 'library') {
    const qp = new URLSearchParams({ limit: '50' });
    if (query.trim()) qp.set('q', query.trim());
    if (crateState.harmonicOnly) {
      const ref = activeReferenceDeck();
      if (ref?.keyCamelot) qp.set('harmonic_of', ref.keyCamelot);
    }
    const res = await apiGet(`api/tracks?${qp.toString()}`, { signal: opts.signal });
    const rows = Array.isArray(res?.tracks) ? res.tracks : [];
    return rows.map((t) => ({
      ...t,
      catalog_source: t.source || 'local',
      source: 'library',
    }));
  }

  if (source === 'stream') {
    const qStr = query.trim();
    const path = qStr
      ? `api/sources/audius/search?q=${encodeURIComponent(qStr)}&limit=24`
      : 'api/sources/audius/trending?limit=20';
    const res = await apiGet(path, { signal: opts.signal });
    return Array.isArray(res?.tracks) ? res.tracks : [];
  }

  if (source === 'media_server') {
    const out = [];
    if (st?.mediaServer?.connected) {
      try {
        const res = await apiGet(`api/sources/subsonic/tracks?q=${encodeURIComponent(query.trim())}&limit=30`, { signal: opts.signal });
        if (Array.isArray(res?.tracks)) out.push(...res.tracks);
      } catch {
        // ignore transient server error
      }
    }
    return out;
  }

  return [...local, ...demo];
}

async function runTabLoad() {
  if (crateState.abortCtrl) {
    crateState.abortCtrl.abort();
  }
  const ctrl = new AbortController();
  crateState.abortCtrl = ctrl;
  crateState.error = null;

  if (crateState.tab === 'spotify') {
    crateState.loading = false;
    renderAll();
    return;
  }

  crateState.loading = true;
  renderResults();

  try {
    if (crateState.tab === 'stream' && !crateState.query.trim() && crateState.playlists.length === 0) {
      apiGet('api/sources/audius/playlists?limit=8', { signal: ctrl.signal })
        .then((res) => {
          if (Array.isArray(res?.playlists)) {
            crateState.playlists = res.playlists;
            renderAuxPanel();
          }
        })
        .catch(() => {});
    }
    if (crateState.tab === 'media_server' && appCtx?.store?.getState()?.sourceCaps?.subsonic_enabled !== false) {
      apiGet('api/sources/media-server', { signal: ctrl.signal })
        .then((res) => {
          if (res?.subsonic) {
            appCtx?.actions?.setMediaServer(res.subsonic);
            renderAuxPanel();
          }
        })
        .catch(() => {});
    }

    if (crateState.tab === 'media_server' && crateState.dlnaActiveServer) {
      const curFolder = crateState.dlnaFolderStack[crateState.dlnaFolderStack.length - 1] || '0';
      const dlnaRes = await apiGet(
        `api/sources/dlna/browse?server_id=${encodeURIComponent(crateState.dlnaActiveServer.id)}&object_id=${encodeURIComponent(curFolder)}`,
        { signal: ctrl.signal },
      );
      if (crateState.abortCtrl !== ctrl) return;
      crateState.dlnaFolders = Array.isArray(dlnaRes?.containers) ? dlnaRes.containers : [];
      crateState.results = Array.isArray(dlnaRes?.tracks) ? dlnaRes.tracks : [];
      crateState.loading = false;
      renderAll();
      return;
    }

    const items = await searchCrateItems({ source: crateState.tab, query: crateState.query, signal: ctrl.signal });
    if (crateState.abortCtrl !== ctrl) return;
    crateState.results = items;
    crateState.selectedIndex = 0;
    crateState.loading = false;
    appCtx?.actions?.setCrateItems(items);
    renderAll();
  } catch (err) {
    if (err?.name === 'AbortError') return;
    crateState.loading = false;
    crateState.error = err.message || 'Could not load tracks';
    renderAll();
  }
}

function scheduleSearch() {
  if (crateState.debounceTimer) clearTimeout(crateState.debounceTimer);
  crateState.debounceTimer = setTimeout(() => {
    crateState.debounceTimer = null;
    runTabLoad();
  }, 220);
}

function handlePickTrack(deckId, track) {
  if (!track) return;
  if (typeof crateState.onPickForBeatbox === 'function') {
    const cb = crateState.onPickForBeatbox;
    crateState.onPickForBeatbox = null;
    dialogRoot?.close?.();
    cb(track);
    return;
  }
  appCtx?.loadDeck?.(deckId, track);
  dialogRoot?.close?.();
}

async function loadPairToDecks(tracks) {
  const playable = (tracks || []).filter(
    (t) => t && t.playable_reason !== 'drm_m4p' && t.playable_reason !== 'unsupported' && t.playable_reason !== 'unmatched',
  );
  if (!playable.length) {
    appCtx?.toast?.('No playable tracks available in selection', 'alert');
    return;
  }
  await appCtx?.loadDeck?.('A', playable[0]);
  if (playable[1]) {
    await appCtx?.loadDeck?.('B', playable[1]);
  }
  appCtx?.toast?.(`Loaded ${playable.slice(0, 2).map((t) => t.title).join(' + ')}`, 'live');
  dialogRoot?.close?.();
}

async function runSpotifyResolve() {
  const urlVal = crateState.spotifyUrl.trim();
  if (!urlVal) {
    crateState.error = 'Paste a Spotify playlist, album, or track link first.';
    renderAll();
    return;
  }
  crateState.loading = true;
  crateState.error = null;
  renderAll();
  try {
    const res = await apiPost('api/sources/spotify/resolve', { url: urlVal });
    crateState.spotifyMeta = res;
    crateState.results = Array.isArray(res?.tracks) ? res.tracks : [];
    crateState.loading = false;
    renderAll();
  } catch (err) {
    crateState.loading = false;
    crateState.error = err.message || 'Spotify link match failed';
    renderAll();
  }
}

async function runLanScan() {
  crateState.discovering = true;
  renderAuxPanel();
  try {
    const res = await apiGet('api/sources/discover');
    crateState.discoveredServers = Array.isArray(res?.servers) ? res.servers : [];
    appCtx?.actions?.setDiscoveredServers(crateState.discoveredServers);
  } catch (err) {
    appCtx?.toast?.(`LAN scan note: ${err.message}`, 'info');
  } finally {
    crateState.discovering = false;
    renderAuxPanel();
  }
}

function updateTabButtons() {
  if (!dom?.tabsWrap) return;
  const showLib = hasServerLibrary();
  const total = libraryTrackTotal();
  if (crateState.tab === 'library' && !showLib) {
    crateState.tab = 'stream';
  }
  for (const btn of dom.tabsWrap.querySelectorAll('button[data-tab]')) {
    const tabId = btn.dataset.tab;
    if (tabId === 'library') {
      btn.classList.toggle('hidden', !showLib);
      btn.textContent = total > 0 ? `Library (${total.toLocaleString()})` : 'Library';
    }
    const active = tabId === crateState.tab;
    btn.className = `${active ? 'chip active' : 'chip'}${tabId === 'library' && !showLib ? ' hidden' : ''}`;
    btn.setAttribute('aria-pressed', active ? 'true' : 'false');
  }
  if (dom?.harmonicBtn) {
    dom.harmonicBtn.className = crateState.harmonicOnly ? 'chip active' : 'chip';
    dom.harmonicBtn.setAttribute('aria-pressed', crateState.harmonicOnly ? 'true' : 'false');
  }
  if (dom?.searchInput) {
    const showSearch = crateState.tab !== 'spotify';
    dom.searchInput.classList.toggle('hidden', !showSearch);
  }
  if (dom?.titleEl) {
    if (typeof crateState.onPickForBeatbox === 'function') {
      dom.titleEl.textContent = 'Pick Sample for Beatbox Pad';
    } else if (crateState.targetDeck) {
      dom.titleEl.textContent = `Load Track to Deck ${crateState.targetDeck}`;
    } else {
      dom.titleEl.textContent = 'SoundHub Crate';
    }
  }
}

function renderAuxPanel() {
  if (!dom?.auxPanel) return;
  clear(dom.auxPanel);
  const st = appCtx?.store?.getState();

  if (crateState.tab === 'library') {
    const total = libraryTrackTotal();
    const isSftp = Boolean(st?.capabilities?.sftpLibrary);
    const desc = total > 0
      ? `${total.toLocaleString()} ${isSftp ? 'NAS library' : 'server library'} tracks ready for instant dual-deck and speaker playback.`
      : 'Server music catalog ready.';
    const loadPairBtn = crateState.results.length >= 2
      ? h('button', {
        type: 'button',
        class: 'btn btn-primary btn-sm',
        onClick: () => loadPairToDecks(crateState.results),
      }, [icon('music', 14), 'Load Top 2 (A+B)'])
      : null;
    mount(dom.auxPanel, [
      h('div', { class: 'crate-aux-row' }, [
        h('span', { class: 'deck-track-artist' }, desc),
        loadPairBtn,
      ]),
    ]);
    return;
  }

  if (crateState.tab === 'stream') {
    if (crateState.playlists.length > 0) {
      const chips = crateState.playlists.slice(0, 6).map((pl) =>
        h('button', {
          type: 'button',
          class: crateState.selectedPlaylistId === pl.id ? 'chip active' : 'chip',
          onClick: async () => {
            crateState.selectedPlaylistId = pl.id;
            crateState.loading = true;
            renderAll();
            try {
              const res = await apiGet(`api/sources/audius/playlists/${encodeURIComponent(pl.id)}`);
              crateState.results = Array.isArray(res?.tracks) ? res.tracks : [];
            } catch (err) {
              crateState.error = err.message;
            } finally {
              crateState.loading = false;
              renderAll();
            }
          },
        }, `${pl.name} (${pl.track_count || '?'})`),
      );
      const loadPairBtn = crateState.results.length >= 2
        ? h('button', {
          type: 'button',
          class: 'btn btn-primary btn-sm',
          onClick: () => loadPairToDecks(crateState.results),
        }, [icon('music', 14), 'Load Top 2 (A+B)'])
        : null;
      mount(dom.auxPanel, [
        h('div', { class: 'crate-aux-row' }, [
          h('span', { class: 'deck-track-artist' }, 'Zero-login Audius playlists and trending tracks:'),
          loadPairBtn,
        ]),
        h('div', { class: 'chip-group' }, chips),
      ]);
    }
    return;
  }

  if (crateState.tab === 'spotify') {
    const spInput = h('input', {
      type: 'url',
      class: 'search-input',
      placeholder: 'Paste Spotify playlist, album, or track URL...',
      value: crateState.spotifyUrl,
      'aria-label': 'Spotify playlist or track URL',
      onInput: (ev) => {
        crateState.spotifyUrl = ev.target.value;
      },
      onKeydown: (ev) => {
        if (ev.key === 'Enter') {
          ev.preventDefault();
          runSpotifyResolve();
        }
      },
    });
    const matchBtn = h('button', {
      type: 'button',
      class: 'btn btn-primary',
      onClick: runSpotifyResolve,
    }, [icon('link', 14), 'Match Tracks']);

    mount(dom.auxPanel, [
      h('div', { class: 'crate-spotify-bar' }, [spInput, matchBtn]),
      h('p', { class: 'deck-track-artist' }, 'Spotify DRM blocks dual-deck mixing directly, so SoundHub resolves playlist tracks into full Library, Media Server, or Audius streams, plus 30s preview fallback.'),
    ]);

    if (crateState.spotifyMeta) {
      const m = crateState.spotifyMeta;
      mount(dom.auxPanel, h('div', { class: 'crate-aux-row' }, [
        h('span', { class: 'badge badge-live' }, `${m.playlist_name}: ${m.matched_full} full, ${m.matched_preview} previews`),
        h('button', {
          type: 'button',
          class: 'btn btn-primary btn-sm',
          onClick: () => loadPairToDecks(crateState.results),
        }, 'Load Top 2 to A & B'),
      ]));
    }
    return;
  }

  if (crateState.tab === 'media_server') {
    const ms = st?.mediaServer || {};
    const lanEnabled = Boolean(st?.sourceCaps?.lan_discovery_enabled);
    const subsonicEnabled = st?.sourceCaps?.subsonic_enabled !== false;

    if (!subsonicEnabled) {
      mount(dom.auxPanel, [
        h('div', { class: 'crate-aux-row' }, [
          h('span', { class: 'badge' }, 'Personal OpenSubsonic / LAN media servers disabled in cloud mode'),
        ]),
      ]);
      return;
    }

    const statusBadge = ms.connected
      ? h('span', { class: 'badge badge-live' }, `Connected: ${ms.host || ms.url} (${ms.type || 'subsonic'})`)
      : h('span', { class: 'badge' }, 'No OpenSubsonic / Navidrome connected');

    const urlInp = h('input', {
      type: 'url',
      class: 'search-input',
      placeholder: 'Navidrome / Subsonic URL (e.g. http://192.168.10.20:4533)',
      value: ms.url || '',
      'aria-label': 'Media server URL',
    });
    const userInp = h('input', {
      type: 'text',
      class: 'search-input',
      placeholder: 'Username',
      value: ms.username || '',
      'aria-label': 'Media server username',
    });
    const passInp = h('input', {
      type: 'password',
      class: 'search-input',
      placeholder: 'Password or token',
      'aria-label': 'Media server password',
    });

    const connectBtn = h('button', {
      type: 'button',
      class: 'btn btn-primary btn-sm',
      onClick: async () => {
        try {
          const res = await apiPost('api/sources/media-server/connect', {
            url: urlInp.value.trim(),
            username: userInp.value.trim(),
            password: passInp.value,
          });
          if (res?.subsonic) appCtx?.actions?.setMediaServer(res.subsonic);
          appCtx?.toast?.('Connected personal media server', 'live');
          runTabLoad();
        } catch (err) {
          appCtx?.toast?.(`Connection failed: ${err.message}`, 'alert');
        }
      },
    }, [icon('server', 14), 'Connect']);

    const disconnectBtn = ms.connected
      ? h('button', {
        type: 'button',
        class: 'btn btn-ghost btn-sm',
        onClick: async () => {
          const res = await apiPost('api/sources/media-server/disconnect', {});
          if (res?.subsonic) appCtx?.actions?.setMediaServer(res.subsonic);
          runTabLoad();
        },
      }, 'Disconnect')
      : null;

    const scanLanBtn = lanEnabled
      ? h('button', {
        type: 'button',
        class: 'btn btn-secondary btn-sm',
        disabled: crateState.discovering,
        onClick: runLanScan,
      }, [icon('radio', 14), crateState.discovering ? 'Scanning LAN...' : 'Scan Local Network'])
      : null;

    mount(dom.auxPanel, [
      h('div', { class: 'crate-aux-row' }, [statusBadge, scanLanBtn, disconnectBtn]),
      h('div', { class: 'crate-server-form' }, [urlInp, userInp, passInp, connectBtn]),
    ]);

    if (crateState.discoveredServers.length > 0) {
      const srvList = h('div', { class: 'crate-discovered-list' }, crateState.discoveredServers.map((srv) =>
        h('div', { class: 'crate-row' }, [
          h('div', { class: 'deck-meta' }, [
            h('div', { class: 'deck-track-title' }, srv.name),
            h('div', { class: 'deck-track-artist' }, `${srv.kind.toUpperCase()} via ${srv.discovered_via} (${srv.url || srv.host})`),
          ]),
          srv.kind === 'subsonic'
            ? h('button', {
              type: 'button',
              class: 'btn btn-secondary btn-sm',
              onClick: () => {
                urlInp.value = srv.url || '';
                userInp.focus();
              },
            }, 'Use Server')
            : srv.kind === 'dlna'
              ? h('button', {
                type: 'button',
                class: 'btn btn-primary btn-sm',
                onClick: () => {
                  crateState.dlnaActiveServer = srv;
                  crateState.dlnaFolderStack = ['0'];
                  runTabLoad();
                },
              }, 'Browse DLNA')
              : h('button', {
                type: 'button',
                class: 'btn btn-secondary btn-sm',
                onClick: () => apiPost('api/library/scan', {}).then(() => appCtx?.toast?.('Server scan started', 'live')).catch(() => {}),
              }, 'Scan'),
        ]),
      ));
      mount(dom.auxPanel, srvList);
    }

    if (crateState.dlnaActiveServer) {
      const backBtn = h('button', {
        type: 'button',
        class: 'btn btn-ghost btn-sm',
        onClick: () => {
          if (crateState.dlnaFolderStack.length > 1) {
            crateState.dlnaFolderStack.pop();
          } else {
            crateState.dlnaActiveServer = null;
            crateState.dlnaFolders = [];
          }
          runTabLoad();
        },
      }, [icon('arrowLeft', 14), crateState.dlnaFolderStack.length > 1 ? 'Up Folder' : 'Exit DLNA']);

      const folderChips = crateState.dlnaFolders.map((f) =>
        h('button', {
          type: 'button',
          class: 'chip',
          onClick: () => {
            crateState.dlnaFolderStack.push(f.id);
            runTabLoad();
          },
        }, [icon('folder', 14), f.title]),
      );
      mount(dom.auxPanel, [
        h('div', { class: 'crate-aux-row' }, [
          backBtn,
          h('span', { class: 'badge badge-info' }, `DLNA: ${crateState.dlnaActiveServer.name}`),
        ]),
        folderChips.length ? h('div', { class: 'chip-group' }, folderChips) : null,
      ]);
    }
    return;
  }

  if (crateState.tab === 'demo') {
    mount(dom.auxPanel, h('div', { class: 'crate-aux-row' }, [
      h('span', { class: 'deck-track-artist' }, 'Zero-setup Web Audio synth tracks ready offline.'),
      h('button', {
        type: 'button',
        class: 'btn btn-primary btn-sm',
        onClick: async () => {
          await appCtx?.loadDemoMix?.();
          dialogRoot.close();
        },
      }, [icon('music', 14), 'Load Demo Mix (A + B)']),
    ]));
    return;
  }

  if (crateState.tab === 'local_file') {
    const canPickDir = typeof window !== 'undefined' && typeof window.showDirectoryPicker === 'function';
    const hasLocal = Array.isArray(st?.localFiles) && st.localFiles.length > 0;
    const saved = st?.savedLocalFolder;

    const pickFilesBtn = h('button', {
      type: 'button',
      class: 'btn btn-primary btn-sm',
      onClick: () => appCtx?.openLocalFilePicker?.().then(() => runTabLoad()),
    }, [icon('upload', 14), 'Pick Audio Files']);

    const pickFolderBtn = canPickDir
      ? h('button', {
        type: 'button',
        class: 'btn btn-secondary btn-sm',
        onClick: () => appCtx?.openLocalFolderPicker?.().then(() => runTabLoad()),
      }, [icon('folder', 14), 'Open Folder'])
      : null;

    const reconnectBtn = saved && !hasLocal
      ? h('button', {
        type: 'button',
        class: 'btn btn-secondary btn-sm',
        onClick: () => appCtx?.reconnectSavedFolder?.().then(() => runTabLoad()),
      }, [icon('refresh', 14), `Reconnect ${saved.name}`])
      : null;

    const clearBtn = hasLocal || saved
      ? h('button', {
        type: 'button',
        class: 'btn btn-ghost btn-sm',
        onClick: () => appCtx?.clearLocalLibrary?.().then(() => runTabLoad()),
      }, 'Clear Local')
      : null;

    mount(dom.auxPanel, [
      h('div', { class: 'toolbar' }, [pickFilesBtn, pickFolderBtn, reconnectBtn, clearBtn]),
      h('p', { class: 'deck-track-artist' }, 'Local files stay strictly on your device (MP3, M4A, FLAC, WAV, Opus, OGG).'),
    ]);
  }
}

function renderResults() {
  if (!dom?.resultsList) return;
  clear(dom.resultsList);

  if (crateState.loading) {
    dom.resultsList.appendChild(h('p', { class: 'deck-track-artist' }, 'Searching tracks...'));
    return;
  }
  if (crateState.error) {
    dom.resultsList.appendChild(h('div', { class: 'badge badge-alert' }, crateState.error));
  }
  if (!crateState.results.length) {
    const emptyMsg = crateState.tab === 'spotify'
      ? 'Paste any public Spotify playlist or track link above and tap Match Tracks.'
      : crateState.tab === 'local_file'
        ? 'No local files added yet. Tap Pick Audio Files or drop tracks onto the booth.'
        : 'No tracks matched yet. Try another search or switch tabs.';
    dom.resultsList.appendChild(h('p', { class: 'deck-track-artist' }, emptyMsg));
    return;
  }

  const ref = activeReferenceDeck();
  const refKey = ref?.keyCamelot || '';
  const pickingForBeatbox = typeof crateState.onPickForBeatbox === 'function';

  crateState.results.forEach((track, idx) => {
    const selected = idx === crateState.selectedIndex;
    const badge = getBadgeInfo(track);
    const bpmVal = Number(track.bpm);
    const bpmText = Number.isFinite(bpmVal) && bpmVal > 0 ? `${Math.round(bpmVal * 10) / 10} BPM` : '';
    const keyText = track.key_camelot || '';
    const rel = refKey && keyText ? camelotRelation(refKey, keyText) : null;
    const durSec = Number(track.duration_sec ?? (track.duration_ms ? track.duration_ms / 1000 : 0));
    const durText = durSec > 0 ? formatTime(durSec) : '';
    const blocked = track.playable_reason === 'drm_m4p' || track.playable_reason === 'unsupported' || track.playable_reason === 'unmatched';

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

    const subBits = [bpmText, keyText, durText].filter(Boolean).join(' | ');
    const meta = h('div', { class: 'deck-meta' }, [
      h('div', { class: 'deck-track-title' }, `${track.artist || 'Unknown'} - ${track.title || 'Untitled'}`),
      h('div', { class: 'row-actions' }, [
        h('span', { class: badge.cls }, badge.text),
        subBits ? h('span', { class: 'deck-track-artist tabular' }, subBits) : null,
        rel ? h('span', { class: rel === 'CLASH' ? 'badge badge-alert' : 'badge badge-live' }, rel) : null,
      ]),
    ]);

    const actionsWrap = h('div', { class: 'row-actions' });
    if (blocked) {
      actionsWrap.appendChild(h('span', { class: 'badge badge-alert' }, track.playable_reason === 'unmatched' ? 'Not found' : 'Blocked'));
    } else if (pickingForBeatbox) {
      actionsWrap.appendChild(
        h('button', {
          type: 'button',
          class: 'btn btn-primary btn-sm',
          onClick: (ev) => {
            ev.stopPropagation();
            handlePickTrack('A', track);
          },
        }, 'Load to Pad'),
      );
    } else if (crateState.targetDeck) {
      const tDeck = crateState.targetDeck;
      actionsWrap.appendChild(
        h('button', {
          type: 'button',
          class: 'btn btn-primary btn-sm',
          onClick: (ev) => {
            ev.stopPropagation();
            handlePickTrack(tDeck, track);
          },
        }, `Load Deck ${tDeck}`),
      );
    } else {
      actionsWrap.appendChild(
        h('button', {
          type: 'button',
          class: 'btn btn-primary btn-sm',
          onClick: (ev) => {
            ev.stopPropagation();
            handlePickTrack('A', track);
          },
        }, 'Deck A'),
      );
      actionsWrap.appendChild(
        h('button', {
          type: 'button',
          class: 'btn btn-secondary btn-sm',
          onClick: (ev) => {
            ev.stopPropagation();
            handlePickTrack('B', track);
          },
        }, 'Deck B'),
      );
    }

    row.appendChild(meta);
    row.appendChild(actionsWrap);
    dom.resultsList.appendChild(row);
  });
}

function renderAll() {
  updateTabButtons();
  renderAuxPanel();
  renderResults();
}

function highlightSelection() {
  if (!dom?.resultsList) return;
  const rows = dom.resultsList.querySelectorAll('[role="option"]');
  rows.forEach((el, idx) => {
    const isSel = idx === crateState.selectedIndex;
    el.setAttribute('aria-selected', isSel ? 'true' : 'false');
    el.classList.toggle('active', isSel);
    if (isSel) el.scrollIntoView({ block: 'nearest' });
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
  if (ev.key === 'Enter' && count > 0 && ev.target === dom?.searchInput) {
    const active = crateState.results[crateState.selectedIndex];
    if (active) {
      ev.preventDefault();
      handlePickTrack(crateState.targetDeck || 'A', active);
    }
  }
}

function buildDialog() {
  if (!dialogRoot) return;
  clear(dialogRoot);

  const titleEl = h('h2', { class: 'panel-card-title' }, 'SoundHub Crate');

  const searchInput = h('input', {
    type: 'search',
    class: 'search-input',
    placeholder: 'Search streaming, media server, or local tracks (Cmd+K)',
    'aria-label': 'Search Crate',
    onInput: (ev) => {
      crateState.query = ev.target.value;
      appCtx?.actions?.setCrateQuery(crateState.query);
      scheduleSearch();
    },
  });

  const tabsWrap = h(
    'div',
    { class: 'chip-group', role: 'group', 'aria-label': 'Crate sources' },
    TABS.map((tab) =>
      h('button', {
        type: 'button',
        class: tab.id === crateState.tab ? 'chip active' : 'chip',
        dataset: { tab: tab.id },
        'aria-pressed': tab.id === crateState.tab ? 'true' : 'false',
        onClick: () => {
          crateState.tab = tab.id;
          crateState.userPickedTab = true;
          crateState.selectedPlaylistId = null;
          crateState.results = [];
          renderAll();
          runTabLoad();
        },
      }, tab.label),
    ),
  );

  const harmonicBtn = h('button', {
    type: 'button',
    class: crateState.harmonicOnly ? 'chip active' : 'chip',
    'aria-pressed': crateState.harmonicOnly ? 'true' : 'false',
    onClick: () => {
      crateState.harmonicOnly = !crateState.harmonicOnly;
      updateTabButtons();
      renderResults();
    },
  }, [icon('sparkles', 14), 'Harmonic']);

  const cloudSyncBtn = h('button', {
    type: 'button',
    class: 'btn btn-secondary btn-sm',
    onClick: async () => {
      const st = appCtx?.store?.getState();
      if (!st?.auth?.authenticated) {
        window.location.assign(resolveApiUrl('auth/login'));
        return;
      }
      const tracksToSave = [st.decks?.A?.track, st.decks?.B?.track].filter(Boolean);
      try {
        const saved = await saveCloudCrate(appCtx, `Crate ${new Date().toISOString().slice(0, 10)}`, tracksToSave);
        appCtx?.toast?.(`Saved "${saved?.name || 'Crate'}" to cloud profile`, 'live');
      } catch (err) {
        appCtx?.toast?.(`Cloud crate save failed: ${err.message}`, 'alert');
      }
    },
  }, [icon('cloud', 14), 'Save Crate']);

  const auxPanel = h('div', { class: 'crate-aux-panel' });
  const resultsList = h('div', {
    class: 'crate-list',
    role: 'listbox',
    'aria-label': 'Crate tracks',
  });

  const inner = h('div', { class: 'crate-dialog-inner', onKeydown: handleDialogKeydown }, [
    h('div', { class: 'crate-dialog-head' }, [
      h('div', { class: 'row-actions' }, [icon('search', 18), titleEl]),
      h('div', { class: 'row-actions' }, [
        cloudSyncBtn,
        h('button', {
          type: 'button',
          class: 'btn btn-ghost btn-sm',
          'aria-label': 'Close crate dialog',
          onClick: () => dialogRoot.close(),
        }, icon('close', 16)),
      ]),
    ]),
    h('div', { class: 'crate-dialog-body' }, [
      h('div', { class: 'toolbar' }, [tabsWrap, harmonicBtn]),
      searchInput,
      auxPanel,
      resultsList,
    ]),
  ]);

  dialogRoot.addEventListener('close', () => {
    crateState.onPickForBeatbox = null;
    appCtx?.actions?.setCrateOpen(false, null);
  });
  dialogRoot.addEventListener('click', (ev) => {
    if (ev.target === dialogRoot) dialogRoot.close();
  });

  dom = { titleEl, searchInput, tabsWrap, harmonicBtn, cloudSyncBtn, auxPanel, resultsList };
  dialogRoot.appendChild(inner);
}

export function initCrateDialog(dialogEl, ctx) {
  dialogRoot = dialogEl;
  appCtx = ctx;
  buildDialog();
  appCtx?.store?.subscribe(() => {
    if (dialogRoot?.open) updateTabButtons();
  });
}

export function openCrate(optsOrQuery = '', initialSource = '') {
  if (!dialogRoot) return;
  let targetDeck = null;
  let query = '';
  let source = initialSource;
  let onPickForBeatbox = null;

  if (optsOrQuery && typeof optsOrQuery === 'object') {
    targetDeck = optsOrQuery.targetDeck === 'A' || optsOrQuery.targetDeck === 'B' ? optsOrQuery.targetDeck : null;
    query = typeof optsOrQuery.query === 'string' ? optsOrQuery.query : '';
    source = typeof optsOrQuery.initialSource === 'string' ? optsOrQuery.initialSource : '';
    onPickForBeatbox = typeof optsOrQuery.onPickForBeatbox === 'function' ? optsOrQuery.onPickForBeatbox : null;
  } else if (typeof optsOrQuery === 'string') {
    query = optsOrQuery;
  }

  crateState.targetDeck = targetDeck;
  crateState.onPickForBeatbox = onPickForBeatbox;
  if (query) {
    crateState.query = query;
    if (dom?.searchInput) dom.searchInput.value = query;
  }
  if (source && TABS.some((t) => t.id === source)) {
    crateState.tab = source;
  } else if (!crateState.userPickedTab) {
    crateState.tab = libraryTrackTotal() > 0 ? 'library' : 'stream';
  }
  if (crateState.tab === 'library' && !hasServerLibrary()) {
    crateState.tab = 'stream';
  }

  const st = appCtx?.store?.getState();
  if (dom?.cloudSyncBtn) {
    const showCloud = Boolean(st?.auth?.authenticated || st?.auth?.oauthConfigured);
    dom.cloudSyncBtn.classList.toggle('hidden', !showCloud);
  }

  appCtx?.actions?.setCrateOpen(true, targetDeck);
  if (!dialogRoot.open) {
    dialogRoot.showModal();
  }
  renderAll();
  if (crateState.tab !== 'spotify') {
    dom?.searchInput?.focus();
  }
  runTabLoad();
}
