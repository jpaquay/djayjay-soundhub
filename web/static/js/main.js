import { apiBase, apiGet, apiPost, apiPut, resolveApiUrl, subscribeEvents } from './api.js';
import { h, clear, mount } from './dom.js';
import { icon } from './icons.js';
import { store, actions, isLibrarySource } from './state.js';
import { AudioEngine } from './audio-engine.js';
import { getDemoCatalog } from './demo-synth.js';
import {
  clearAllObjectUrls,
  forgetSavedLocalFolder,
  getSavedLocalFolder,
  ingestLocalFiles,
  pickLocalFolder,
  reconnectSavedLocalFolder,
  saveLocalTrackMeta,
} from './local-files.js';
import { initMidi } from './midi-controller.js';
import { createWakeLockManager } from './wake-lock.js';
import { initMediaSession } from './media-session.js';
import { initProfilePopover, refreshAuthState, renderAuthBadge, renderProfilePopover } from './auth.js';
import {
  getSavedTrackCues,
  hydrateAuthenticatedProfile,
  saveTrackCues,
  schedulePreferenceSync,
} from './profile-sync.js';
import { initDjConsole, onActivate as onConsoleActivate } from './dj-console.js';
import { initOutputPopover, refreshBrowserAudioDevices, refreshOutputs, updateOutputsInPlace } from './output-popover.js';
import { initCrateDialog, openCrate } from './crate-dialog.js';
import { BeatboxEngine } from './beatbox-engine.js';
import { initQuickTour, openGuideDialog, stopQuickTour } from './quick-tour.js';

let sseCleanup = null;
let midiController = null;
let wakeLock = null;
let mediaSession = null;
let focusedDeck = 'A';
let queueCursor = -1;

function uint8ToBase64(bytes) {
  let binary = '';
  const chunk = 0x8000;
  for (let i = 0; i < bytes.length; i += chunk) {
    binary += String.fromCharCode(...bytes.subarray(i, i + chunk));
  }
  return btoa(binary);
}

function hydrateStaticIcons() {
  for (const el of document.querySelectorAll('[data-icon]')) {
    const name = el.getAttribute('data-icon');
    if (!name) continue;
    const size = el.classList.contains('brand-mark')
      ? 20
      : el.classList.contains('footer-icon')
        ? 14
        : 16;
    clear(el);
    el.appendChild(icon(name, size));
  }
}

function persistWorkerAnalysis(data) {
  if (!data || data.trackId == null || data.error) return;
  actions.cacheAnalysis(data.trackId, data);

  // Persist local file analysis to IndexedDB
  const localMatch = store.getState().localFiles.find((f) => f.id === data.trackId);
  if (localMatch && localMatch.localKey) {
    saveLocalTrackMeta(localMatch.localKey, {
      bpm: data.bpm,
      beat_offset_ms: data.beat_offset_ms,
      key_camelot: data.key_camelot,
      lufs_integrated: data.lufs_integrated,
      replay_gain_db: data.replay_gain_db,
      mix_in_ms: data.mix_in_ms,
      mix_out_ms: data.mix_out_ms,
      peaks: data.peaks,
    });
    return;
  }

  const trackId = Number(data.trackId);
  if (!Number.isFinite(trackId) || trackId <= 0) return;

  apiPut(`api/dj/analysis/${trackId}`, {
    bpm: data.bpm,
    beat_offset_ms: data.beat_offset_ms,
    key_camelot: data.key_camelot,
    key_confidence: data.key_confidence,
    lufs_integrated: data.lufs_integrated,
    replay_gain_db: data.replay_gain_db,
    mix_in_ms: data.mix_in_ms,
    mix_out_ms: data.mix_out_ms,
    provenance: 'measured',
  }).catch(() => {});

  if (data.peaks instanceof Uint8Array && data.peaks.byteLength > 0 && data.peaks.byteLength <= 131072) {
    const deckA = engine.getDeckState('A');
    const deckB = engine.getDeckState('B');
    const durSec = (deckA.track?.id === trackId ? deckA.durationSec : deckB.track?.id === trackId ? deckB.durationSec : 0) || 1;
    const numBins = Math.floor(data.peaks.byteLength / 4);
    const binsPerSec = Math.max(1, numBins / durSec);

    apiPut(`api/dj/peaks/${trackId}`, {
      peaks_b64: uint8ToBase64(data.peaks),
      sample_rate: 44100,
      bins_per_sec: binsPerSec,
      duration_ms: Math.round(durSec * 1000),
    }).catch(() => {});
  }
}

const engine = new AudioEngine({
  apiBase: apiBase(),
  onAnalysisComplete: (data) => {
    persistWorkerAnalysis(data);
  },
  onStateChange: (deckId, engState) => {
    actions.updateDeck(deckId, {
      playing: engState.playing,
      durationSec: engState.durationSec,
      bpm: engState.bpm,
      effectiveBpm: engState.effectiveBpm,
      keyCamelot: engState.keyCamelot,
      keyLock: engState.keyLock,
      quantize: engState.quantize,
      slip: engState.slipActive,
      hotCues: engState.cues,
      loopActive: engState.loop.active,
      loopBeats: engState.loop.beats,
      replayGainDb: engState.replayGainDb,
    });
    const st = store.getState();
    const anyPlaying = Boolean(st.decks.A.playing || st.decks.B.playing);
    wakeLock?.syncPlaying(anyPlaying);
    mediaSession?.update();
  },
  onRelayError: (err) => {
    actions.pushToast(`Live relay interrupted: ${err?.message || 'stream error'}`, 'alert');
  },
  onCueChange: (_deckId, track, cues, deckState) => {
    saveTrackCues(ctx, track, cues, deckState);
  },
});
const beatbox = new BeatboxEngine(engine);

async function loadDeck(deckId, track) {
  const key = deckId === 'B' ? 'B' : 'A';
  focusedDeck = key;
  if (!track) return false;

  const existing = store.getState().decks[key];
  if (existing?.deckLock && (existing.playing || existing.track)) {
    actions.pushToast(`Deck ${key} is locked. Unlock before loading.`, 'alert');
    return false;
  }

  const reason = String(track.playable_reason || 'native').toLowerCase();
  if (reason === 'drm_m4p' || reason === 'unsupported' || reason === 'unmatched') {
    actions.updateDeck(key, {
      track,
      trackId: track.id ?? null,
      title: track.title || 'Blocked Track',
      artist: track.artist || '',
      playableReason: reason,
      error: reason,
      loading: false,
    });
    actions.pushToast(
      reason === 'unmatched'
        ? 'Track could not be matched to a playable source.'
        : 'Track cannot be decoded locally due to format or DRM.',
      'alert',
    );
    return false;
  }

  const source = track.source || (track.file ? 'local_file' : 'library');
  const isTranscode = reason === 'transcode';

  actions.updateDeck(key, {
    track,
    trackId: track.id,
    source,
    title: track.title || 'Loading...',
    artist: track.artist || '',
    album: track.album || '',
    durationSec: Number(track.duration_sec ?? (track.duration_ms ? track.duration_ms / 1000 : 0)),
    bpm: track.bpm ?? 120,
    keyCamelot: track.key_camelot || '',
    playableReason: reason,
    loading: true,
    error: null,
  });

  let enriched = { ...track, source };
  if (typeof enriched.stream_url === 'string' && enriched.stream_url.startsWith('./')) {
    enriched.stream_url = resolveApiUrl(enriched.stream_url.slice(2));
  }
  if (isLibrarySource(source) && track.id != null) {
    source = 'library';
    enriched.catalog_source = track.catalog_source || track.source || 'local';
    enriched.source = 'library';
    const cached = actions.getCachedAnalysis(track.id);
    if (cached) {
      enriched = { ...enriched, ...cached };
    } else {
      const [aRes, pRes] = await Promise.allSettled([
        apiGet(`api/dj/analysis/${track.id}`),
        apiGet(`api/dj/peaks/${track.id}`),
      ]);
      if (aRes.status === 'fulfilled' && aRes.value?.track_id) {
        enriched = { ...enriched, ...aRes.value };
      }
      if (pRes.status === 'fulfilled' && pRes.value?.peaks_b64) {
        try {
          const bin = atob(pRes.value.peaks_b64);
          const arr = new Uint8Array(bin.length);
          for (let i = 0; i < bin.length; i += 1) arr[i] = bin.charCodeAt(i);
          enriched.peaks = arr;
        } catch {
          // ignore
        }
      }
    }
    enriched.url = `${apiBase()}api/audio/${encodeURIComponent(track.id)}${isTranscode ? '?transcode=1' : ''}`;
  }

  try {
    await engine.loadTrack(key, enriched);
    if (store.getState().auth.authenticated) {
      const savedCue = getSavedTrackCues(ctx, enriched);
      if (savedCue && Array.isArray(savedCue.hot_cues) && savedCue.hot_cues.length > 0) {
        const arr = new Array(8).fill(null);
        for (const hc of savedCue.hot_cues) {
          if (hc && Number.isInteger(hc.index) && hc.index >= 0 && hc.index < 8) {
            arr[hc.index] = hc.pos_sec;
          }
        }
        engine.replaceCues(key, arr);
      }
    }
    actions.updateDeck(key, {
      track: enriched,
      loading: false,
      error: null,
    });
    actions.announce(`Loaded ${enriched.title || 'track'} onto Deck ${key}`);
    return true;
  } catch (err) {
    actions.updateDeck(key, {
      loading: false,
      error: err.message || 'Load failed',
    });
    actions.pushToast(`Failed to load Deck ${key}: ${err.message}`, 'alert');
    return false;
  }
}

async function loadDemoTrackToDeck(deckId) {
  const demos = store.getState().demoTracks;
  if (!demos.length) return false;
  const pick = deckId === 'B' ? (demos[1] || demos[0]) : demos[0];
  return loadDeck(deckId, pick);
}

async function loadDemoMix() {
  const demos = store.getState().demoTracks;
  if (!demos.length) return;
  await Promise.all([
    loadDeck('A', demos[0]),
    loadDeck('B', demos[1] || demos[0]),
  ]);
  actions.pushToast('Demo Mix loaded on Deck A & Deck B. Hit Play and mix!', 'live');
}

async function applyIngestedLocalRecords(records, label) {
  if (!records || !records.length) return [];
  const merged = mergeLocalFiles(store.getState().localFiles, records);
  actions.setLocalFiles(merged);
  actions.pushToast(`Added ${records.length} ${label} (processed locally in browser, zero upload)`, 'live');

  const decks = store.getState().decks;
  let loadedAny = false;
  if (!decks.A.track && records[0]) {
    await loadDeck('A', records[0]);
    loadedAny = true;
    if (!decks.B.track && records[1]) {
      await loadDeck('B', records[1]);
    }
  } else if (!decks.B.track && records[0]) {
    await loadDeck('B', records[0]);
    loadedAny = true;
  }

  if (!loadedAny) {
    openCrate('', 'local_file');
  }
  return records;
}

async function openLocalFolderPicker() {
  try {
    const picked = await pickLocalFolder();
    if (picked === null) {
      return openLocalFilePicker(true);
    }
    const saved = await getSavedLocalFolder();
    if (saved) actions.setSavedLocalFolder({ name: saved.name, savedAt: saved.savedAt });
    const records = Array.isArray(picked) ? picked : picked.records || [];
    if (!records.length) {
      actions.pushToast('No supported audio files found in selected folder', 'info');
      return [];
    }
    return applyIngestedLocalRecords(records, `track(s) from ${picked.folderName || 'folder'}`);
  } catch (err) {
    if (err?.name !== 'AbortError') {
      actions.pushToast(`Folder picker note: ${err.message}`, 'info');
    }
    return [];
  }
}

async function reconnectSavedFolder() {
  try {
    const res = await reconnectSavedLocalFolder();
    if (!res) {
      actions.setSavedLocalFolder(null);
      return openLocalFolderPicker();
    }
    if (!res.records.length) {
      actions.pushToast(`No supported audio files found in ${res.folderName}`, 'info');
      return [];
    }
    return applyIngestedLocalRecords(res.records, `track(s) reconnected from ${res.folderName}`);
  } catch (err) {
    actions.pushToast(`Folder reconnect note: ${err.message}`, 'info');
    return [];
  }
}

async function clearLocalLibrary() {
  clearAllObjectUrls();
  actions.setLocalFiles([]);
  await forgetSavedLocalFolder();
  actions.setSavedLocalFolder(null);
  actions.pushToast('Cleared browser-local tracks and saved folder handle', 'info');
}

function openLocalFilePicker(directoryMode = false) {
  return new Promise((resolve) => {
    const input = document.getElementById('local-file-input');
    if (!input) {
      resolve([]);
      return;
    }
    input.toggleAttribute('webkitdirectory', Boolean(directoryMode));
    input.value = '';
    const onChange = async () => {
      input.removeEventListener('change', onChange);
      const records = await ingestLocalFiles(input.files);
      if (records.length) {
        await applyIngestedLocalRecords(records, 'local audio file(s)');
      }
      resolve(records);
    };
    input.addEventListener('change', onChange);
    input.click();
  });
}

function mergeLocalFiles(existing, incoming) {
  const map = new Map();
  for (const item of existing) map.set(item.id, item);
  for (const item of incoming) map.set(item.id, item);
  return Array.from(map.values());
}

function renderToasts() {
  const region = document.getElementById('toast-region');
  if (!region) return;
  const toasts = store.getState().toasts || [];
  clear(region);
  for (const t of toasts) {
    const cls = t.kind === 'live' ? 'toast-item toast-live' : t.kind === 'alert' ? 'toast-item toast-alert' : 'toast-item';
    region.appendChild(
      h('div', { class: cls }, [
        h('span', null, t.message),
        h(
          'button',
          {
            type: 'button',
            class: 'btn btn-ghost btn-sm',
            'aria-label': 'Dismiss notification',
            onClick: () => actions.dismissToast(t.id),
          },
          icon('close', 14),
        ),
      ]),
    );
  }
}

function syncThemeSwitcher() {
  const theme = store.getState().theme || 'glass';
  for (const btn of document.querySelectorAll('button[data-theme-pick]')) {
    const active = btn.dataset.themePick === theme;
    btn.classList.toggle('active', active);
    btn.setAttribute('aria-pressed', active ? 'true' : 'false');
  }
  const triggerIcon = document.getElementById('theme-toggle-icon');
  if (triggerIcon) {
    const iconName = theme === 'oled' ? 'moon' : theme === 'daylight' ? 'sun' : 'layers';
    triggerIcon.setAttribute('data-icon', iconName);
    clear(triggerIcon);
    triggerIcon.appendChild(icon(iconName, 16));
  }
}

async function panicMuteAll() {
  const btn = document.getElementById('btn-panic-mute');
  if (btn) btn.setAttribute('aria-pressed', 'true');
  engine.panicMute();
  actions.setMasterVolume(0);
  actions.pushToast('Panic mute: all decks paused and outputs stopped', 'alert');
  actions.announce('Panic mute activated');

  try {
    const res = await apiPost('api/outputs/stop', { panic: true });
    if (res && typeof res === 'object') {
      actions.setOutputs(res);
    }
  } catch {
    // ignore if offline
  } finally {
    setTimeout(() => {
      if (btn) btn.setAttribute('aria-pressed', 'false');
    }, 1500);
  }
}

function startSseSubscription() {
  if (sseCleanup) sseCleanup();
  sseCleanup = subscribeEvents(({ type, data }) => {
    if (!data || typeof data !== 'object') return;
    if (type === 'outputs') {
      actions.setOutputs(data);
      engine.setMonitorMuted(Boolean(data.monitor_muted));
      updateOutputsInPlace();
    } else if (type === 'status') {
      actions.setStatus(data);
    } else if (type === 'ip_drift') {
      actions.setOutputs({ ipDriftWarning: data.message || 'Output IP drift detected' });
      actions.pushToast(data.message || 'Output IP drift detected', 'alert');
      updateOutputsInPlace();
    }
  });
}

async function attachMidi() {
  if (!store.getState().capabilities.midiSupported) return;
  midiController = await initMidi(engine, {
    onCrossfader: (v) => {
      engine.setCrossfader(v);
      actions.setCrossfader(v);
    },
    onMasterGain: (v) => {
      engine.setMasterGain(v);
      actions.setMasterVolume(v);
    },
    onLearnComplete: (action, sig) => {
      store.setState({ midiLearnTarget: null });
      actions.pushToast(`Mapped MIDI ${sig} to ${action}`, 'live');
      schedulePreferenceSync(ctx);
    },
    onDeviceChange: (inputs) => {
      store.setState({
        midiConnected: inputs.length > 0,
        midiName: inputs[0]?.name || '',
      });
    },
  });
  if (midiController?.connected) {
    store.setState({
      midiConnected: true,
      midiName: midiController.inputs[0]?.name || 'Controller',
    });
  }
}

function wireDragAndDrop() {
  const overlay = document.getElementById('drop-overlay');
  let dragDepth = 0;

  window.addEventListener('dragenter', (ev) => {
    if (!ev.dataTransfer?.types?.includes('Files')) return;
    dragDepth += 1;
    if (overlay) overlay.hidden = false;
  });

  window.addEventListener('dragover', (ev) => {
    if (ev.dataTransfer?.types?.includes('Files')) {
      ev.preventDefault();
    }
  });

  window.addEventListener('dragleave', () => {
    dragDepth = Math.max(0, dragDepth - 1);
    if (dragDepth === 0 && overlay) overlay.hidden = true;
  });

  window.addEventListener('drop', async (ev) => {
    dragDepth = 0;
    if (overlay) overlay.hidden = true;
    if (!ev.dataTransfer?.files?.length) return;
    ev.preventDefault();
    const records = await ingestLocalFiles(ev.dataTransfer.files);
    if (!records.length) {
      actions.pushToast('No supported audio files found in drop', 'alert');
      return;
    }
    const merged = mergeLocalFiles(store.getState().localFiles, records);
    actions.setLocalFiles(merged);
    actions.pushToast(`Loaded ${records.length} dropped file(s)`, 'live');
    const decks = store.getState().decks;
    if (!decks.A.track) {
      await loadDeck('A', records[0]);
      if (records[1] && !decks.B.track) await loadDeck('B', records[1]);
    } else if (!decks.B.track) {
      await loadDeck('B', records[0]);
    }
  });
}

function wireGlobalShortcuts() {
  document.addEventListener('keydown', (ev) => {
    if ((ev.metaKey || ev.ctrlKey) && ev.key.toLowerCase() === 'k') {
      ev.preventDefault();
      openCrate();
      return;
    }

    const popover = document.getElementById('output-popover');
    const themePopover = document.getElementById('theme-popover');
    const profilePopover = document.getElementById('profile-popover');
    const dialog = document.getElementById('crate-dialog');
    const guideDialog = document.getElementById('guide-dialog');
    const privacyDialog = document.getElementById('privacy-dialog');

    if (ev.key === 'Escape') {
      if (popover && popover.matches(':popover-open')) popover.hidePopover();
      if (themePopover && themePopover.matches(':popover-open')) themePopover.hidePopover();
      if (profilePopover && profilePopover.matches(':popover-open')) profilePopover.hidePopover();
      if (dialog && dialog.open) dialog.close();
      if (guideDialog && guideDialog.open) guideDialog.close();
      if (privacyDialog && privacyDialog.open) privacyDialog.close();
      stopQuickTour();
      return;
    }

    if (dialog?.open || guideDialog?.open || privacyDialog?.open) return;

    const tag = ev.target instanceof Element ? ev.target.tagName : '';
    if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT') return;

    if (ev.code === 'Space') {
      ev.preventDefault();
      engine.togglePlay(focusedDeck);
    } else if (ev.key === '[' || ev.key === ']') {
      const q = store.getState().crate.queue || [];
      if (!q.length) return;
      ev.preventDefault();
      queueCursor = ev.key === ']'
        ? (queueCursor + 1) % q.length
        : (queueCursor - 1 + q.length) % q.length;
      loadDeck(focusedDeck, q[queueCursor]);
    }
  });
}

function handleOAuthReturnQuery() {
  if (typeof window === 'undefined' || !window.location?.search) return;
  const params = new URLSearchParams(window.location.search);
  const oauthState = params.get('oauth');
  const oauthError = params.get('oauth_error');
  if (!oauthState && !oauthError) return;

  if (oauthState === 'connected') {
    actions.pushToast('Signed in with Google. Your DJ profile and crates sync automatically.', 'live');
  } else if (oauthError) {
    actions.pushToast(`Google sign-in note: ${oauthError}`, 'alert');
  }
  params.delete('oauth');
  params.delete('oauth_error');
  const qs = params.toString();
  const nextUrl = `${window.location.pathname}${qs ? `?${qs}` : ''}${window.location.hash || ''}`;
  window.history.replaceState({}, '', nextUrl);
}

async function bootstrapData() {
  actions.setDemoTracks(getDemoCatalog());
  handleOAuthReturnQuery();

  const [capRes, statRes, outRes, savedFolder] = await Promise.allSettled([
    apiGet('api/capabilities'),
    apiGet('api/status'),
    apiGet('api/outputs'),
    getSavedLocalFolder(),
    refreshAuthState(actions),
  ]);

  if (capRes.status === 'fulfilled' && capRes.value) {
    const c = capRes.value;
    if (c.profile_backend) {
      actions.setProfile(store.getState().profile, c.profile_backend);
    }
    if (c.sources) {
      actions.setSourceCaps(c.sources);
    }
    actions.setCapabilities({
      localLibrary: Boolean(c.local_library ?? c.media?.local),
      gcsLibrary: Boolean(c.gcs_library ?? c.media?.gcs),
      sftpLibrary: Boolean(c.sftp_library ?? c.media?.sftp),
      transcodeAvailable: Boolean(c.transcode_available ?? c.media?.transcode),
      sonosAvailable: Boolean(c.outputs?.sonos_available),
      castAvailable: Boolean(c.outputs?.cast_available),
      relayAvailable: Boolean(c.outputs?.relay_available),
      streamReady: Boolean(c.outputs?.stream_ready ?? c.audio_plane?.stream_base_configured),
      allowLanPlayback: Boolean(c.allow_lan_playback ?? c.security?.allow_lan_playback),
    });
    if (c.mode !== 'cloud' && c.sources?.subsonic_enabled !== false) {
      apiGet('api/sources/media-server')
        .then((msRes) => {
          if (msRes?.subsonic) actions.setMediaServer(msRes.subsonic);
        })
        .catch(() => {});
    }
  }
  if (statRes.status === 'fulfilled' && statRes.value) {
    actions.setStatus(statRes.value);
  }
  if (outRes.status === 'fulfilled' && outRes.value) {
    actions.setOutputs(outRes.value);
    engine.setMonitorMuted(Boolean(outRes.value.monitor_muted));
  }
  if (savedFolder.status === 'fulfilled' && savedFolder.value) {
    actions.setSavedLocalFolder({ name: savedFolder.value.name, savedAt: savedFolder.value.savedAt });
  }
  if (engine.supportsSinkId()) {
    await refreshBrowserAudioDevices(false);
  }

  if (store.getState().auth.authenticated) {
    await hydrateAuthenticatedProfile(ctx);
  }

  renderAuthBadge(document.getElementById('auth-slot'), ctx);
  updateOutputsInPlace();
}

export const ctx = {
  store,
  actions,
  engine,
  beatbox,
  loadDeck,
  loadDemoTrackToDeck,
  loadDemoMix,
  openLocalFolderPicker,
  openLocalFilePicker,
  reconnectSavedFolder,
  clearLocalLibrary,
  enqueueTrack: (track) => actions.enqueueTrack(track),
  openCrate,
  getMidiMappings: () => (midiController?.getLearnedMap ? midiController.getLearnedMap() : {}),
  setMidiMappings: (map) => {
    if (midiController?.setLearnedMap) {
      midiController.setLearnedMap(map);
    }
  },
  toggleMidiLearn: () => {
    if (!midiController) return;
    const cur = store.getState().midiLearnTarget;
    if (cur) {
      midiController.cancelLearn();
      store.setState({ midiLearnTarget: null });
    } else {
      midiController.startLearn('crossfader');
      store.setState({ midiLearnTarget: 'crossfader' });
      actions.pushToast('MIDI Learn active: move a physical slider for Crossfader', 'info');
    }
  },
  toast: (msg, kind = 'info') => actions.pushToast(msg, kind),
  announce: (msg) => actions.announce(msg),
};

function registerServiceWorker() {
  if (typeof navigator !== 'undefined' && 'serviceWorker' in navigator) {
    navigator.serviceWorker.register('./sw.js').catch(() => {});
  }
}

function init() {
  hydrateStaticIcons();
  actions.setDemoTracks(getDemoCatalog());

  const consolePanel = document.getElementById('panel-console');
  const outputPopover = document.getElementById('output-popover');
  const profilePopover = document.getElementById('profile-popover');
  const crateDialog = document.getElementById('crate-dialog');
  const guideDialog = document.getElementById('guide-dialog');
  const tourCard = document.getElementById('tour-card');

  if (consolePanel) initDjConsole(consolePanel, ctx);
  if (outputPopover) initOutputPopover(outputPopover, ctx);
  if (profilePopover) initProfilePopover(profilePopover, ctx);
  if (crateDialog) initCrateDialog(crateDialog, ctx);
  if (guideDialog) initQuickTour(guideDialog, tourCard, ctx);

  wakeLock = createWakeLockManager();
  mediaSession = initMediaSession(engine, store);

  document.getElementById('btn-panic-mute')?.addEventListener('click', panicMuteAll);
  document.getElementById('btn-open-crate')?.addEventListener('click', () => openCrate());
  document.getElementById('btn-open-guide')?.addEventListener('click', () => openGuideDialog());
  document.getElementById('btn-output-router')?.addEventListener('click', () => {
    setTimeout(() => refreshOutputs(), 0);
  });

  const modeTabButtons = Array.from(document.querySelectorAll('button[data-mode-pick]'));
  const syncHeaderModeTabs = () => {
    const st = store.getState();
    const isSmall = typeof window !== 'undefined' && window.innerWidth < 1024;
    const eff = isSmall && st.density === 'pro' ? 'party' : st.density;
    for (const btn of modeTabButtons) {
      const act = btn.dataset.modePick === eff;
      btn.classList.toggle('active', act);
      btn.setAttribute('aria-selected', act ? 'true' : 'false');
      btn.tabIndex = act ? 0 : -1;
    }
  };
  const modeTabList = document.querySelector('.header-mode-switch[role="tablist"]');
  modeTabList?.addEventListener('keydown', (ev) => {
    const visibleTabs = modeTabButtons.filter((b) => b.offsetParent !== null);
    if (!visibleTabs.length) return;
    const idx = visibleTabs.indexOf(document.activeElement);
    if (idx < 0) return;
    let nextIdx = -1;
    if (ev.key === 'ArrowRight') nextIdx = (idx + 1) % visibleTabs.length;
    else if (ev.key === 'ArrowLeft') nextIdx = (idx - 1 + visibleTabs.length) % visibleTabs.length;
    else if (ev.key === 'Home') nextIdx = 0;
    else if (ev.key === 'End') nextIdx = visibleTabs.length - 1;
    if (nextIdx >= 0) {
      ev.preventDefault();
      const target = visibleTabs[nextIdx];
      if (target.dataset.modePick) actions.setDensity(target.dataset.modePick);
      target.focus();
    }
  });
  for (const btn of modeTabButtons) {
    btn.addEventListener('click', () => {
      const pick = btn.dataset.modePick;
      if (pick) actions.setDensity(pick);
    });
  }
  syncHeaderModeTabs();
  window.addEventListener('resize', syncHeaderModeTabs);

  for (const btn of document.querySelectorAll('button[data-theme-pick]')) {
    btn.addEventListener('click', () => {
      actions.setTheme(btn.dataset.themePick);
      const themePop = document.getElementById('theme-popover');
      if (themePop?.matches?.(':popover-open')) {
        themePop.hidePopover?.();
      }
    });
  }
  syncThemeSwitcher();

  const privacyDialog = document.getElementById('privacy-dialog');
  const openPrivacyModal = () => {
    if (outputPopover?.matches?.(':popover-open')) outputPopover.hidePopover?.();
    if (privacyDialog && !privacyDialog.open) {
      privacyDialog.showModal?.();
    }
  };
  document.getElementById('privacy-open-btn')?.addEventListener('click', openPrivacyModal);
  privacyDialog?.addEventListener('click', (ev) => {
    if (ev.target === privacyDialog) {
      privacyDialog.close?.();
    }
  });
  document.getElementById('privacy-cookies-btn')?.addEventListener('click', () => {
    if (privacyDialog?.open) privacyDialog.close?.();
    if (window.__ndAnalyticsActive) {
      document.querySelector('footer.app-footer [data-nd-consent]')?.click();
    } else {
      actions.pushToast('Analytics disabled on local or self-hosted origins (zero telemetry sent).', 'info');
    }
  });
  document.addEventListener('click', (ev) => {
    const target = ev.target instanceof Element ? ev.target : null;
    if (!target) return;
    if (target.closest('[data-open-privacy]')) {
      openPrivacyModal();
      return;
    }
    const consentBtn = target.closest('[data-nd-consent]');
    if (consentBtn) {
      if (outputPopover?.matches?.(':popover-open')) outputPopover.hidePopover?.();
      if (!window.__ndAnalyticsActive) {
        actions.pushToast('Analytics disabled on local or self-hosted origins (zero telemetry sent).', 'info');
      }
    }
  });

  wireDragAndDrop();
  wireGlobalShortcuts();

  store.subscribe(() => {
    renderToasts();
    syncThemeSwitcher();
    syncHeaderModeTabs();
    renderAuthBadge(document.getElementById('auth-slot'), ctx);
    renderProfilePopover();
    updateOutputsInPlace();
    schedulePreferenceSync(ctx);
  });

  startSseSubscription();
  attachMidi();
  bootstrapData();
  registerServiceWorker();

  window.addEventListener('pagehide', () => {
    engine.suspend();
    wakeLock?.syncPlaying(false);
    if (sseCleanup) {
      sseCleanup();
      sseCleanup = null;
    }
    if (midiController) {
      midiController.disconnect();
      midiController = null;
    }
  });

  window.addEventListener('pageshow', (ev) => {
    if (ev.persisted) {
      startSseSubscription();
      attachMidi();
      refreshOutputs();
      onConsoleActivate();
    }
  });
}

if (document.readyState === 'loading') {
  document.addEventListener('DOMContentLoaded', init, { once: true });
} else {
  init();
}
