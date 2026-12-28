const VALID_THEMES = new Set(['glass', 'oled', 'daylight']);
const VALID_DENSITIES = new Set(['party', 'pro', 'beatbox']);
const VALID_ROUTING_MODES = new Set(['auto', 'direct', 'live_relay']);
const LIBRARY_SOURCES = new Set(['library', 'local', 'sftp', 'gcs']);

export function isLibrarySource(src) {
  return LIBRARY_SOURCES.has(String(src || '').toLowerCase());
}

function readInitialDensity() {
  if (typeof window !== 'undefined' && window.innerWidth < 1024) {
    return 'party';
  }
  return 'pro';
}

function readInitialTheme() {
  if (typeof document !== 'undefined') {
    const attr = document.documentElement.getAttribute('data-theme');
    if (attr && VALID_THEMES.has(attr)) {
      return attr;
    }
  }
  return 'glass';
}

function createDeckState(id) {
  return {
    id,
    track: null,
    trackId: null,
    source: 'none', // 'demo' | 'local_file' | 'library' | 'none'
    title: 'No track loaded',
    artist: 'Load Demo Mix, Local Folder, or Crate',
    album: '',
    durationSec: 0,
    positionSec: 0,
    playing: false,
    cueSec: 0,
    bpm: 120,
    effectiveBpm: 120,
    tempoPct: 0,
    keyCamelot: '',
    keyLock: false,
    quantize: true,
    slip: false,
    sync: false,
    deckLock: false,
    loopActive: false,
    loopBeats: 4,
    loopRollActive: false,
    beatJumpBeats: 4,
    replayGainDb: 0,
    lufsIntegrated: -14,
    gain: 1,
    eqHigh: 1,
    eqMid: 1,
    eqLow: 1,
    filter: 0,
    stems: {
      vocals: 1,
      drums: 1,
      bass: 1,
      harmonics: 1,
    },
    hotCues: Array(8).fill(null),
    playableReason: 'native',
    loading: false,
    error: null,
  };
}

let toastSeq = 0;

let state = {
  theme: readInitialTheme(),
  density: readInitialDensity(),
  waveZoomSec: 8,
  autoGainEnabled: true,
  autoCueEnabled: true,
  autoSyncEnabled: true,
  autoFadeActive: null,
  autoGainTargetLufs: -14,
  auth: {
    mode: 'none',
    configured: false,
    oauthConfigured: false,
    iapConfigured: false,
    authenticated: false,
    allowPublicDemo: false,
    allowLanPlayback: false,
    lanPlayback: false,
    network: 'unknown',
    isAdmin: false,
    user: null,
  },
  profile: null,
  profileBackend: 'sqlite',
  profileSyncing: false,
  cloudCrates: [],
  cloudCues: {},
  routingMode: 'auto',
  capabilities: {
    localLibrary: false,
    gcsLibrary: false,
    sftpLibrary: false,
    transcodeAvailable: false,
    sonosAvailable: false,
    castAvailable: false,
    relayAvailable: false,
    streamReady: false,
    allowLanPlayback: false,
    sinkIdSupported: typeof AudioContext !== 'undefined' && typeof AudioContext.prototype?.setSinkId === 'function',
    midiSupported: typeof navigator !== 'undefined' && typeof navigator.requestMIDIAccess === 'function',
    workletSupported: typeof window !== 'undefined' && typeof window.AudioWorkletNode === 'function',
  },
  status: {},
  audioSinkId: '',
  audioOutputDevices: [],
  savedLocalFolder: null,
  monitorOverride: false,
  outputs: {
    active_family: 'browser',
    active_target_id: null,
    active_mode: 'direct',
    monitor_muted: false,
    sonos_rooms: [],
    cast_devices: [],
    warnings: [],
    ipDriftWarning: null,
  },
  decks: {
    A: createDeckState('A'),
    B: createDeckState('B'),
  },
  crossfader: 0.5,
  crossfaderMode: 'smooth',
  masterVolume: 0.85,
  limiterReductionDb: 0,
  analysisCache: new Map(),
  demoTracks: [],
  localFiles: [],
  libraryTracks: [],
  crates: [],
  sourceCaps: {
    audius_enabled: true,
    spotify_match_enabled: true,
    subsonic_enabled: true,
    subsonic_connected: false,
    lan_discovery_enabled: false,
  },
  mediaServer: {
    connected: false,
    url: '',
    host: '',
    username: '',
    type: '',
  },
  discoveredServers: [],
  crate: {
    open: false,
    targetDeck: null,
    query: '',
    source: 'stream',
    harmonicOnly: false,
    items: [],
    queue: [],
  },
  midiConnected: false,
  midiName: '',
  midiLearnTarget: null,
  toasts: [],
  announcement: '',
};

const listeners = new Set();

function emit() {
  for (const fn of listeners) {
    fn(state);
  }
}

export const store = {
  getState() {
    return state;
  },

  setState(patch) {
    state = { ...state, ...patch };
    emit();
  },

  subscribe(listener) {
    listeners.add(listener);
    return () => listeners.delete(listener);
  },
};

export const actions = {
  setTheme(theme) {
    const next = VALID_THEMES.has(theme) ? theme : 'glass';
    if (typeof document !== 'undefined') {
      document.documentElement.setAttribute('data-theme', next);
      const meta = document.querySelector('meta[name="color-scheme"]');
      if (meta) {
        meta.setAttribute('content', next === 'daylight' ? 'light' : 'dark');
      }
      try {
        window.localStorage.setItem('djayjay_theme', next);
      } catch {
        // ignore
      }
      window.dispatchEvent(new CustomEvent('themechange', { detail: { theme: next } }));
    }
    store.setState({ theme: next });
    const labels = {
      glass: 'Atmospheric Glass',
      oled: 'Midnight OLED',
      daylight: 'Daylight Studio',
    };
    actions.announce(`Theme switched to ${labels[next] || next}`);
  },

  setDensity(density) {
    const mapped = density === 'automix' ? 'party' : density;
    if (!VALID_DENSITIES.has(mapped) || state.density === mapped) {
      return;
    }
    store.setState({ density: mapped });
    actions.announce(`Console mode set to ${mapped}`);
  },

  setAutoGainEnabled(enabled) {
    store.setState({ autoGainEnabled: Boolean(enabled) });
  },

  setAutoCueEnabled(enabled) {
    store.setState({ autoCueEnabled: Boolean(enabled) });
  },

  setAutoSyncEnabled(enabled) {
    store.setState({ autoSyncEnabled: Boolean(enabled) });
  },

  setAutoFadeActive(targetDeck) {
    store.setState({ autoFadeActive: targetDeck === 'A' || targetDeck === 'B' ? targetDeck : null });
  },

  setSourceCaps(caps) {
    store.setState({ sourceCaps: { ...state.sourceCaps, ...(caps || {}) } });
  },

  setMediaServer(info) {
    store.setState({ mediaServer: { ...state.mediaServer, ...(info || {}) } });
  },

  setDiscoveredServers(servers) {
    store.setState({ discoveredServers: Array.isArray(servers) ? servers : [] });
  },

  setWaveZoomSec(sec) {
    const next = sec === 4 || sec === 8 || sec === 16 ? sec : 8;
    store.setState({ waveZoomSec: next });
  },

  setAutoGainTargetLufs(target) {
    const next = target === -9 ? -9 : -14;
    store.setState({ autoGainTargetLufs: next });
  },

  setAuth(authPatch) {
    store.setState({
      auth: { ...state.auth, ...(authPatch || {}) },
    });
  },

  setRoutingMode(mode) {
    const next = VALID_ROUTING_MODES.has(mode) ? mode : 'auto';
    if (state.routingMode !== next) {
      store.setState({ routingMode: next });
    }
  },

  setProfile(profile, backend = state.profileBackend) {
    store.setState({
      profile: profile || null,
      profileBackend: backend || state.profileBackend || 'sqlite',
    });
  },

  setProfileSyncing(syncing) {
    store.setState({ profileSyncing: Boolean(syncing) });
  },

  setCloudCrates(crates) {
    store.setState({ cloudCrates: Array.isArray(crates) ? crates : [] });
  },

  setCloudCues(cuesMap) {
    store.setState({ cloudCues: cuesMap && typeof cuesMap === 'object' ? { ...cuesMap } : {} });
  },

  resetCloudProfileState() {
    store.setState({
      profile: null,
      profileSyncing: false,
      cloudCrates: [],
      cloudCues: {},
    });
  },

  setCapabilities(capabilities) {
    store.setState({
      capabilities: { ...state.capabilities, ...(capabilities || {}) },
    });
  },

  setStatus(status) {
    store.setState({ status: { ...state.status, ...(status || {}) } });
  },

  setOutputs(outputs) {
    store.setState({
      outputs: { ...state.outputs, ...(outputs || {}) },
    });
  },

  setAudioSink(sinkId, devices) {
    const patch = {};
    if (sinkId !== undefined) patch.audioSinkId = String(sinkId || '');
    if (Array.isArray(devices)) patch.audioOutputDevices = devices;
    store.setState(patch);
  },

  setSavedLocalFolder(info) {
    store.setState({ savedLocalFolder: info || null });
  },

  setMonitorOverride(allow) {
    store.setState({ monitorOverride: Boolean(allow) });
  },

  updateDeck(deckId, patch) {
    const key = deckId === 'B' ? 'B' : 'A';
    const prev = state.decks[key];
    const nextStems = patch && patch.stems
      ? { ...prev.stems, ...patch.stems }
      : prev.stems;
    store.setState({
      decks: {
        ...state.decks,
        [key]: {
          ...prev,
          ...(patch || {}),
          stems: nextStems,
        },
      },
    });
  },

  setCrossfader(val) {
    const num = Math.min(1, Math.max(0, Number(val)));
    if (!Number.isFinite(num)) return;
    store.setState({ crossfader: num });
  },

  setCrossfaderMode(mode) {
    store.setState({ crossfaderMode: String(mode || 'smooth') });
  },

  setMasterVolume(val) {
    const num = Math.min(1.5, Math.max(0, Number(val)));
    if (!Number.isFinite(num)) return;
    store.setState({ masterVolume: num });
  },

  setLimiterReductionDb(db) {
    store.setState({ limiterReductionDb: Number(db) || 0 });
  },

  cacheAnalysis(trackId, data) {
    if (trackId == null) return;
    const next = new Map(state.analysisCache);
    next.set(String(trackId), data);
    store.setState({ analysisCache: next });
  },

  getCachedAnalysis(trackId) {
    if (trackId == null) return null;
    return state.analysisCache.get(String(trackId)) || null;
  },

  setDemoTracks(tracks) {
    store.setState({ demoTracks: Array.isArray(tracks) ? tracks : [] });
  },

  setLocalFiles(files) {
    store.setState({ localFiles: Array.isArray(files) ? files : [] });
  },

  setCrates(crates) {
    store.setState({ crates: Array.isArray(crates) ? crates : [] });
  },

  setCrateOpen(open, targetDeck = null) {
    store.setState({
      crate: {
        ...state.crate,
        open: Boolean(open),
        targetDeck: open ? (targetDeck === 'A' || targetDeck === 'B' ? targetDeck : state.crate.targetDeck) : null,
      },
    });
  },

  setCrateQuery(query) {
    store.setState({
      crate: { ...state.crate, query: String(query || '') },
    });
  },

  setCrateFilter(patch) {
    store.setState({
      crate: { ...state.crate, ...(patch || {}) },
    });
  },

  setCrateItems(items) {
    store.setState({
      crate: { ...state.crate, items: Array.isArray(items) ? items : [] },
    });
  },

  enqueueTrack(track) {
    if (!track) return;
    store.setState({
      crate: {
        ...state.crate,
        queue: [...state.crate.queue, track],
      },
    });
  },

  dequeueTrack(index) {
    const nextQueue = state.crate.queue.filter((_, idx) => idx !== index);
    store.setState({
      crate: { ...state.crate, queue: nextQueue },
    });
  },

  clearQueue() {
    store.setState({
      crate: { ...state.crate, queue: [] },
    });
  },

  pushToast(message, kind = 'info', timeoutMs = 4500) {
    const id = ++toastSeq;
    const item = {
      id,
      kind: kind === 'live' || kind === 'alert' ? kind : 'info',
      message: String(message || ''),
      timeoutMs,
    };
    store.setState({ toasts: [...state.toasts, item] });
    if (timeoutMs > 0 && typeof setTimeout === 'function') {
      setTimeout(() => actions.dismissToast(id), timeoutMs);
    }
    return id;
  },

  dismissToast(id) {
    store.setState({
      toasts: state.toasts.filter((t) => t.id !== id),
    });
  },

  announce(message) {
    const msg = String(message || '').trim();
    if (!msg) return;
    store.setState({ announcement: msg });
    if (typeof document !== 'undefined') {
      const region = document.getElementById('live-announcer');
      if (region) {
        region.textContent = '';
        region.textContent = msg;
      }
    }
  },
};
