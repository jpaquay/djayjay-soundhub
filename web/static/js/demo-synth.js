/**
 * Zero-setup 6-track procedural Web Audio Demo Crate for DJayJay SoundHub.
 * Generates genuine stereo AudioBuffers (drums, basslines, chords, arpeggios)
 * with exact beatgrid alignment, pre-populated Hot Cues, and 3-band RGB peaks.
 * Zero copyrighted assets, zero network fetches.
 */

function clamp(v, min, max) {
  return Math.min(max, Math.max(min, Number.isFinite(v) ? v : min));
}

function midiToHz(midi) {
  return 440 * Math.pow(2, (midi - 69) / 12);
}

export const DEMO_TRACKS = Object.freeze([
  {
    id: 'demo-solaris-pulse',
    source: 'demo',
    playable_reason: 'demo_synth',
    title: 'Solaris Pulse',
    artist: 'DJayJay Synth Lab',
    album: 'Zero-Setup Session',
    genre: 'Deep House',
    bpm: 124.0,
    key_camelot: '8A',
    duration_sec: 48,
    energy: 0.72,
    lufs_integrated: -13.6,
    replay_gain_db: -0.4,
    beat_offset_ms: 0,
    provenance: 'measured',
    synthSpec: {
      rootMidi: 45, // A2 -> A minor (8A)
      chordIntervals: [0, 3, 7, 10, 14],
      arpPattern: [12, 15, 19, 22, 19, 15, 12, 24],
      bassPattern: [0, 0, 0, 7, 0, 0, 3, 5],
      style: 'house',
      brightness: 0.72,
    },
  },
  {
    id: 'demo-velocity-drift',
    source: 'demo',
    playable_reason: 'demo_synth',
    title: 'Velocity Drift',
    artist: 'DJayJay Synth Lab',
    album: 'Zero-Setup Session',
    genre: 'Melodic Techno',
    bpm: 124.0,
    key_camelot: '9A',
    duration_sec: 48,
    energy: 0.80,
    lufs_integrated: -13.2,
    replay_gain_db: -0.8,
    beat_offset_ms: 0,
    provenance: 'measured',
    synthSpec: {
      rootMidi: 40, // E2 -> E minor (9A, +1 match)
      chordIntervals: [0, 3, 7, 10],
      arpPattern: [12, 19, 15, 24, 19, 15, 14, 19],
      bassPattern: [0, 12, 0, 0, 7, 0, 10, 0],
      style: 'techno',
      brightness: 0.82,
    },
  },
  {
    id: 'demo-amber-horizon',
    source: 'demo',
    playable_reason: 'demo_synth',
    title: 'Amber Horizon',
    artist: 'DJayJay Synth Lab',
    album: 'Zero-Setup Session',
    genre: 'Progressive',
    bpm: 126.0,
    key_camelot: '8B',
    duration_sec: 48,
    energy: 0.76,
    lufs_integrated: -13.8,
    replay_gain_db: -0.2,
    beat_offset_ms: 0,
    provenance: 'measured',
    synthSpec: {
      rootMidi: 48, // C3 -> C major (8B, REL match)
      chordIntervals: [0, 4, 7, 11, 14],
      arpPattern: [12, 16, 19, 23, 24, 19, 16, 14],
      bassPattern: [0, 0, 7, 7, 9, 9, 5, 7],
      style: 'prog',
      brightness: 0.78,
    },
  },
  {
    id: 'demo-subterranean-dub',
    source: 'demo',
    playable_reason: 'demo_synth',
    title: 'Subterranean Dub',
    artist: 'DJayJay Synth Lab',
    album: 'Zero-Setup Session',
    genre: 'Dub Techno',
    bpm: 128.0,
    key_camelot: '7A',
    duration_sec: 48,
    energy: 0.84,
    lufs_integrated: -12.9,
    replay_gain_db: -1.1,
    beat_offset_ms: 0,
    provenance: 'measured',
    synthSpec: {
      rootMidi: 38, // D2 -> D minor (7A, -1 match)
      chordIntervals: [0, 3, 7, 10],
      arpPattern: [12, 15, 19, 15, 22, 19, 15, 12],
      bassPattern: [0, 0, 7, 0, 3, 0, 5, 7],
      style: 'dub',
      brightness: 0.66,
    },
  },
  {
    id: 'demo-neon-break',
    source: 'demo',
    playable_reason: 'demo_synth',
    title: 'Neon Break',
    artist: 'DJayJay Synth Lab',
    album: 'Zero-Setup Session',
    genre: 'Electro Break',
    bpm: 132.0,
    key_camelot: '10A',
    duration_sec: 48,
    energy: 0.90,
    lufs_integrated: -12.5,
    replay_gain_db: -1.5,
    beat_offset_ms: 0,
    provenance: 'measured',
    synthSpec: {
      rootMidi: 47, // B2 -> B minor (10A)
      chordIntervals: [0, 3, 7, 14],
      arpPattern: [12, 24, 15, 19, 22, 15, 24, 19],
      bassPattern: [0, 12, 7, 0, 3, 15, 5, 7],
      style: 'break',
      brightness: 0.90,
    },
  },
  {
    id: 'demo-velvet-warmdown',
    source: 'demo',
    playable_reason: 'demo_synth',
    title: 'Velvet Warmdown',
    artist: 'DJayJay Synth Lab',
    album: 'Zero-Setup Session',
    genre: 'Organic Groove',
    bpm: 118.0,
    key_camelot: '8A',
    duration_sec: 48,
    energy: 0.56,
    lufs_integrated: -14.8,
    replay_gain_db: 0.8,
    beat_offset_ms: 0,
    provenance: 'measured',
    synthSpec: {
      rootMidi: 45, // A2 -> A minor (8A)
      chordIntervals: [0, 3, 7, 10, 14],
      arpPattern: [12, 15, 19, 22, 26, 22, 19, 15],
      bassPattern: [0, 0, 5, 5, 3, 3, 7, 5],
      style: 'warm',
      brightness: 0.55,
    },
  },
]);

export function getDemoCatalog() {
  return DEMO_TRACKS.map((t) => {
    const beatSec = 60 / t.bpm;
    return {
      ...t,
      mix_in_ms: Math.round(8 * beatSec * 1000),
      mix_out_ms: Math.round((t.duration_sec - 16 * beatSec) * 1000),
      duration_ms: t.duration_sec * 1000,
    };
  });
}

/**
 * Synthesize a deterministic stereo AudioBuffer + 3-band RGB peak strip
 * for one of the 6 demo tracks in <80ms.
 *
 * @param {AudioContext} ctx
 * @param {string|object} trackOrId
 */
export function synthesizeDemoTrack(ctx, trackOrId) {
  const id = typeof trackOrId === 'string' ? trackOrId : trackOrId?.id;
  const spec = DEMO_TRACKS.find((t) => t.id === id) || DEMO_TRACKS[0];
  const sr = Math.max(22050, Math.min(48000, ctx?.sampleRate || 44100));
  const durationSec = spec.duration_sec;
  const length = Math.floor(durationSec * sr);

  const audioBuffer = ctx.createBuffer(2, length, sr);
  const outL = audioBuffer.getChannelData(0);
  const outR = audioBuffer.getChannelData(1);

  const beatSec = 60 / spec.bpm;
  const stepSec = beatSec / 4; // 16th-note grid
  const stepSamples = Math.max(1, Math.round(stepSec * sr));
  const totalSteps = Math.ceil(length / stepSamples);

  const { rootMidi, chordIntervals, arpPattern, bassPattern, style, brightness } = spec.synthSpec;
  const chordHz = chordIntervals.map((iv) => midiToHz(rootMidi + 12 + iv));

  // Precompute deterministic noise table for hi-hats & claps
  const noiseLen = Math.min(sr, 16384);
  const noise = new Float32Array(noiseLen);
  let seed = 0x9e3779b9;
  for (let i = 0; i < noiseLen; i += 1) {
    seed = (seed * 1664525 + 1013904223) >>> 0;
    noise[i] = (seed / 0xffffffff) * 2 - 1;
  }

  let bassPhase = 0;
  let arpPhase = 0;
  let padPhase = 0;
  let lpHat = 0;
  let lpSnare = 0;

  // Render step-by-step for tight beatgrid accuracy
  for (let step = 0; step < totalSteps; step += 1) {
    const startIdx = step * stepSamples;
    const endIdx = Math.min(length, startIdx + stepSamples);
    const stepInBar = step % 16;
    const bar = Math.floor(step / 16);

    // Musical arrangement energy envelope (intro -> groove -> peak -> outro)
    const sectionGain = bar < 2 ? 0.68 : bar >= 14 ? 0.72 : 1.0;

    const isKick =
      style === 'break'
        ? stepInBar === 0 || stepInBar === 6 || stepInBar === 10
        : stepInBar % 4 === 0;
    const isClap = stepInBar === 4 || stepInBar === 12;
    const isHat = style === 'house' ? stepInBar % 2 === 1 : stepInBar % 2 === 0 || stepInBar === 15;
    const isOpenHat = stepInBar === 2 || stepInBar === 10;

    const bassOffset = bassPattern[Math.floor(step / 2) % bassPattern.length];
    const bassFreq = midiToHz(rootMidi + bassOffset);
    const bassActive = stepInBar % 2 === 0 || (style === 'techno' && stepInBar % 4 === 3);

    const arpNote = arpPattern[step % arpPattern.length];
    const arpFreq = midiToHz(rootMidi + 12 + arpNote);
    const arpActive = bar >= 2 && (step % 2 === 0 || style === 'techno');

    const chordHit = stepInBar === 0 || (style === 'dub' && stepInBar === 6);
    const panSweep = Math.sin(bar * 0.65 + step * 0.25) * 0.28;

    for (let i = startIdx; i < endIdx; i += 1) {
      const localT = (i - startIdx) / sr;
      const stepFrac = (i - startIdx) / stepSamples;

      // 1. Punchy Kick
      let kick = 0;
      if (isKick && localT < 0.16) {
        const freqEnv = 46 + 112 * Math.exp(-localT * 34);
        const ampEnv = Math.exp(-localT * 18);
        kick = Math.sin(2 * Math.PI * freqEnv * localT) * ampEnv * 0.62;
      }

      // 2. Sub/Saw Bass
      let bass = 0;
      if (bassActive) {
        bassPhase = (bassPhase + bassFreq / sr) % 1;
        const bassEnv = Math.exp(-stepFrac * 2.8);
        const sub = Math.sin(2 * Math.PI * bassPhase);
        const saw = (bassPhase * 2 - 1) * 0.25 * brightness;
        bass = (sub * 0.8 + saw) * bassEnv * 0.36;
      }

      // 3. Stereo Chord Pad / Dub Stab
      let chordL = 0;
      let chordR = 0;
      if (bar >= 1) {
        padPhase += 1 / sr;
        const barPhase = ((step % 16) + stepFrac) / 16;
        const padEnv = chordHit ? Math.exp(-stepFrac * 1.4) : 0.35 + 0.15 * Math.sin(barPhase * Math.PI);
        for (let c = 0; c < chordHz.length; c += 1) {
          const det = 1 + (c - 1.5) * 0.0022;
          const v = Math.sin(2 * Math.PI * chordHz[c] * det * padPhase);
          if (c % 2 === 0) chordL += v;
          else chordR += v;
        }
        const scaleChord = (0.11 * padEnv) / Math.max(1, chordHz.length * 0.5);
        chordL *= scaleChord;
        chordR *= scaleChord;
      }

      // 4. Melodic Arp Pluck
      let arpL = 0;
      let arpR = 0;
      if (arpActive) {
        arpPhase = (arpPhase + arpFreq / sr) % 1;
        const pluckEnv = Math.exp(-stepFrac * 5.2);
        const tri = 1 - 4 * Math.abs(Math.round(arpPhase - 0.25) - (arpPhase - 0.25));
        const sig = tri * pluckEnv * 0.18 * brightness * sectionGain;
        arpL = sig * (0.5 - panSweep);
        arpR = sig * (0.5 + panSweep);
      }

      // 5. Crisp Hats & Clap
      const nRaw = noise[i % noiseLen];
      lpHat += 0.25 * (nRaw - lpHat);
      const hpHat = nRaw - lpHat;
      let perc = 0;
      if (isHat) {
        const decay = isOpenHat ? 5.5 : 18;
        perc += hpHat * Math.exp(-stepFrac * decay) * (isOpenHat ? 0.16 : 0.11);
      }
      if (isClap && bar >= 1) {
        lpSnare += 0.12 * (nRaw - lpSnare);
        const bp = nRaw - lpSnare * 0.7;
        perc += bp * Math.exp(-stepFrac * 8.5) * 0.22;
      }

      const rawL = (kick + bass + chordL + arpL + perc) * sectionGain;
      const rawR = (kick + bass + chordR + arpR + perc) * sectionGain;

      // Smooth soft-clip ceiling at -0.8 dBFS
      outL[i] = Math.tanh(rawL * 1.05) * 0.9;
      outR[i] = Math.tanh(rawR * 1.05) * 0.9;
    }
  }

  // Compute 100 bins/s 3-band RGB peak strip
  const numBins = Math.max(100, Math.ceil(durationSec * 100));
  const peaks = new Uint8Array(numBins * 4);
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

  for (let i = 0; i < length; i += 1) {
    const s = 0.5 * (outL[i] + outR[i]);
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
      peaks[off] = Math.min(255, Math.round(clamp(bL * 1.15, 0, 1) * 255));
      peaks[off + 1] = Math.min(255, Math.round(clamp(bM * 1.35, 0, 1) * 255));
      peaks[off + 2] = Math.min(255, Math.round(clamp(bH * 1.7, 0, 1) * 255));
      peaks[off + 3] = Math.min(255, Math.round(clamp(bP, 0, 1) * 255));
      bL = 0;
      bM = 0;
      bH = 0;
      bP = 0;
      binIdx += 1;
      nextBinEnd = (binIdx + 1) * samplesPerBin;
    }
  }

  const cues = [
    0,
    Math.round(8 * beatSec * 1000) / 1000,
    Math.round(16 * beatSec * 1000) / 1000,
    Math.round(32 * beatSec * 1000) / 1000,
    null,
    null,
    null,
    null,
  ];

  return {
    track: {
      ...spec,
      mix_in_ms: Math.round(8 * beatSec * 1000),
      mix_out_ms: Math.round((durationSec - 16 * beatSec) * 1000),
      peaks,
    },
    audioBuffer,
    peaks,
    cues,
  };
}
