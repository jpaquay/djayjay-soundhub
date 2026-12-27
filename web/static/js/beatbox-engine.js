/**
 * Beatbox Studio & Live Looper Engine (pure Web Audio API + AudioWorklet + IndexedDB).
 * Zero MediaRecorder usage. Routes cleanly into AudioEngine.masterSum.
 */

const DB_NAME = 'djayjay-beatbox-v1';
const DB_VERSION = 1;
const STORE_PADS = 'pads';
const MAX_MIC_SECONDS = 6;
const NUM_BANKS = 2;
const PADS_PER_BANK = 8;
const NUM_STEPS = 16;

const DEFAULT_BANK_DEFS = [
  // Bank A (0..7) -> classic synth kit
  [
    { name: 'Kick', synthId: 'kick' },
    { name: 'Clap', synthId: 'clap' },
    { name: 'Hi-Hat', synthId: 'hihat' },
    { name: 'Snare', synthId: 'snare' },
    { name: 'Rim', synthId: 'rim' },
    { name: 'Sub', synthId: 'sub' },
    { name: 'Stab', synthId: 'stab' },
    { name: 'Riser', synthId: 'riser' },
  ],
  // Bank B (8..15) -> custom / mic / deck grab ready
  [
    { name: 'Vox 1', synthId: 'clap' },
    { name: 'Vox 2', synthId: 'rim' },
    { name: 'Deck A', synthId: 'stab' },
    { name: 'Deck B', synthId: 'sub' },
    { name: 'Perc 1', synthId: 'hihat' },
    { name: 'Perc 2', synthId: 'snare' },
    { name: 'Bass', synthId: 'kick' },
    { name: 'Drop FX', synthId: 'riser' },
  ],
];

const PRESET_PATTERNS = {
  house: [
    [1, 0, 0, 0, 1, 0, 0, 0, 1, 0, 0, 0, 1, 0, 0, 0], // Kick
    [0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0], // Clap
    [0, 0, 1, 0, 0, 0, 1, 0, 0, 0, 1, 0, 0, 0, 1, 1], // Hi-Hat
    [0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0], // Snare
    [0, 0, 0, 1, 0, 0, 0, 0, 0, 1, 0, 0, 0, 0, 1, 0], // Rim
    [1, 0, 0, 0, 0, 0, 1, 0, 1, 0, 0, 0, 0, 0, 0, 0], // Sub
    [0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 0, 0], // Stab
    [0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0], // Riser
  ],
  hiphop: [
    [1, 0, 0, 0, 0, 0, 0, 1, 1, 0, 1, 0, 0, 0, 0, 0],
    [0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0],
    [1, 0, 1, 0, 1, 0, 1, 0, 1, 0, 1, 0, 1, 1, 1, 0],
    [0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 1, 0, 0, 1],
    [0, 0, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0],
    [1, 0, 0, 0, 0, 0, 0, 1, 1, 0, 0, 0, 0, 0, 0, 0],
    [0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0],
    [0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0],
  ],
  electro: [
    [1, 0, 0, 1, 0, 0, 1, 0, 0, 0, 1, 0, 0, 0, 0, 0],
    [0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 1, 0, 1, 0],
    [1, 1, 0, 1, 1, 0, 1, 1, 1, 0, 1, 1, 0, 1, 1, 0],
    [0, 0, 0, 0, 1, 0, 0, 1, 0, 0, 0, 0, 1, 0, 0, 0],
    [0, 0, 1, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 1],
    [1, 0, 0, 0, 0, 0, 1, 0, 0, 0, 1, 0, 0, 0, 0, 0],
    [0, 0, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 1, 0],
    [0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0],
  ],
};

function clamp(v, min, max) {
  return Math.min(max, Math.max(min, Number.isFinite(v) ? v : min));
}

function openBeatboxDB() {
  if (typeof indexedDB === 'undefined') return Promise.resolve(null);
  return new Promise((resolve) => {
    const req = indexedDB.open(DB_NAME, DB_VERSION);
    req.onupgradeneeded = () => {
      const db = req.result;
      if (!db.objectStoreNames.contains(STORE_PADS)) {
        db.createObjectStore(STORE_PADS, { keyPath: 'slot' });
      }
    };
    req.onsuccess = () => resolve(req.result);
    req.onerror = () => resolve(null);
  });
}

function computeBufferPeaks(audioBuffer, numBars = 24) {
  const ch0 = audioBuffer.getChannelData(0);
  const step = Math.max(1, Math.floor(ch0.length / numBars));
  const out = new Array(numBars).fill(0);
  for (let b = 0; b < numBars; b += 1) {
    const start = b * step;
    const end = Math.min(ch0.length, start + step);
    let pk = 0;
    for (let i = start; i < end; i += 1) {
      const a = Math.abs(ch0[i]);
      if (a > pk) pk = a;
    }
    out[b] = clamp(pk, 0, 1);
  }
  return out;
}

function encodeBufferToInt16(audioBuffer) {
  const ch0 = audioBuffer.getChannelData(0);
  const ch1 = audioBuffer.numberOfChannels > 1 ? audioBuffer.getChannelData(1) : null;
  const mono = new Int16Array(ch0.length);
  for (let i = 0; i < ch0.length; i += 1) {
    const s = ch1 ? 0.5 * (ch0[i] + ch1[i]) : ch0[i];
    const cl = clamp(s, -1, 1);
    mono[i] = cl < 0 ? Math.round(cl * 32768) : Math.round(cl * 32767);
  }
  return { pcm: mono, sampleRate: audioBuffer.sampleRate };
}

function decodeInt16ToBuffer(ctx, pcm, sampleRate) {
  const sr = clamp(Number(sampleRate) || 44100, 16000, 96000);
  const buf = ctx.createBuffer(1, pcm.length, sr);
  const out = buf.getChannelData(0);
  for (let i = 0; i < pcm.length; i += 1) {
    out[i] = pcm[i] < 0 ? pcm[i] / 32768 : pcm[i] / 32767;
  }
  return buf;
}

export class BeatboxEngine {
  constructor(audioEngine) {
    this.audioEngine = audioEngine;
    this.bank = 0;
    this.selectedSlot = 0;
    this.bpm = 124;
    this.swing = 0;
    this.syncToDeck = true;
    this.isPlaying = false;
    this.currentStep = 0;
    this.nextNoteTime = 0;
    this.schedulerTimer = null;

    this.pads = [];
    for (let b = 0; b < NUM_BANKS; b += 1) {
      for (let i = 0; i < PADS_PER_BANK; i += 1) {
        const def = DEFAULT_BANK_DEFS[b][i];
        this.pads.push({
          slot: b * PADS_PER_BANK + i,
          name: def.name,
          synthId: def.synthId,
          sourceType: 'synth', // 'synth' | 'mic' | 'deck' | 'crate'
          buffer: null,
          peaks: [],
          gain: 0.9,
          pitchSemitones: 0,
          loop: false,
          activeSource: null,
        });
      }
    }

    // 8 sequencer lanes per bank (maps to current bank's 8 pads)
    this.pattern = PRESET_PATTERNS.house.map((row) => row.slice());
    this.presetName = 'house';

    this.micStream = null;
    this.micSource = null;
    this.micWorklet = null;
    this.micWorkletLoaded = false;
    this.micRecordingSlot = -1;
    this.micChunks = [];
    this.micSampleRate = 48000;
    this.micFrameCount = 0;

    this.listeners = new Set();
    this.hydrated = false;
  }

  subscribe(fn) {
    this.listeners.add(fn);
    return () => this.listeners.delete(fn);
  }

  #emit(detail = {}) {
    for (const fn of this.listeners) {
      try {
        fn(detail);
      } catch {
        // ignore subscriber errors
      }
    }
  }

  async hydrateFromIndexedDB() {
    if (this.hydrated) return;
    this.hydrated = true;
    const db = await openBeatboxDB();
    if (!db) return;

    const rows = await new Promise((resolve) => {
      try {
        const tx = db.transaction(STORE_PADS, 'readonly');
        const req = tx.objectStore(STORE_PADS).getAll();
        req.onsuccess = () => resolve(Array.isArray(req.result) ? req.result : []);
        req.onerror = () => resolve([]);
      } catch {
        resolve([]);
      }
    });
    if (!rows.length) return;

    const ctx = this.audioEngine.ensureContext();
    for (const row of rows) {
      const slot = Number(row?.slot);
      if (!Number.isInteger(slot) || slot < 0 || slot >= this.pads.length) continue;
      const pad = this.pads[slot];
      pad.name = row.name || pad.name;
      pad.sourceType = row.sourceType || 'synth';
      pad.gain = Number.isFinite(row.gain) ? clamp(row.gain, 0, 1.5) : pad.gain;
      pad.pitchSemitones = Number.isFinite(row.pitchSemitones) ? clamp(row.pitchSemitones, -12, 12) : 0;
      pad.loop = Boolean(row.loop);
      if (row.pcm instanceof Int16Array && row.pcm.length > 0) {
        pad.buffer = decodeInt16ToBuffer(ctx, row.pcm, row.sampleRate);
        pad.peaks = computeBufferPeaks(pad.buffer);
      } else if (row.pcm && row.pcm.buffer) {
        const arr = new Int16Array(row.pcm.buffer);
        pad.buffer = decodeInt16ToBuffer(ctx, arr, row.sampleRate);
        pad.peaks = computeBufferPeaks(pad.buffer);
      }
    }
    this.#emit({ type: 'hydrated' });
  }

  async #savePadToIndexedDB(pad) {
    const db = await openBeatboxDB();
    if (!db) return;
    const payload = {
      slot: pad.slot,
      name: pad.name,
      sourceType: pad.sourceType,
      gain: pad.gain,
      pitchSemitones: pad.pitchSemitones,
      loop: pad.loop,
      sampleRate: pad.buffer ? pad.buffer.sampleRate : 0,
      pcm: pad.buffer ? encodeBufferToInt16(pad.buffer).pcm : null,
      updatedAt: Date.now(),
    };
    await new Promise((resolve) => {
      try {
        const tx = db.transaction(STORE_PADS, 'readwrite');
        tx.objectStore(STORE_PADS).put(payload);
        tx.oncomplete = () => resolve();
        tx.onerror = () => resolve();
      } catch {
        resolve();
      }
    });
  }

  getBankPads() {
    const start = this.bank * PADS_PER_BANK;
    return this.pads.slice(start, start + PADS_PER_BANK);
  }

  setBank(bankIdx) {
    const next = bankIdx === 1 ? 1 : 0;
    if (this.bank === next) return;
    this.bank = next;
    this.selectedSlot = next * PADS_PER_BANK;
    this.#emit({ type: 'bank' });
  }

  selectPad(slot) {
    const idx = clamp(Math.floor(slot), 0, this.pads.length - 1);
    this.selectedSlot = idx;
    this.bank = Math.floor(idx / PADS_PER_BANK);
    this.#emit({ type: 'select', slot: idx });
  }

  getSelectedPad() {
    return this.pads[this.selectedSlot] || this.pads[0];
  }

  setPadParams(slot, patch = {}) {
    const pad = this.pads[slot];
    if (!pad) return;
    if (typeof patch.gain === 'number') pad.gain = clamp(patch.gain, 0, 1.5);
    if (typeof patch.pitchSemitones === 'number') pad.pitchSemitones = clamp(patch.pitchSemitones, -12, 12);
    if (typeof patch.loop === 'boolean') pad.loop = patch.loop;
    if (typeof patch.name === 'string' && patch.name.trim()) pad.name = patch.name.trim().slice(0, 24);
    this.#savePadToIndexedDB(pad);
    this.#emit({ type: 'pad', slot });
  }

  async resetPad(slot) {
    const pad = this.pads[slot];
    if (!pad) return;
    this.stopPadLoop(slot);
    const b = Math.floor(slot / PADS_PER_BANK);
    const idx = slot % PADS_PER_BANK;
    const def = DEFAULT_BANK_DEFS[b][idx];
    pad.name = def.name;
    pad.synthId = def.synthId;
    pad.sourceType = 'synth';
    pad.buffer = null;
    pad.peaks = [];
    pad.gain = 0.9;
    pad.pitchSemitones = 0;
    pad.loop = false;
    await this.#savePadToIndexedDB(pad);
    this.#emit({ type: 'pad', slot });
  }

  stopPadLoop(slot) {
    const pad = this.pads[slot];
    if (pad?.activeSource) {
      try {
        pad.activeSource.stop();
        pad.activeSource.disconnect();
      } catch {
        // ignore
      }
      pad.activeSource = null;
    }
  }

  async trigger(slot, velocity = 0.9, atTime = null) {
    const pad = this.pads[slot];
    if (!pad) return false;
    const ctx = await this.audioEngine.resume();
    const when = atTime ?? ctx.currentTime;

    if (pad.buffer && pad.sourceType !== 'synth') {
      if (pad.loop && pad.activeSource && atTime === null) {
        this.stopPadLoop(slot);
        this.#emit({ type: 'hit', slot });
        return true;
      }
      if (pad.loop && pad.activeSource) {
        this.stopPadLoop(slot);
      }

      const src = ctx.createBufferSource();
      src.buffer = pad.buffer;
      src.playbackRate.setValueAtTime(Math.pow(2, (pad.pitchSemitones || 0) / 12), when);
      src.loop = Boolean(pad.loop && atTime === null);

      const g = ctx.createGain();
      g.gain.setValueAtTime(clamp(pad.gain * velocity, 0.01, 1.5), when);

      src.connect(g);
      g.connect(this.audioEngine.masterSum || ctx.destination);
      src.onended = () => {
        if (pad.activeSource === src) pad.activeSource = null;
        try {
          src.disconnect();
          g.disconnect();
        } catch {
          // ignore
        }
      };
      if (pad.loop && atTime === null) {
        pad.activeSource = src;
      }
      src.start(when);
      this.#emit({ type: 'hit', slot });
      return true;
    }

    // Fallback to built-in Sampler synth
    const sampler = this.audioEngine.getSampler();
    sampler.trigger(pad.synthId, clamp(pad.gain * velocity, 0.01, 1.5));
    this.#emit({ type: 'hit', slot });
    return true;
  }

  // --- Hold-to-Record Mic via AudioWorklet (Zero MediaRecorder) ---
  async startMicRecord(slot) {
    if (this.micRecordingSlot >= 0) {
      await this.stopMicRecord();
    }
    if (!navigator.mediaDevices?.getUserMedia) {
      throw new Error('Microphone capture is not supported in this browser.');
    }

    const ctx = await this.audioEngine.resume();
    if (!ctx.audioWorklet) {
      throw new Error('AudioWorklet is required for mic capture.');
    }

    const stream = await navigator.mediaDevices.getUserMedia({
      audio: {
        echoCancellation: false,
        noiseSuppression: false,
        autoGainControl: false,
      },
      video: false,
    });

    if (!this.micWorkletLoaded) {
      const workletUrl = new URL('./worklets/mic-capture-processor.js', import.meta.url).href;
      await ctx.audioWorklet.addModule(workletUrl);
      this.micWorkletLoaded = true;
    }

    const src = ctx.createMediaStreamSource(stream);
    const node = new AudioWorkletNode(ctx, 'mic-capture-processor', {
      numberOfInputs: 1,
      numberOfOutputs: 1,
      channelCount: 1,
    });

    this.micStream = stream;
    this.micSource = src;
    this.micWorklet = node;
    this.micRecordingSlot = slot;
    this.micChunks = [];
    this.micFrameCount = 0;
    this.micSampleRate = ctx.sampleRate || 48000;
    const maxFrames = Math.floor(this.micSampleRate * MAX_MIC_SECONDS);

    node.port.onmessage = (ev) => {
      const msg = ev.data;
      if (!msg?.samples || this.micRecordingSlot < 0) return;
      this.micSampleRate = msg.sampleRate || this.micSampleRate;
      const arr = msg.samples instanceof Float32Array ? msg.samples : new Float32Array(msg.samples);
      if (this.micFrameCount + arr.length > maxFrames) {
        const keep = Math.max(0, maxFrames - this.micFrameCount);
        if (keep > 0) {
          this.micChunks.push(arr.subarray(0, keep));
          this.micFrameCount += keep;
        }
        this.stopMicRecord().catch(() => {});
        return;
      }
      this.micChunks.push(arr);
      this.micFrameCount += arr.length;
    };

    src.connect(node);
    // Connect to silentSink so AudioWorklet processes without speaker feedback screech
    if (this.audioEngine.silentSink) {
      node.connect(this.audioEngine.silentSink);
    }
    node.port.postMessage({ type: 'record', value: true });
    this.#emit({ type: 'mic-start', slot });
  }

  async stopMicRecord() {
    const slot = this.micRecordingSlot;
    if (slot < 0) return null;
    this.micRecordingSlot = -1;

    try {
      this.micWorklet?.port?.postMessage({ type: 'record', value: false });
    } catch {
      // ignore
    }
    await new Promise((r) => setTimeout(r, 40));

    try {
      this.micSource?.disconnect();
      this.micWorklet?.disconnect();
    } catch {
      // ignore
    }
    if (this.micStream) {
      for (const t of this.micStream.getTracks()) {
        try {
          t.stop();
        } catch {
          // ignore
        }
      }
    }

    const chunks = this.micChunks;
    const total = this.micFrameCount;
    const sr = this.micSampleRate || 48000;
    this.micStream = null;
    this.micSource = null;
    this.micWorklet = null;
    this.micChunks = [];
    this.micFrameCount = 0;

    if (total < Math.floor(sr * 0.05)) {
      this.#emit({ type: 'mic-stop', slot, saved: false });
      return null;
    }

    const merged = new Float32Array(total);
    let off = 0;
    for (const c of chunks) {
      merged.set(c, off);
      off += c.length;
    }

    // Trim leading/trailing silence (< 0.015) and normalize to 0.92
    let start = 0;
    while (start < merged.length && Math.abs(merged[start]) < 0.015) start += 1;
    let end = merged.length - 1;
    while (end > start && Math.abs(merged[end]) < 0.015) end -= 1;
    start = Math.max(0, start - Math.floor(sr * 0.01));
    end = Math.min(merged.length - 1, end + Math.floor(sr * 0.03));

    const trimmedLen = Math.max(1, end - start + 1);
    const trimmed = merged.subarray(start, end + 1);
    let peak = 0;
    for (let i = 0; i < trimmedLen; i += 1) {
      const a = Math.abs(trimmed[i]);
      if (a > peak) peak = a;
    }
    const normGain = peak > 0.002 ? 0.92 / peak : 1;

    const ctx = this.audioEngine.ensureContext();
    const buf = ctx.createBuffer(1, trimmedLen, sr);
    const out = buf.getChannelData(0);
    const fadeLen = Math.min(Math.floor(sr * 0.005), Math.floor(trimmedLen / 4));
    for (let i = 0; i < trimmedLen; i += 1) {
      let s = clamp(trimmed[i] * normGain, -1, 1);
      if (fadeLen > 0 && i < fadeLen) s *= i / fadeLen;
      if (fadeLen > 0 && i >= trimmedLen - fadeLen) s *= (trimmedLen - 1 - i) / fadeLen;
      out[i] = s;
    }

    const pad = this.pads[slot];
    if (pad) {
      pad.buffer = buf;
      pad.sourceType = 'mic';
      pad.name = `Mic ${(slot % PADS_PER_BANK) + 1}`;
      pad.peaks = computeBufferPeaks(buf);
      await this.#savePadToIndexedDB(pad);
    }
    this.#emit({ type: 'mic-stop', slot, saved: true });
    return pad;
  }

  async grabFromDeck(slot, deckId, beats = 4) {
    const slice = this.audioEngine.captureDeckSlice(deckId, beats);
    if (!slice || !slice.buffer) {
      throw new Error(`Load a decoded track on Deck ${deckId} first to grab a loop.`);
    }
    const pad = this.pads[slot];
    if (!pad) return null;
    pad.buffer = slice.buffer;
    pad.sourceType = 'deck';
    pad.name = slice.label || `Deck ${deckId}`;
    pad.peaks = computeBufferPeaks(slice.buffer);
    await this.#savePadToIndexedDB(pad);
    this.#emit({ type: 'pad', slot });
    return pad;
  }

  async loadAudioTrackToPad(slot, track) {
    if (!track) throw new Error('No track selected');
    const ctx = await this.audioEngine.resume();
    let buf = null;

    if (track.source === 'local_file' && track.file) {
      const ab = await track.file.arrayBuffer();
      buf = await ctx.decodeAudioData(ab);
    } else if (track.source === 'demo' || track.playable_reason === 'demo_synth') {
      const { synthesizeDemoTrack } = await import('./demo-synth.js');
      const synth = synthesizeDemoTrack(ctx, track);
      buf = synth.audioBuffer;
    } else {
      const url = track.stream_url || track.url || (track.id != null ? `./api/audio/${encodeURIComponent(track.id)}` : '');
      if (!url) throw new Error('Track has no streamable URL');
      const res = await fetch(url, { credentials: 'same-origin' });
      if (!res.ok) throw new Error(`HTTP ${res.status}`);
      const ab = await res.arrayBuffer();
      buf = await ctx.decodeAudioData(ab);
    }

    // Extract up to 8s starting from mix_in_ms or 0
    const maxSec = 8;
    const startSec = clamp((Number(track.mix_in_ms) || 0) / 1000, 0, Math.max(0, buf.duration - 0.5));
    const startSample = Math.floor(startSec * buf.sampleRate);
    const sliceLen = Math.min(buf.length - startSample, Math.floor(maxSec * buf.sampleRate));
    const sliceBuf = ctx.createBuffer(1, Math.max(1, sliceLen), buf.sampleRate);
    const ch0 = buf.getChannelData(0);
    const out = sliceBuf.getChannelData(0);
    for (let i = 0; i < sliceLen; i += 1) {
      out[i] = ch0[startSample + i];
    }

    const pad = this.pads[slot];
    if (pad) {
      pad.buffer = sliceBuf;
      pad.sourceType = 'crate';
      pad.name = String(track.title || 'Sample').slice(0, 18);
      pad.peaks = computeBufferPeaks(sliceBuf);
      await this.#savePadToIndexedDB(pad);
    }
    this.#emit({ type: 'pad', slot });
    return pad;
  }

  // --- 16-Step Web Audio Lookahead Sequencer ---
  toggleStep(laneIdx, stepIdx) {
    if (laneIdx < 0 || laneIdx >= PADS_PER_BANK || stepIdx < 0 || stepIdx >= NUM_STEPS) return;
    this.pattern[laneIdx][stepIdx] = this.pattern[laneIdx][stepIdx] ? 0 : 1;
    this.#emit({ type: 'pattern' });
  }

  applyPreset(name) {
    if (name === 'clear') {
      this.pattern = Array.from({ length: PADS_PER_BANK }, () => new Array(NUM_STEPS).fill(0));
      this.presetName = 'clear';
    } else if (PRESET_PATTERNS[name]) {
      this.pattern = PRESET_PATTERNS[name].map((row) => row.slice());
      this.presetName = name;
    }
    this.#emit({ type: 'pattern' });
  }

  setBpm(val) {
    this.bpm = clamp(Number(val) || 124, 60, 180);
    this.#emit({ type: 'transport' });
  }

  setSyncToDeck(enabled) {
    this.syncToDeck = Boolean(enabled);
    this.#emit({ type: 'transport' });
  }

  #effectiveBpm() {
    if (this.syncToDeck) {
      const a = this.audioEngine.getDeckState('A');
      const b = this.audioEngine.getDeckState('B');
      if (a.playing && a.effectiveBpm > 0) return a.effectiveBpm;
      if (b.playing && b.effectiveBpm > 0) return b.effectiveBpm;
    }
    return this.bpm;
  }

  async startSequencer() {
    if (this.isPlaying) return;
    const ctx = await this.audioEngine.resume();
    this.isPlaying = true;
    this.currentStep = 0;
    this.nextNoteTime = ctx.currentTime + 0.03;
    this.schedulerTimer = setInterval(() => this.#scheduleTick(), 25);
    this.#emit({ type: 'transport' });
  }

  stopSequencer() {
    this.isPlaying = false;
    if (this.schedulerTimer) {
      clearInterval(this.schedulerTimer);
      this.schedulerTimer = null;
    }
    this.#emit({ type: 'transport' });
  }

  toggleSequencer() {
    if (this.isPlaying) {
      this.stopSequencer();
    } else {
      return this.startSequencer();
    }
    return Promise.resolve();
  }

  #scheduleTick() {
    if (!this.isPlaying || !this.audioEngine.ctx) return;
    const ctx = this.audioEngine.ctx;
    const bpm = this.#effectiveBpm();
    const stepDur = (60 / Math.max(55, bpm)) / 4; // 16th note

    while (this.nextNoteTime < ctx.currentTime + 0.1) {
      const step = this.currentStep;
      const bankOffset = this.bank * PADS_PER_BANK;
      for (let lane = 0; lane < PADS_PER_BANK; lane += 1) {
        if (this.pattern[lane][step]) {
          this.trigger(bankOffset + lane, 0.88, this.nextNoteTime);
        }
      }
      this.#emit({ type: 'step', step });

      const swingDelay = step % 2 === 0 ? this.swing * stepDur * 0.5 : -this.swing * stepDur * 0.5;
      this.nextNoteTime += Math.max(0.04, stepDur + swingDelay);
      this.currentStep = (this.currentStep + 1) % NUM_STEPS;
    }
  }
}
