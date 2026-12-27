import { createDeckDSP } from './dsp-stem-eq.js';
import { Sampler } from './sampler.js';
import { synthesizeDemoTrack } from './demo-synth.js';
import { getOrCreateObjectUrl } from './local-files.js';

const VALID_FUSION_MODES = new Set(['smooth', 'filter', 'echo', 'cut']);
const VALID_DECKS = ['A', 'B'];

function clamp(v, min, max) {
  return Math.min(max, Math.max(min, Number.isFinite(v) ? v : min));
}

function getAssetVersionQuery() {
  if (typeof document !== 'undefined') {
    const meta = document.querySelector('meta[name="asset-v"]');
    const content = meta ? meta.getAttribute('content') : '';
    if (content && content.trim()) {
      return `?v=${encodeURIComponent(content.trim())}`;
    }
  }
  try {
    const search = new URL(import.meta.url).search;
    if (search) return search;
  } catch {
    // ignore in non-URL environments
  }
  return '';
}

function resolveVersionedUrl(relPath) {
  const q = getAssetVersionQuery();
  const base = new URL(relPath, import.meta.url);
  if (q && !base.search) {
    base.search = q;
  }
  return base.href;
}

function appendTranscodeParam(urlStr) {
  if (typeof window !== 'undefined' && window.location) {
    try {
      const baseOrigin = window.location.origin;
      const u = new URL(urlStr, baseOrigin);
      u.searchParams.set('transcode', '1');
      return u.origin === baseOrigin ? `${u.pathname}${u.search}${u.hash}` : u.href;
    } catch {
      // fall through
    }
  }
  return urlStr.includes('?') ? `${urlStr}&transcode=1` : `${urlStr}?transcode=1`;
}

function isLowResourceDevice() {
  if (typeof navigator === 'undefined') return false;
  const mem = typeof navigator.deviceMemory === 'number' ? navigator.deviceMemory : 8;
  const mobileUa = /Mobi|Android|iPhone|iPad|iPod/i.test(navigator.userAgent || '');
  const narrow = typeof window !== 'undefined' && window.innerWidth <= 1024;
  return mem <= 4 || mobileUa || narrow;
}

/**
 * Build a soft-clip safety WaveShaper curve:
 * linear below -1.5 dBFS (~0.841), smooth tanh knee capping at -0.3 dBFS (~0.966).
 */
function buildSoftClipCurve(samples = 4096) {
  const curve = new Float32Array(samples);
  const knee = 0.8414; // 10^(-1.5/20)
  const ceil = 0.9661; // 10^(-0.3/20)
  const head = ceil - knee;
  for (let i = 0; i < samples; i += 1) {
    const x = (i / (samples - 1)) * 2 - 1;
    const ax = Math.abs(x);
    if (ax <= knee) {
      curve[i] = x;
    } else {
      const excess = (ax - knee) / Math.max(1e-6, head);
      curve[i] = Math.sign(x) * (knee + head * Math.tanh(excess));
    }
  }
  return curve;
}

function buildZoomedPeaksFromBuffer(audioBuffer) {
  const sr = audioBuffer.sampleRate;
  const len = audioBuffer.length;
  const durationSec = len / sr;
  const numBins = Math.max(100, Math.ceil(durationSec * 100));
  const out = new Uint8Array(numBins * 4);
  const chCount = audioBuffer.numberOfChannels;
  const ch0 = audioBuffer.getChannelData(0);
  const ch1 = chCount > 1 ? audioBuffer.getChannelData(1) : ch0;

  const aLow = 1 - Math.exp((-2 * Math.PI * 250) / sr);
  const aMid = 1 - Math.exp((-2 * Math.PI * 2500) / sr);
  let lpLow = 0;
  let lpMid = 0;

  const samplesPerBin = sr / 100;
  let binIdx = 0;
  let nextBinEnd = samplesPerBin;
  let bL = 0;
  let bM = 0;
  let bH = 0;
  let bP = 0;

  for (let i = 0; i < len; i += 1) {
    const s = 0.5 * (ch0[i] + ch1[i]);
    const absS = s < 0 ? -s : s;
    lpLow += aLow * (s - lpLow);
    lpMid += aMid * (s - lpMid);

    const low = lpLow < 0 ? -lpLow : lpLow;
    const mid = Math.abs(lpMid - lpLow);
    const high = Math.abs(s - lpMid);

    if (low > bL) bL = low;
    if (mid > bM) bM = mid;
    if (high > bH) bH = high;
    if (absS > bP) bP = absS;

    if (i + 1 >= nextBinEnd && binIdx < numBins) {
      const off = binIdx * 4;
      out[off] = Math.min(255, Math.round(clamp(bL * 1.15, 0, 1) * 255));
      out[off + 1] = Math.min(255, Math.round(clamp(bM * 1.35, 0, 1) * 255));
      out[off + 2] = Math.min(255, Math.round(clamp(bH * 1.7, 0, 1) * 255));
      out[off + 3] = Math.min(255, Math.round(clamp(bP, 0, 1) * 255));
      bL = 0;
      bM = 0;
      bH = 0;
      bP = 0;
      binIdx += 1;
      nextBinEnd = (binIdx + 1) * samplesPerBin;
    }
  }
  return out;
}

function createInitialDeckState(id) {
  return {
    id,
    track: null,
    mode: 'none', // 'buffer' | 'element' | 'none'
    playing: false,
    durationSec: 0,
    audioBuffer: null,
    sourceNode: null,
    audioEl: null,
    mediaElementSource: null,
    transcodeRetried: false,
    fetchController: null,
    loadSeq: 0,

    // Clock-locked playhead state
    startAudioTime: 0,
    startOffsetSec: 0,
    pausedAtSec: 0,
    playbackRate: 1.0,
    pitchBendRatio: 0,

    // Slip Mode ghost playhead timeline
    slipActive: false,
    slipStartAudioTime: 0,
    slipOffsetSec: 0,
    quantize: true,
    keyLock: false,
    beatJumpBeats: 4,

    // Musicality metadata
    bpm: 120.0,
    beatOffsetMs: 0,
    keyCamelot: '8A',
    lufsIntegrated: -14,
    replayGainDb: 0,
    effectiveTrimDb: 0,
    mixInMs: 0,
    mixOutMs: 0,
    userTrim: 1.0,
    volume: 1.0,
    filterPos: 0,
    fxX: 0.35,
    fxY: 0.5,
    fxWet: 0,
    pfl: false,

    cues: new Array(8).fill(null),

    loop: {
      active: false,
      beats: 4,
      startSec: 0,
      endSec: 0,
      isRoll: false,
      savedSlip: false,
    },

    zoomedPeaks: null,
    persistedPeaks: null,

    tapTimes: [],
    loopWatchTimer: null,
    recoveryTimer: null,

    dsp: null,
    crossfadeGain: null,
  };
}

export class AudioEngine {
  constructor(options = {}) {
    const rawBase = options.apiBase ?? './';
    this.apiBase = rawBase.endsWith('/') ? rawBase : `${rawBase}/`;
    this.onAnalysisComplete = options.onAnalysisComplete || null;
    this.onStateChange = options.onStateChange || null;
    this.onTrackEnded = options.onTrackEnded || null;
    this.onRelayError = options.onRelayError || null;
    this.onCueChange = options.onCueChange || null;

    this.ctx = null;
    this.masterSum = null;
    this.dcBlocker = null;
    this.masterGainNode = null;
    this.limiter = null;
    this.softClipper = null;
    this.masterAnalyser = null;
    this.monitorGain = null;
    this.pflCueBus = null;
    this.silentSink = null;
    this.masterMeterBuf = null;
    this.sampler = null;

    this.crossfader = 0.5;
    this.crossfaderMode = 'smooth';
    this.prevCrossfaderMode = 'smooth';
    this.masterGainValue = 0.85;
    this.monitorMuted = false;
    this.monitorOverride = false;
    this.autoGainEnabled = true;
    this.autoGainTargetLufs = -14;
    this.autoCueEnabled = true;
    this.autoSyncEnabled = true;
    this.autoFadeRaf = 0;
    this.autoFadeCancel = null;
    this.sinkId = this.#readSavedSinkId();

    this.decks = {
      A: createInitialDeckState('A'),
      B: createInitialDeckState('B'),
    };

    this.workletNode = null;
    this.workletLoaded = false;
    this.relayActive = false;
    this.relaySid = null;
    this.relaySeq = 0;
    this.relayInFlight = false;
    this.relaySampleRate = 48000;
    this.relayConsecutiveErrors = 0;
    this.lastRelayErrToastAt = 0;

    this.analyzerWorker = null;
    this.destroyed = false;
  }

  #readSavedSinkId() {
    try {
      return (typeof window !== 'undefined' && window.localStorage?.getItem('djayjay_audio_sink')) || '';
    } catch {
      return '';
    }
  }

  #saveSinkId(sinkId) {
    try {
      if (typeof window === 'undefined' || !window.localStorage) return;
      if (!sinkId) window.localStorage.removeItem('djayjay_audio_sink');
      else window.localStorage.setItem('djayjay_audio_sink', String(sinkId));
    } catch {
      // ignore storage quota/privacy restrictions
    }
  }

  supportsSinkId() {
    const AudioCtx = typeof window !== 'undefined' ? (window.AudioContext || window.webkitAudioContext) : null;
    return Boolean(AudioCtx && typeof AudioCtx.prototype?.setSinkId === 'function');
  }

  getSinkId() {
    return this.ctx?.sinkId ?? this.sinkId ?? '';
  }

  async setOutputDevice(sinkId) {
    const nextId = String(sinkId || '');
    const ctx = await this.resume();
    if (typeof ctx.setSinkId !== 'function') {
      throw new Error('Browser does not support AudioContext.setSinkId');
    }
    await ctx.setSinkId(nextId);
    this.sinkId = nextId;
    this.#saveSinkId(nextId);
    return { ok: true, sinkId: nextId };
  }

  async enumerateOutputDevices() {
    if (typeof navigator === 'undefined' || !navigator.mediaDevices?.enumerateDevices) {
      return [];
    }
    try {
      const devices = await navigator.mediaDevices.enumerateDevices();
      return devices
        .filter((d) => d.kind === 'audiooutput')
        .map((d, idx) => ({
          deviceId: d.deviceId,
          groupId: d.groupId || '',
          label: d.label || (d.deviceId === 'default' || d.deviceId === '' ? 'System Default Audio' : `Audio Output ${idx + 1}`),
        }));
    } catch {
      return [];
    }
  }

  ensureContext() {
    if (this.destroyed) {
      throw new Error('AudioEngine has been destroyed');
    }
    if (this.ctx) return this.ctx;

    const AudioCtx = window.AudioContext || window.webkitAudioContext;
    if (!AudioCtx) {
      throw new Error('Web Audio API is not supported in this browser');
    }

    const ctx = new AudioCtx({ latencyHint: 'interactive' });
    this.ctx = ctx;

    // Master bus: Sum -> 18 Hz DC-blocker -> Master Gain -> Limiter -> Soft-Clipper (-0.3 dBFS) -> Analyser -> Monitor
    this.masterSum = ctx.createGain();
    this.dcBlocker = ctx.createBiquadFilter();
    this.dcBlocker.type = 'highpass';
    this.dcBlocker.frequency.value = 18;
    this.dcBlocker.Q.value = Math.SQRT1_2;

    this.masterGainNode = ctx.createGain();
    this.masterGainNode.gain.value = this.masterGainValue;

    this.limiter = ctx.createDynamicsCompressor();
    this.limiter.threshold.value = -1.5;
    this.limiter.knee.value = 2;
    this.limiter.ratio.value = 20;
    this.limiter.attack.value = 0.001;
    this.limiter.release.value = 0.05;

    this.softClipper = ctx.createWaveShaper();
    this.softClipper.curve = buildSoftClipCurve(4096);
    this.softClipper.oversample = '2x';

    this.masterAnalyser = ctx.createAnalyser();
    this.masterAnalyser.fftSize = 256;
    this.masterAnalyser.smoothingTimeConstant = 0.75;
    this.masterMeterBuf = new Float32Array(this.masterAnalyser.fftSize);

    this.monitorGain = ctx.createGain();
    this.monitorGain.gain.value = (this.monitorMuted && !this.monitorOverride) ? 0 : 1;

    this.pflCueBus = ctx.createGain();
    this.pflCueBus.gain.value = 1;

    this.silentSink = ctx.createGain();
    this.silentSink.gain.value = 0;

    this.masterSum.connect(this.dcBlocker);
    this.dcBlocker.connect(this.masterGainNode);
    this.masterGainNode.connect(this.limiter);
    this.limiter.connect(this.softClipper);
    this.softClipper.connect(this.masterAnalyser);
    this.masterAnalyser.connect(this.monitorGain);
    this.monitorGain.connect(ctx.destination);
    this.pflCueBus.connect(ctx.destination);
    this.silentSink.connect(ctx.destination);

    if (this.sinkId && typeof ctx.setSinkId === 'function') {
      ctx.setSinkId(this.sinkId).catch(() => {
        this.sinkId = '';
        this.#saveSinkId('');
      });
    }

    for (const id of VALID_DECKS) {
      const deck = this.decks[id];
      deck.dsp = createDeckDSP(ctx);
      deck.crossfadeGain = ctx.createGain();
      deck.dsp.output.connect(deck.crossfadeGain);
      deck.crossfadeGain.connect(this.masterSum);
      deck.dsp.pflOutput.connect(this.pflCueBus);
    }

    this.sampler = new Sampler(ctx, this.masterSum);
    this.#applyCrossfaderToAudio();
    return ctx;
  }

  async resume() {
    const ctx = this.ensureContext();
    if (ctx.state === 'suspended') {
      await ctx.resume();
    }
    return ctx;
  }

  getContext() {
    return this.ctx;
  }

  getSampler() {
    this.ensureContext();
    return this.sampler;
  }

  #getDeck(deckId) {
    const key = String(deckId || '').toUpperCase();
    const deck = this.decks[key];
    if (!deck) {
      throw new Error(`Invalid deck ID: ${deckId}`);
    }
    return deck;
  }

  #emitState(deckId) {
    if (typeof this.onStateChange === 'function') {
      this.onStateChange(deckId, this.getDeckState(deckId));
    }
  }

  #getClockNow() {
    if (!this.ctx) return 0;
    if (typeof this.ctx.getOutputTimestamp === 'function') {
      const ts = this.ctx.getOutputTimestamp();
      if (ts && Number.isFinite(ts.contextTime) && ts.contextTime > 0) {
        return ts.contextTime;
      }
    }
    return this.ctx.currentTime;
  }

  getPlayheadSec(deckId) {
    const deck = this.#getDeck(deckId);
    if (!deck.track) return 0;

    if (deck.mode === 'element' && deck.audioEl) {
      return clamp(deck.audioEl.currentTime || 0, 0, deck.durationSec || 86400);
    }

    if (!deck.playing) {
      return clamp(deck.pausedAtSec, 0, deck.durationSec || 86400);
    }

    const now = this.#getClockNow();
    const rate = clamp(deck.playbackRate * (1 + deck.pitchBendRatio), 0.25, 4);
    let pos = deck.startOffsetSec + (now - deck.startAudioTime) * rate;

    if (deck.loop.active && deck.loop.endSec > deck.loop.startSec) {
      const loopLen = deck.loop.endSec - deck.loop.startSec;
      if (pos >= deck.loop.endSec) {
        pos = deck.loop.startSec + ((pos - deck.loop.startSec) % loopLen);
      }
    }

    return clamp(pos, 0, deck.durationSec || 86400);
  }

  /**
   * Ghost playhead elapsed position when Slip Mode is engaged.
   */
  getSlipGhostSec(deckId) {
    const deck = this.#getDeck(deckId);
    if (!deck.slipActive || !deck.playing) {
      return this.getPlayheadSec(deck.id);
    }
    const now = this.#getClockNow();
    const rate = clamp(deck.playbackRate * (1 + deck.pitchBendRatio), 0.25, 4);
    return clamp(deck.slipOffsetSec + (now - deck.slipStartAudioTime) * rate, 0, deck.durationSec || 86400);
  }

  getDeckState(deckId) {
    const deck = this.#getDeck(deckId);
    return {
      id: deck.id,
      track: deck.track,
      mode: deck.mode,
      playing: deck.playing,
      playheadSec: this.getPlayheadSec(deck.id),
      slipGhostSec: this.getSlipGhostSec(deck.id),
      durationSec: deck.durationSec,
      bpm: deck.bpm,
      effectiveBpm: Math.round(deck.bpm * deck.playbackRate * 10) / 10,
      beatOffsetMs: deck.beatOffsetMs,
      keyCamelot: deck.keyCamelot,
      keyLock: deck.keyLock,
      quantize: deck.quantize,
      slipActive: deck.slipActive,
      beatJumpBeats: deck.beatJumpBeats,
      lufsIntegrated: deck.lufsIntegrated,
      replayGainDb: deck.replayGainDb,
      effectiveTrimDb: deck.effectiveTrimDb,
      mixInMs: deck.mixInMs,
      mixOutMs: deck.mixOutMs,
      playbackRate: deck.playbackRate,
      volume: deck.volume,
      filterPos: deck.filterPos,
      pfl: deck.pfl,
      cues: deck.cues.slice(),
      loop: { ...deck.loop },
    };
  }

  isPlaying(deckId) {
    return this.#getDeck(deckId).playing;
  }

  getLimiterReductionDb() {
    if (!this.limiter) return 0;
    const red = Number(this.limiter.reduction);
    return Number.isFinite(red) ? red : 0;
  }

  async loadTrack(deckId, trackInfo) {
    const deck = this.#getDeck(deckId);
    await this.resume();

    this.ejectDeck(deck.id);

    const loadSeq = ++deck.loadSeq;
    const source = trackInfo?.source || 'library';
    const durationHint = Number(trackInfo?.durationSec ?? trackInfo?.duration_sec ?? (trackInfo?.duration_ms ? trackInfo.duration_ms / 1000 : 0));

    deck.track = { ...trackInfo };
    deck.durationSec = Math.max(0, durationHint);
    deck.bpm = clamp(Number(trackInfo?.bpm) || 120, 45, 240);
    deck.beatOffsetMs = Number(trackInfo?.beat_offset_ms) || 0;
    deck.keyCamelot = trackInfo?.key_camelot || '8A';
    deck.lufsIntegrated = Number(trackInfo?.lufs_integrated ?? -14);
    deck.replayGainDb = Number(trackInfo?.replay_gain_db) || 0;
    deck.mixInMs = Number(trackInfo?.mix_in_ms) || 0;
    deck.mixOutMs = Number(trackInfo?.mix_out_ms) || 0;
    deck.persistedPeaks = trackInfo?.peaks instanceof Uint8Array
      ? trackInfo.peaks
      : Array.isArray(trackInfo?.peaks)
        ? new Uint8Array(trackInfo.peaks)
        : null;
    deck.zoomedPeaks = null;
    deck.cues = Array.isArray(trackInfo?.cues) && trackInfo.cues.length === 8
      ? trackInfo.cues.slice()
      : new Array(8).fill(null);
    deck.loop = { active: false, beats: 4, startSec: 0, endSec: 0, isRoll: false, savedSlip: false };
    deck.pausedAtSec = 0;
    deck.startOffsetSec = 0;
    deck.playbackRate = 1.0;
    deck.transcodeRetried = false;

    this.#applyDeckTrim(deck);

    // 1. Instant Zero-Setup Demo Synth Track
    if (source === 'demo' || trackInfo?.playable_reason === 'demo_synth') {
      const synth = synthesizeDemoTrack(this.ctx, trackInfo);
      if (deck.loadSeq !== loadSeq || this.destroyed) return null;
      deck.mode = 'buffer';
      deck.audioBuffer = synth.audioBuffer;
      deck.durationSec = synth.audioBuffer.duration;
      deck.zoomedPeaks = synth.peaks;
      deck.persistedPeaks = synth.peaks;
      deck.cues = synth.cues.slice();
      deck.mixInMs = synth.track.mix_in_ms;
      deck.mixOutMs = synth.track.mix_out_ms;
      this.#applyAutoCue(deck);
      this.#emitState(deck.id);
      return this.getDeckState(deck.id);
    }

    // 2. Browser Local File (showDirectoryPicker / <input type="file"> / Drag-and-Drop)
    if (source === 'local_file' && trackInfo?.file) {
      const bufferLimitSec = isLowResourceDevice() ? 210 : 360;
      const shouldDecodeBuffer = trackInfo.file.size <= 35 * 1024 * 1024 && (durationHint === 0 || durationHint <= bufferLimitSec);
      if (shouldDecodeBuffer) {
        try {
          const arrayBuf = await trackInfo.file.arrayBuffer();
          if (deck.loadSeq !== loadSeq || this.destroyed) return null;
          const audioBuffer = await this.ctx.decodeAudioData(arrayBuf);
          if (deck.loadSeq !== loadSeq || this.destroyed) return null;
          deck.mode = 'buffer';
          deck.audioBuffer = audioBuffer;
          deck.durationSec = audioBuffer.duration;
          deck.zoomedPeaks = buildZoomedPeaksFromBuffer(audioBuffer);
          this.#applyAutoCue(deck);
          if (trackInfo.provenance !== 'measured' || !deck.persistedPeaks) {
            this.#dispatchWorkerAnalysis(deck.track.id, audioBuffer);
          }
          this.#emitState(deck.id);
          return this.getDeckState(deck.id);
        } catch {
          if (deck.loadSeq !== loadSeq || this.destroyed) return null;
        }
      }
      const blobUrl = getOrCreateObjectUrl(trackInfo);
      deck.track.url = blobUrl;
      await this.#loadMediaElementFallback(deck, blobUrl, loadSeq);
      this.#emitState(deck.id);
      return this.getDeckState(deck.id);
    }

    // 3. Server Library or Proxied Streaming / Media Server Track (Audius, OpenSubsonic, Preview, DLNA)
    const trackUrl = trackInfo?.stream_url || trackInfo?.url || `${this.apiBase}api/audio/${encodeURIComponent(trackInfo.id)}`;
    deck.track.url = trackUrl;

    const bufferLimitSec = isLowResourceDevice() ? 210 : 360;
    const isRemoteSource = source === 'audius' || source === 'subsonic' || source === 'preview' || source === 'dlna';
    const preferBuffer = (durationHint > 0 && durationHint <= bufferLimitSec) || (isRemoteSource && durationHint === 0);

    if (preferBuffer) {
      const controller = new AbortController();
      deck.fetchController = controller;
      try {
        const res = await fetch(trackUrl, { signal: controller.signal, credentials: 'same-origin' });
        if (!res.ok) throw new Error(`HTTP ${res.status}`);
        const contentLen = Number(res.headers.get('content-length') || 0);
        if (contentLen > 25 * 1024 * 1024) {
          throw new Error('stream exceeds buffer threshold');
        }
        const arrayBuf = await res.arrayBuffer();
        if (deck.loadSeq !== loadSeq || this.destroyed) return null;
        if (arrayBuf.byteLength > 25 * 1024 * 1024) {
          throw new Error('stream exceeds buffer threshold');
        }

        const audioBuffer = await this.ctx.decodeAudioData(arrayBuf);
        if (deck.loadSeq !== loadSeq || this.destroyed) return null;

        deck.fetchController = null;
        deck.mode = 'buffer';
        deck.audioBuffer = audioBuffer;
        deck.durationSec = audioBuffer.duration;
        deck.zoomedPeaks = buildZoomedPeaksFromBuffer(audioBuffer);
        this.#applyAutoCue(deck);

        if (trackInfo?.provenance !== 'measured' || !deck.persistedPeaks) {
          this.#dispatchWorkerAnalysis(deck.track.id, audioBuffer);
        }

        this.#emitState(deck.id);
        return this.getDeckState(deck.id);
      } catch (err) {
        deck.fetchController = null;
        if (err && err.name === 'AbortError') return null;
        if (deck.loadSeq !== loadSeq || this.destroyed) return null;
      }
    }

    await this.#loadMediaElementFallback(deck, trackUrl, loadSeq);
    this.#emitState(deck.id);
    return this.getDeckState(deck.id);
  }

  async #loadMediaElementFallback(deck, trackUrl, loadSeq) {
    if (!deck.audioEl) {
      const el = document.createElement('audio');
      el.crossOrigin = 'anonymous';
      el.preload = 'metadata';
      el.preservesPitch = Boolean(deck.keyLock);
      el.mozPreservesPitch = Boolean(deck.keyLock);
      el.webkitPreservesPitch = Boolean(deck.keyLock);

      el.addEventListener('ended', () => {
        if (deck.mode !== 'element') return;
        deck.playing = false;
        deck.pausedAtSec = deck.durationSec;
        this.#clearLoopWatch(deck);
        this.#emitState(deck.id);
        if (typeof this.onTrackEnded === 'function') {
          this.onTrackEnded(deck.id, deck.track);
        }
      });

      el.addEventListener('loadedmetadata', () => {
        if (deck.mode === 'element' && Number.isFinite(el.duration) && el.duration > 0) {
          deck.durationSec = el.duration;
          this.#emitState(deck.id);
        }
      });

      el.addEventListener('error', () => {
        if (deck.mode !== 'element' || !deck.track) return;
        if (!deck.transcodeRetried && deck.track.source !== 'local_file') {
          deck.transcodeRetried = true;
          const retryUrl = appendTranscodeParam(deck.track.url);
          el.src = retryUrl;
          el.load();
          if (deck.playing) {
            el.play().catch(() => {});
          }
        }
      });

      deck.audioEl = el;
      deck.mediaElementSource = this.ctx.createMediaElementSource(el);
      deck.mediaElementSource.connect(deck.dsp.input);
    }

    if (deck.loadSeq !== loadSeq || this.destroyed) return;
    deck.mode = 'element';
    deck.audioBuffer = null;
    deck.audioEl.playbackRate = deck.playbackRate;
    deck.audioEl.preservesPitch = Boolean(deck.keyLock);
    deck.audioEl.src = trackUrl;
    deck.audioEl.load();
  }

  ejectDeck(deckId) {
    const deck = this.#getDeck(deckId);
    deck.loadSeq += 1;

    if (deck.fetchController) {
      try {
        deck.fetchController.abort();
      } catch {
        // ignore
      }
      deck.fetchController = null;
    }

    this.#stopBufferSource(deck);
    this.#clearLoopWatch(deck);
    this.cancelTempoRecovery(deck.id);

    if (deck.audioEl) {
      try {
        deck.audioEl.pause();
        deck.audioEl.removeAttribute('src');
        deck.audioEl.load();
      } catch {
        // ignore
      }
    }

    deck.audioBuffer = null;
    deck.zoomedPeaks = null;
    deck.persistedPeaks = null;
    deck.track = null;
    deck.mode = 'none';
    deck.playing = false;
    deck.slipActive = false;
    deck.pausedAtSec = 0;
    deck.startOffsetSec = 0;
    deck.durationSec = 0;
    this.#emitState(deck.id);
  }

  #stopBufferSource(deck) {
    if (deck.sourceNode) {
      const src = deck.sourceNode;
      src.onended = null;
      try {
        src.stop();
      } catch {
        // ignore
      }
      try {
        src.disconnect();
      } catch {
        // ignore
      }
      deck.sourceNode = null;
    }
  }

  #startBufferSourceAt(deck, offsetSec) {
    this.#stopBufferSource(deck);
    if (!deck.audioBuffer || !this.ctx) return;

    const src = this.ctx.createBufferSource();
    src.buffer = deck.audioBuffer;
    const rate = clamp(deck.playbackRate * (1 + deck.pitchBendRatio), 0.25, 4);
    src.playbackRate.value = rate;

    if (deck.loop.active && deck.loop.endSec > deck.loop.startSec) {
      src.loop = true;
      src.loopStart = deck.loop.startSec;
      src.loopEnd = deck.loop.endSec;
    }

    src.connect(deck.dsp.input);
    const clampedOffset = clamp(offsetSec, 0, Math.max(0, deck.durationSec - 0.005));
    const clockNow = this.#getClockNow();
    deck.startAudioTime = clockNow;
    deck.startOffsetSec = clampedOffset;
    deck.sourceNode = src;

    src.onended = () => {
      if (deck.sourceNode !== src) return;
      deck.sourceNode = null;
      if (deck.playing && !deck.loop.active) {
        deck.playing = false;
        deck.pausedAtSec = deck.durationSec;
        this.#emitState(deck.id);
        if (typeof this.onTrackEnded === 'function') {
          this.onTrackEnded(deck.id, deck.track);
        }
      }
    };

    src.start(this.ctx.currentTime, clampedOffset);
  }

  async play(deckId, opts = {}) {
    const deck = this.#getDeck(deckId);
    if (!deck.track || deck.playing) return;
    await this.resume();

    if (opts?.autoSync && this.autoSyncEnabled) {
      const other = this.decks[deck.id === 'A' ? 'B' : 'A'];
      if (other.playing && other.track) {
        this.syncDeck(deck.id);
      }
    }

    if (deck.mode === 'buffer' && deck.audioBuffer) {
      const startAt = deck.pausedAtSec >= deck.durationSec ? 0 : deck.pausedAtSec;
      deck.playing = true;
      if (deck.slipActive) {
        deck.slipStartAudioTime = this.#getClockNow();
        deck.slipOffsetSec = startAt;
      }
      this.#startBufferSourceAt(deck, startAt);
      this.#emitState(deck.id);
    } else if (deck.mode === 'element' && deck.audioEl) {
      deck.playing = true;
      deck.audioEl.playbackRate = clamp(deck.playbackRate * (1 + deck.pitchBendRatio), 0.25, 4);
      if (deck.slipActive) {
        deck.slipStartAudioTime = this.#getClockNow();
        deck.slipOffsetSec = deck.audioEl.currentTime || 0;
      }
      try {
        await deck.audioEl.play();
      } catch {
        deck.playing = false;
      }
      this.#ensureElementLoopWatch(deck);
      this.#emitState(deck.id);
    }
  }

  pause(deckId) {
    const deck = this.#getDeck(deckId);
    if (!deck.playing) return;

    const currentPos = this.getPlayheadSec(deck.id);
    deck.playing = false;
    deck.pausedAtSec = currentPos;

    if (deck.mode === 'buffer') {
      this.#stopBufferSource(deck);
    } else if (deck.mode === 'element' && deck.audioEl) {
      deck.audioEl.pause();
      this.#clearLoopWatch(deck);
    }
    this.#emitState(deck.id);
  }

  async togglePlay(deckId, opts = {}) {
    const deck = this.#getDeck(deckId);
    if (deck.playing) {
      this.pause(deckId);
    } else {
      await this.play(deckId, opts);
    }
  }

  seek(deckId, sec, options = {}) {
    const deck = this.#getDeck(deckId);
    if (!deck.track) return;
    let target = clamp(sec, 0, deck.durationSec || 86400);

    if (options.snapToGrid && deck.quantize) {
      target = this.#snapTimeToBeat(deck, target);
    }

    if (deck.mode === 'buffer') {
      deck.pausedAtSec = target;
      deck.startOffsetSec = target;
      if (deck.playing) {
        this.#startBufferSourceAt(deck, target);
      }
    } else if (deck.mode === 'element' && deck.audioEl) {
      deck.audioEl.currentTime = target;
      deck.pausedAtSec = target;
    }

    if (!options.preserveSlip && deck.slipActive && !deck.playing) {
      deck.slipOffsetSec = target;
    }
    this.#emitState(deck.id);
  }

  #snapTimeToBeat(deck, sec) {
    const beatSec = 60 / clamp(deck.bpm || 120, 45, 240);
    const offsetSec = (deck.beatOffsetMs || 0) / 1000;
    const k = Math.round((sec - offsetSec) / beatSec);
    return clamp(offsetSec + k * beatSec, 0, deck.durationSec || 86400);
  }

  // --- Slip Mode, Quantize, Key Lock & Beat Jump ---
  setSlip(deckId, enabled) {
    const deck = this.#getDeck(deckId);
    const next = Boolean(enabled);
    if (deck.slipActive === next) return;
    if (next) {
      deck.slipOffsetSec = this.getPlayheadSec(deck.id);
      deck.slipStartAudioTime = this.#getClockNow();
      deck.slipActive = true;
    } else {
      const ghostPos = this.getSlipGhostSec(deck.id);
      deck.slipActive = false;
      if (deck.playing && Math.abs(ghostPos - this.getPlayheadSec(deck.id)) > 0.04) {
        this.seek(deck.id, ghostPos, { preserveSlip: true });
        return;
      }
    }
    this.#emitState(deck.id);
  }

  releaseSlipToGhost(deckId) {
    const deck = this.#getDeck(deckId);
    if (!deck.slipActive || !deck.playing) return;
    const ghostPos = this.getSlipGhostSec(deck.id);
    this.seek(deck.id, ghostPos, { preserveSlip: true });
  }

  setQuantize(deckId, enabled) {
    const deck = this.#getDeck(deckId);
    deck.quantize = Boolean(enabled);
    this.#emitState(deck.id);
  }

  setKeyLock(deckId, enabled) {
    const deck = this.#getDeck(deckId);
    deck.keyLock = Boolean(enabled);
    if (deck.audioEl) {
      deck.audioEl.preservesPitch = deck.keyLock;
      deck.audioEl.mozPreservesPitch = deck.keyLock;
      deck.audioEl.webkitPreservesPitch = deck.keyLock;
    }
    this.#emitState(deck.id);
  }

  setBeatJumpSize(deckId, beats) {
    const deck = this.#getDeck(deckId);
    deck.beatJumpBeats = clamp(Number(beats) || 4, 0.25, 32);
    this.#emitState(deck.id);
  }

  beatJump(deckId, beats) {
    const deck = this.#getDeck(deckId);
    if (!deck.track) return;
    const jumpBeats = Number(beats) || deck.beatJumpBeats || 4;
    const beatSec = 60 / clamp(deck.bpm || 120, 45, 240);
    const cur = this.getPlayheadSec(deck.id);
    const target = clamp(cur + jumpBeats * beatSec, 0, deck.durationSec || 86400);
    this.seek(deck.id, target, { snapToGrid: deck.quantize, preserveSlip: true });
  }

  // --- Hot Cues (8 slots: 0..7) ---
  setCue(deckId, slot, timeSec = null) {
    const deck = this.#getDeck(deckId);
    const idx = clamp(Math.floor(slot), 0, 7);
    let pos = timeSec !== null && Number.isFinite(timeSec)
      ? clamp(timeSec, 0, deck.durationSec || 86400)
      : this.getPlayheadSec(deck.id);
    if (deck.quantize && timeSec === null) {
      pos = this.#snapTimeToBeat(deck, pos);
    }
    deck.cues[idx] = pos;
    this.#emitState(deck.id);
    if (this.onCueChange) {
      this.onCueChange(deck.id, deck.track, deck.cues.slice(), deck);
    }
    return pos;
  }

  replaceCues(deckId, cuesArr) {
    const deck = this.#getDeck(deckId);
    if (!Array.isArray(cuesArr)) return;
    const next = new Array(8).fill(null);
    for (let i = 0; i < 8 && i < cuesArr.length; i += 1) {
      const v = cuesArr[i];
      if (v !== null && v !== undefined && Number.isFinite(Number(v)) && Number(v) >= 0) {
        next[i] = clamp(Number(v), 0, deck.durationSec || 86400);
      }
    }
    deck.cues = next;
    this.#emitState(deck.id);
  }

  async jumpCue(deckId, slot) {
    const deck = this.#getDeck(deckId);
    const idx = clamp(Math.floor(slot), 0, 7);
    const pos = deck.cues[idx];
    if (pos === null || pos === undefined) {
      return this.setCue(deck.id, idx);
    }
    this.seek(deck.id, pos, { preserveSlip: true });
    if (!deck.playing) {
      await this.play(deck.id);
    }
    return pos;
  }

  clearCue(deckId, slot) {
    const deck = this.#getDeck(deckId);
    const idx = clamp(Math.floor(slot), 0, 7);
    deck.cues[idx] = null;
    this.#emitState(deck.id);
    if (this.onCueChange) {
      this.onCueChange(deck.id, deck.track, deck.cues.slice(), deck);
    }
  }

  getCues(deckId) {
    return this.#getDeck(deckId).cues.slice();
  }

  // --- Beat Loops & Momentary Loop Roll ---
  setLoop(deckId, beats, opts = {}) {
    const deck = this.#getDeck(deckId);
    if (!deck.track) return null;
    const clampedBeats = clamp(Number(beats) || 4, 0.125, 16);
    const beatSec = 60 / Math.max(45, deck.bpm);
    const loopDur = beatSec * clampedBeats;
    const nowPos = this.getPlayheadSec(deck.id);

    const offsetSec = (deck.beatOffsetMs || 0) / 1000;
    const k = Math.round((nowPos - offsetSec) / beatSec);
    const snapped = clamp(offsetSec + k * beatSec, 0, Math.max(0, deck.durationSec - loopDur));
    const startSec = deck.quantize && Math.abs(snapped - nowPos) <= beatSec * 0.48 ? snapped : nowPos;
    const endSec = clamp(startSec + loopDur, startSec + 0.04, deck.durationSec || startSec + loopDur);

    deck.loop = {
      active: true,
      beats: clampedBeats,
      startSec,
      endSec,
      isRoll: Boolean(opts.isRoll),
      savedSlip: Boolean(opts.savedSlip),
    };

    if (deck.mode === 'buffer' && deck.playing) {
      this.#startBufferSourceAt(deck, clamp(nowPos, startSec, endSec - 0.01));
    } else if (deck.mode === 'element') {
      this.#ensureElementLoopWatch(deck);
    }

    this.#emitState(deck.id);
    return { ...deck.loop };
  }

  clearLoop(deckId) {
    const deck = this.#getDeck(deckId);
    const wasRoll = deck.loop.isRoll;
    const savedSlip = deck.loop.savedSlip;
    const curPos = wasRoll && deck.slipActive ? this.getSlipGhostSec(deck.id) : this.getPlayheadSec(deck.id);

    deck.loop = { active: false, beats: deck.loop.beats, startSec: 0, endSec: 0, isRoll: false, savedSlip: false };
    this.#clearLoopWatch(deck);

    if (wasRoll && !savedSlip) {
      deck.slipActive = false;
    }

    if (deck.mode === 'buffer' && deck.sourceNode) {
      deck.sourceNode.loop = false;
      if (deck.playing) {
        this.#startBufferSourceAt(deck, curPos);
      }
    } else if (wasRoll && deck.playing) {
      this.seek(deck.id, curPos, { preserveSlip: true });
    }
    this.#emitState(deck.id);
  }

  toggleLoop(deckId, beats = 4) {
    const deck = this.#getDeck(deckId);
    if (deck.loop.active && Math.abs(deck.loop.beats - beats) < 0.001) {
      this.clearLoop(deckId);
    } else {
      this.setLoop(deckId, beats);
    }
  }

  startLoopRoll(deckId, beats = 0.5) {
    const deck = this.#getDeck(deckId);
    if (!deck.track) return;
    const prevSlip = deck.slipActive;
    if (!prevSlip) {
      deck.slipOffsetSec = this.getPlayheadSec(deck.id);
      deck.slipStartAudioTime = this.#getClockNow();
      deck.slipActive = true;
    }
    this.setLoop(deck.id, beats, { isRoll: true, savedSlip: prevSlip });
  }

  endLoopRoll(deckId) {
    const deck = this.#getDeck(deckId);
    if (!deck.loop.active || !deck.loop.isRoll) return;
    this.clearLoop(deck.id);
  }

  getLoop(deckId) {
    return { ...this.#getDeck(deckId).loop };
  }

  #ensureElementLoopWatch(deck) {
    this.#clearLoopWatch(deck);
    if (!deck.loop.active || deck.mode !== 'element' || !deck.playing) return;
    deck.loopWatchTimer = setInterval(() => {
      if (!deck.playing || !deck.loop.active || !deck.audioEl) return;
      if (deck.audioEl.currentTime >= deck.loop.endSec) {
        deck.audioEl.currentTime = deck.loop.startSec;
      }
    }, 20);
  }

  #clearLoopWatch(deck) {
    if (deck.loopWatchTimer) {
      clearInterval(deck.loopWatchTimer);
      deck.loopWatchTimer = null;
    }
  }

  // --- Tempo, Sync, Tap Tempo, Octave Flip, Beatgrid Slip, Gradual Recovery ---
  setTempo(deckId, rate) {
    const deck = this.#getDeck(deckId);
    const nextRate = clamp(Number(rate) || 1.0, 0.5, 2.0);
    if (deck.playing && deck.mode === 'buffer') {
      const pos = this.getPlayheadSec(deck.id);
      deck.startOffsetSec = pos;
      deck.startAudioTime = this.#getClockNow();
      if (deck.slipActive) {
        deck.slipOffsetSec = this.getSlipGhostSec(deck.id);
        deck.slipStartAudioTime = deck.startAudioTime;
      }
    }
    deck.playbackRate = nextRate;
    this.#applyEffectivePlaybackRate(deck);
    this.#emitState(deck.id);
  }

  setPitchBend(deckId, bendRatio) {
    const deck = this.#getDeck(deckId);
    if (deck.playing && deck.mode === 'buffer') {
      const pos = this.getPlayheadSec(deck.id);
      deck.startOffsetSec = pos;
      deck.startAudioTime = this.#getClockNow();
    }
    deck.pitchBendRatio = clamp(Number(bendRatio) || 0, -0.15, 0.15);
    this.#applyEffectivePlaybackRate(deck);
  }

  #applyEffectivePlaybackRate(deck) {
    const effective = clamp(deck.playbackRate * (1 + deck.pitchBendRatio), 0.25, 4);
    if (deck.mode === 'buffer' && deck.sourceNode && this.ctx) {
      deck.sourceNode.playbackRate.setValueAtTime(effective, this.ctx.currentTime);
    } else if (deck.mode === 'element' && deck.audioEl) {
      deck.audioEl.playbackRate = effective;
    }
  }

  syncDeck(deckId) {
    const deck = this.#getDeck(deckId);
    const other = this.decks[deck.id === 'A' ? 'B' : 'A'];
    if (!deck.track || !other.track || deck.bpm <= 0) return;

    const targetBpm = other.bpm * other.playbackRate;
    const ratio = clamp(targetBpm / deck.bpm, 0.5, 2.0);
    this.setTempo(deck.id, ratio);
  }

  tapTempo(deckId) {
    const deck = this.#getDeck(deckId);
    const now = performance.now();
    const prev = deck.tapTimes[deck.tapTimes.length - 1];
    if (prev && now - prev > 2500) {
      deck.tapTimes = [];
    }
    deck.tapTimes.push(now);
    if (deck.tapTimes.length > 6) {
      deck.tapTimes.shift();
    }
    if (deck.tapTimes.length >= 2) {
      let sum = 0;
      for (let i = 1; i < deck.tapTimes.length; i += 1) {
        sum += deck.tapTimes[i] - deck.tapTimes[i - 1];
      }
      const avgMs = sum / (deck.tapTimes.length - 1);
      if (avgMs > 0) {
        deck.bpm = Math.round(clamp(60000 / avgMs, 55, 195) * 10) / 10;
        this.#emitState(deck.id);
      }
    }
    return deck.bpm;
  }

  flipBpmOctave(deckId, factor) {
    const deck = this.#getDeck(deckId);
    const mult = factor >= 1.5 ? 2 : 0.5;
    deck.bpm = Math.round(clamp(deck.bpm * mult, 45, 240) * 10) / 10;
    this.#emitState(deck.id);
    return deck.bpm;
  }

  nudgeBeatgrid(deckId, deltaMs = 10) {
    const deck = this.#getDeck(deckId);
    deck.beatOffsetMs = Math.round(deck.beatOffsetMs + (Number(deltaMs) || 0));
    this.#emitState(deck.id);
    return deck.beatOffsetMs;
  }

  stepGradualTempoRecovery(deckId, targetRate = 1.0, stepPerBeat = 0.0015) {
    const deck = this.#getDeck(deckId);
    const target = clamp(targetRate, 0.5, 2.0);
    const diff = target - deck.playbackRate;
    if (Math.abs(diff) <= stepPerBeat) {
      this.setTempo(deck.id, target);
      return true;
    }
    this.setTempo(deck.id, deck.playbackRate + Math.sign(diff) * stepPerBeat);
    return false;
  }

  startTempoRecovery(deckId, targetRate = 1.0) {
    const deck = this.#getDeck(deckId);
    this.cancelTempoRecovery(deck.id);
    const beatMs = Math.max(250, Math.round(60000 / Math.max(55, deck.bpm)));
    deck.recoveryTimer = setInterval(() => {
      if (!deck.playing || this.destroyed) {
        this.cancelTempoRecovery(deck.id);
        return;
      }
      const done = this.stepGradualTempoRecovery(deck.id, targetRate, 0.0015);
      if (done) {
        this.cancelTempoRecovery(deck.id);
      }
    }, beatMs);
  }

  cancelTempoRecovery(deckId) {
    const deck = this.#getDeck(deckId);
    if (deck.recoveryTimer) {
      clearInterval(deck.recoveryTimer);
      deck.recoveryTimer = null;
    }
  }

  // --- Mixer, Crossfader Fusion (with State-Leak Fix) & Auto-Gain ---
  #applyDeckTrim(deck) {
    if (!deck.dsp) return;
    const targetOffsetDb = this.autoGainTargetLufs === -9 ? 3.5 : 0;
    const gainDb = this.autoGainEnabled
      ? clamp(deck.replayGainDb + targetOffsetDb, -18, 9)
      : 0;
    deck.effectiveTrimDb = Math.round(gainDb * 10) / 10;
    const autoMult = Math.pow(10, gainDb / 20);
    deck.dsp.setTrim(deck.userTrim * autoMult);
  }

  setAutoGain(enabled) {
    this.autoGainEnabled = Boolean(enabled);
    for (const id of VALID_DECKS) {
      this.#applyDeckTrim(this.decks[id]);
      this.#emitState(id);
    }
  }

  setAutoCue(enabled) {
    this.autoCueEnabled = Boolean(enabled);
  }

  setAutoSync(enabled) {
    this.autoSyncEnabled = Boolean(enabled);
  }

  #detectFirstBeatSec(audioBuffer) {
    if (!audioBuffer || audioBuffer.length === 0) return 0;
    const sr = audioBuffer.sampleRate || 44100;
    const ch0 = audioBuffer.getChannelData(0);
    const ch1 = audioBuffer.numberOfChannels > 1 ? audioBuffer.getChannelData(1) : null;
    const frameLen = Math.max(128, Math.floor(sr * 0.02));
    const maxScan = Math.min(ch0.length, Math.floor(sr * 30));
    const threshold = 0.016;

    for (let start = 0; start + frameLen <= maxScan; start += frameLen) {
      let sumSq = 0;
      for (let i = start; i < start + frameLen; i += 1) {
        const s = ch1 ? 0.5 * (ch0[i] + ch1[i]) : ch0[i];
        sumSq += s * s;
      }
      const rms = Math.sqrt(sumSq / frameLen);
      if (rms >= threshold) {
        const sec = start / sr;
        return sec < 0.04 ? 0 : Math.max(0, sec - 0.015);
      }
    }
    return 0;
  }

  #applyAutoCue(deck) {
    if (!this.autoCueEnabled || !deck.audioBuffer) return;
    const detected = deck.mixInMs > 0 && deck.mixInMs < deck.durationSec * 1000
      ? deck.mixInMs / 1000
      : this.#detectFirstBeatSec(deck.audioBuffer);
    const cuePos = clamp(detected, 0, Math.max(0, deck.durationSec - 0.25));
    if (deck.cues[0] === null || deck.cues[0] === undefined) {
      deck.cues[0] = cuePos;
    }
    deck.pausedAtSec = cuePos;
    deck.startOffsetSec = cuePos;
  }

  cancelAutoFade() {
    if (this.autoFadeRaf) {
      cancelAnimationFrame(this.autoFadeRaf);
      this.autoFadeRaf = 0;
    }
    if (typeof this.autoFadeCancel === 'function') {
      const fn = this.autoFadeCancel;
      this.autoFadeCancel = null;
      fn();
    }
  }

  async autoFadeTo(targetDeck, durationSec = 4.0, onProgress = null) {
    const target = targetDeck === 'B' ? 'B' : 'A';
    const other = target === 'A' ? 'B' : 'A';
    this.cancelAutoFade();
    await this.resume();

    const targetSt = this.#getDeck(target);
    const otherSt = this.#getDeck(other);
    if (!targetSt.track) {
      throw new Error(`Load a track on Deck ${target} first`);
    }
    if (!targetSt.playing) {
      await this.play(target, { autoSync: this.autoSyncEnabled });
    }

    const startVal = this.crossfader;
    const endVal = target === 'A' ? 0 : 1;
    const durMs = clamp(Number(durationSec) || 4.0, 0.5, 12) * 1000;
    const t0 = performance.now();

    return new Promise((resolve) => {
      let finished = false;
      this.autoFadeCancel = () => {
        if (!finished) {
          finished = true;
          resolve(false);
        }
      };

      const step = (now) => {
        if (finished || this.destroyed) return;
        const t = clamp((now - t0) / durMs, 0, 1);
        const eased = 0.5 - 0.5 * Math.cos(Math.PI * t);
        const v = startVal + (endVal - startVal) * eased;
        this.setCrossfader(v);
        if (typeof onProgress === 'function') {
          onProgress(v);
        }
        if (t >= 1) {
          finished = true;
          this.autoFadeRaf = 0;
          this.autoFadeCancel = null;
          setTimeout(() => {
            if (!this.destroyed && otherSt.playing && Math.abs(this.crossfader - endVal) < 0.05) {
              this.pause(other);
            }
          }, 150);
          resolve(true);
          return;
        }
        this.autoFadeRaf = requestAnimationFrame(step);
      };
      this.autoFadeRaf = requestAnimationFrame(step);
    });
  }

  captureDeckSlice(deckId, beats = 4) {
    const deck = this.#getDeck(deckId);
    if (!deck.audioBuffer || !this.ctx) {
      return null;
    }
    const buf = deck.audioBuffer;
    const sr = buf.sampleRate;
    const beatSec = 60 / clamp(deck.bpm || 120, 45, 240);
    let startSec = this.getPlayheadSec(deck.id);
    let durSec = Math.min(8.0, Math.max(0.25, (Number(beats) || 4) * beatSec));
    if (deck.loop.active && deck.loop.endSec > deck.loop.startSec) {
      startSec = deck.loop.startSec;
      durSec = Math.min(8.0, deck.loop.endSec - deck.loop.startSec);
    }
    const startSample = clamp(Math.floor(startSec * sr), 0, Math.max(0, buf.length - 1));
    const len = clamp(Math.floor(durSec * sr), 128, buf.length - startSample);
    const slice = this.ctx.createBuffer(buf.numberOfChannels, len, sr);
    const fadeLen = Math.min(Math.floor(sr * 0.005), Math.floor(len / 4));

    for (let ch = 0; ch < buf.numberOfChannels; ch += 1) {
      const srcData = buf.getChannelData(ch);
      const dstData = slice.getChannelData(ch);
      for (let i = 0; i < len; i += 1) {
        let s = srcData[startSample + i];
        if (fadeLen > 0 && i < fadeLen) s *= i / fadeLen;
        if (fadeLen > 0 && i >= len - fadeLen) s *= (len - 1 - i) / fadeLen;
        dstData[i] = s;
      }
    }
    const baseTitle = String(deck.track?.title || `Deck ${deck.id}`).slice(0, 14);
    return {
      buffer: slice,
      label: `${deck.id}: ${baseTitle}`,
    };
  }

  setAutoGainTargetLufs(targetLufs) {
    this.autoGainTargetLufs = targetLufs === -9 ? -9 : -14;
    for (const id of VALID_DECKS) {
      this.#applyDeckTrim(this.decks[id]);
      this.#emitState(id);
    }
  }

  setTrim(deckId, val) {
    const deck = this.#getDeck(deckId);
    deck.userTrim = clamp(val, 0, 2.0);
    this.#applyDeckTrim(deck);
  }

  setEQ(deckId, low, mid, high) {
    this.#getDeck(deckId).dsp?.setEQ(low, mid, high);
  }

  setStem(deckId, stem, val) {
    this.#getDeck(deckId).dsp?.setStem(stem, val);
  }

  setFilter(deckId, pos) {
    const deck = this.#getDeck(deckId);
    deck.filterPos = clamp(pos, -1, 1);
    deck.dsp?.setFilter(deck.filterPos);
  }

  setFX(deckId, x, y, wet) {
    const deck = this.#getDeck(deckId);
    deck.fxX = clamp(x, 0, 1);
    deck.fxY = clamp(y, 0, 1);
    deck.fxWet = clamp(wet, 0, 1);
    deck.dsp?.setFX(deck.fxX, deck.fxY, deck.fxWet);
  }

  setVolume(deckId, val) {
    const deck = this.#getDeck(deckId);
    deck.volume = clamp(val, 0, 1);
    deck.dsp?.setVolume(deck.volume);
  }

  setPFL(deckId, on) {
    const deck = this.#getDeck(deckId);
    deck.pfl = Boolean(on);
    deck.dsp?.setPFL(deck.pfl);
    this.#emitState(deck.id);
  }

  setCrossfader(pos) {
    this.crossfader = clamp(pos, 0, 1);
    this.#applyCrossfaderToAudio();
  }

  setCrossfaderMode(mode) {
    const next = VALID_FUSION_MODES.has(mode) ? mode : 'smooth';
    this.prevCrossfaderMode = this.crossfaderMode;
    this.crossfaderMode = next;
    this.#applyCrossfaderToAudio();
  }

  #applyCrossfaderToAudio() {
    if (!this.ctx) return;
    const x = this.crossfader;
    const now = this.ctx.currentTime;
    const deckA = this.decks.A;
    const deckB = this.decks.B;
    if (!deckA.crossfadeGain || !deckB.crossfadeGain) return;

    let gainA = Math.cos(x * Math.PI * 0.5);
    let gainB = Math.sin(x * Math.PI * 0.5);

    if (this.crossfaderMode === 'cut') {
      gainA = x <= 0.85 ? 1 : (1 - x) / 0.15;
      gainB = x >= 0.15 ? 1 : x / 0.15;
    }

    deckA.crossfadeGain.gain.setTargetAtTime(clamp(gainA, 0, 1), now, 0.01);
    deckB.crossfadeGain.gain.setTargetAtTime(clamp(gainB, 0, 1), now, 0.01);

    // State-leak fix: always restore deck filterPos when not in 'filter' mode
    if (this.crossfaderMode === 'filter') {
      const sweepA = x > 0.55 ? (x - 0.55) / 0.45 : 0;
      const sweepB = x < 0.45 ? -((0.45 - x) / 0.45) : 0;
      deckA.dsp?.setFilter(sweepA > 0 ? sweepA * 0.85 : deckA.filterPos);
      deckB.dsp?.setFilter(sweepB < 0 ? sweepB * 0.85 : deckB.filterPos);
    } else {
      deckA.dsp?.setFilter(deckA.filterPos);
      deckB.dsp?.setFilter(deckB.filterPos);
    }

    // State-leak fix: always restore deck fxX/fxY/fxWet when not in 'echo' mode
    if (this.crossfaderMode === 'echo') {
      const wetA = x > 0.55 ? ((x - 0.55) / 0.45) * 0.75 : deckA.fxWet;
      const wetB = x < 0.45 ? ((0.45 - x) / 0.45) * 0.75 : deckB.fxWet;
      deckA.dsp?.setFX(x > 0.55 ? 0.45 : deckA.fxX, x > 0.55 ? 0.65 : deckA.fxY, wetA);
      deckB.dsp?.setFX(x < 0.45 ? 0.45 : deckB.fxX, x < 0.45 ? 0.65 : deckB.fxY, wetB);
    } else {
      deckA.dsp?.setFX(deckA.fxX, deckA.fxY, deckA.fxWet);
      deckB.dsp?.setFX(deckB.fxX, deckB.fxY, deckB.fxWet);
    }
  }

  setMasterGain(val) {
    this.masterGainValue = clamp(val, 0, 1.5);
    if (this.masterGainNode && this.ctx) {
      this.masterGainNode.gain.setTargetAtTime(this.masterGainValue, this.ctx.currentTime, 0.015);
    }
  }

  setMonitorMuted(muted) {
    this.monitorMuted = Boolean(muted);
    this.#applyMonitorGain();
  }

  setMonitorOverride(allowLocal) {
    this.monitorOverride = Boolean(allowLocal);
    this.#applyMonitorGain();
  }

  #applyMonitorGain() {
    if (this.monitorGain && this.ctx) {
      const effectiveMuted = this.monitorMuted && !this.monitorOverride;
      this.monitorGain.gain.setTargetAtTime(effectiveMuted ? 0 : 1, this.ctx.currentTime, 0.015);
    }
  }

  setCueVolume(val) {
    if (this.pflCueBus && this.ctx) {
      this.pflCueBus.gain.setTargetAtTime(clamp(val, 0, 1.5), this.ctx.currentTime, 0.015);
    }
  }

  getDeckMeterLevel(deckId) {
    return this.#getDeck(deckId).dsp?.getMeterLevel() ?? 0;
  }

  getMasterMeterLevel() {
    if (!this.masterAnalyser || !this.masterMeterBuf) return 0;
    this.masterAnalyser.getFloatTimeDomainData(this.masterMeterBuf);
    let peak = 0;
    for (let i = 0; i < this.masterMeterBuf.length; i += 1) {
      const a = Math.abs(this.masterMeterBuf[i]);
      if (a > peak) peak = a;
    }
    return clamp(peak, 0, 1);
  }

  getZoomedPeaks(deckId) {
    const deck = this.#getDeck(deckId);
    if (deck.zoomedPeaks) return deck.zoomedPeaks;
    return deck.persistedPeaks;
  }

  // --- Web Worker TrackSense Analysis ---
  #ensureAnalyzerWorker() {
    if (this.analyzerWorker || typeof Worker === 'undefined') return this.analyzerWorker;
    const url = resolveVersionedUrl('./workers/audio-analyzer.js');
    this.analyzerWorker = new Worker(url);
    this.analyzerWorker.onmessage = (event) => {
      const data = event.data;
      if (!data || data.error) return;
      for (const id of VALID_DECKS) {
        const deck = this.decks[id];
        if (deck.track && deck.track.id === data.trackId) {
          if (Number.isFinite(data.bpm)) deck.bpm = data.bpm;
          if (Number.isFinite(data.beat_offset_ms)) deck.beatOffsetMs = data.beat_offset_ms;
          if (data.key_camelot) deck.keyCamelot = data.key_camelot;
          if (Number.isFinite(data.lufs_integrated)) deck.lufsIntegrated = data.lufs_integrated;
          if (Number.isFinite(data.replay_gain_db)) {
            deck.replayGainDb = data.replay_gain_db;
            this.#applyDeckTrim(deck);
          }
          if (Number.isFinite(data.mix_in_ms)) deck.mixInMs = data.mix_in_ms;
          if (Number.isFinite(data.mix_out_ms)) deck.mixOutMs = data.mix_out_ms;
          if (data.peaks instanceof Uint8Array) deck.persistedPeaks = data.peaks;
          this.#emitState(deck.id);
        }
      }
      if (typeof this.onAnalysisComplete === 'function') {
        this.onAnalysisComplete(data);
      }
    };
    return this.analyzerWorker;
  }

  #dispatchWorkerAnalysis(trackId, audioBuffer) {
    const worker = this.#ensureAnalyzerWorker();
    if (!worker) return;

    const len = audioBuffer.length;
    const mono = new Float32Array(len);
    const ch0 = audioBuffer.getChannelData(0);
    if (audioBuffer.numberOfChannels > 1) {
      const ch1 = audioBuffer.getChannelData(1);
      for (let i = 0; i < len; i += 1) {
        mono[i] = 0.5 * (ch0[i] + ch1[i]);
      }
    } else {
      mono.set(ch0);
    }

    worker.postMessage(
      {
        trackId,
        sampleRate: audioBuffer.sampleRate,
        durationSec: audioBuffer.duration,
        samples: mono,
      },
      [mono.buffer],
    );
  }

  // --- Path B Live Mix Relay ---
  async startRelay(sessionId) {
    if (!sessionId) throw new Error('Relay sessionId required');
    await this.resume();

    if (!this.workletLoaded) {
      if (!this.ctx.audioWorklet) {
        throw new Error('AudioWorklet is not supported in this browser');
      }
      const workletUrl = resolveVersionedUrl('./worklets/pcm-uplink-processor.js');
      await this.ctx.audioWorklet.addModule(workletUrl);
      this.workletNode = new AudioWorkletNode(this.ctx, 'pcm-uplink-processor', {
        numberOfInputs: 1,
        numberOfOutputs: 1,
        channelCount: 2,
        channelCountMode: 'explicit',
      });
      this.masterAnalyser.connect(this.workletNode);
      this.workletNode.connect(this.silentSink);

      this.workletNode.port.onmessage = (event) => {
        const msg = event.data;
        if (!msg || !msg.pcm || !this.relayActive || !this.relaySid) return;
        if (this.relayInFlight) return;
        this.#postRelayChunk(msg.pcm, msg.sampleRate, msg.frames);
      };
      this.workletLoaded = true;
    }

    this.relaySid = String(sessionId);
    this.relaySeq = 0;
    this.relayInFlight = false;
    this.relaySampleRate = this.ctx?.sampleRate || 48000;
    this.relayConsecutiveErrors = 0;
    this.lastRelayErrToastAt = 0;
    this.relayActive = true;
    this.workletNode.port.postMessage({ type: 'active', value: true });
  }

  getRelayHealth() {
    return {
      active: Boolean(this.relayActive && this.relaySid),
      sessionId: this.relaySid,
      seq: this.relaySeq,
      sampleRate: this.relaySampleRate,
      consecutiveErrors: this.relayConsecutiveErrors,
    };
  }

  #emitRelayErrorThrottled(err) {
    const now = Date.now();
    if (now - this.lastRelayErrToastAt < 5000) return;
    this.lastRelayErrToastAt = now;
    if (typeof this.onRelayError === 'function') {
      this.onRelayError(err);
    }
  }

  async #postRelayChunk(pcmBuffer, sampleRate, frames) {
    const sid = this.relaySid;
    if (!sid || !this.relayActive) return;
    this.relayInFlight = true;
    this.relaySampleRate = sampleRate || this.relaySampleRate || 48000;
    const seq = this.relaySeq;
    this.relaySeq += 1;

    try {
      const res = await fetch(`${this.apiBase}api/relay/${encodeURIComponent(sid)}/chunk`, {
        method: 'POST',
        credentials: 'same-origin',
        headers: {
          'Content-Type': 'application/octet-stream',
          'X-Relay-Seq': String(seq),
          'X-Relay-Sample-Rate': String(sampleRate || 48000),
          'X-Relay-Frames': String(frames || 0),
        },
        body: pcmBuffer,
      });
      if (res.ok) {
        this.relayConsecutiveErrors = 0;
        return;
      }
      if (res.status === 404 || res.status === 409 || res.status === 410 || res.status === 403 || res.status === 401) {
        this.stopRelay();
        if (typeof this.onRelayError === 'function') {
          this.onRelayError(new Error(`Relay session closed (HTTP ${res.status})`));
        }
        return;
      }
      this.relayConsecutiveErrors += 1;
      if (this.relayConsecutiveErrors >= 8) {
        this.stopRelay();
        if (typeof this.onRelayError === 'function') {
          this.onRelayError(new Error(`Relay disconnected after HTTP ${res.status}`));
        }
      } else {
        this.#emitRelayErrorThrottled(new Error(`Relay chunk warning (HTTP ${res.status})`));
      }
    } catch (err) {
      this.relayConsecutiveErrors += 1;
      if (this.relayConsecutiveErrors >= 8) {
        this.stopRelay();
        if (typeof this.onRelayError === 'function') {
          this.onRelayError(new Error('Relay connection lost'));
        }
      } else {
        this.#emitRelayErrorThrottled(err);
      }
    } finally {
      this.relayInFlight = false;
    }
  }

  stopRelay() {
    this.relayActive = false;
    this.relaySid = null;
    this.relayInFlight = false;
    if (this.workletNode) {
      try {
        this.workletNode.port.postMessage({ type: 'active', value: false });
      } catch {
        // ignore
      }
    }
  }

  panicMute() {
    if (this.masterGainNode && this.ctx) {
      this.masterGainNode.gain.setTargetAtTime(0, this.ctx.currentTime, 0.01);
    }
    this.masterGainValue = 0;
    this.pause('A');
    this.pause('B');
    this.stopRelay();
  }

  async suspend() {
    this.pause('A');
    this.pause('B');
    this.stopRelay();
    if (this.ctx && this.ctx.state === 'running') {
      try {
        await this.ctx.suspend();
      } catch {
        // ignore
      }
    }
  }

  async destroy() {
    if (this.destroyed) return;
    this.destroyed = true;
    this.stopRelay();
    this.ejectDeck('A');
    this.ejectDeck('B');

    for (const id of VALID_DECKS) {
      const deck = this.decks[id];
      deck.dsp?.disconnect();
      try {
        deck.crossfadeGain?.disconnect();
        deck.mediaElementSource?.disconnect();
      } catch {
        // ignore
      }
      deck.dsp = null;
      deck.crossfadeGain = null;
      deck.mediaElementSource = null;
      deck.audioEl = null;
    }

    this.sampler?.disconnect();
    this.sampler = null;

    if (this.workletNode) {
      try {
        this.workletNode.port.onmessage = null;
        this.workletNode.disconnect();
      } catch {
        // ignore
      }
      this.workletNode = null;
    }

    if (this.analyzerWorker) {
      this.analyzerWorker.terminate();
      this.analyzerWorker = null;
    }

    if (this.ctx) {
      try {
        await this.ctx.close();
      } catch {
        // ignore
      }
      this.ctx = null;
    }
  }
}
