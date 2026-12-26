/**
 * Locally synthesized 8-pad Web Audio API one-shot DJ sampler (zero external packs).
 * Pads: kick, clap, hihat, riser, sub, rim, snare, stab.
 */

const PADS = Object.freeze([
  { index: 0, id: 'kick', label: 'Kick', category: 'drums', durationSec: 0.38 },
  { index: 1, id: 'clap', label: 'Clap', category: 'drums', durationSec: 0.24 },
  { index: 2, id: 'hihat', label: 'Hi-Hat', category: 'drums', durationSec: 0.08 },
  { index: 3, id: 'riser', label: 'Riser', category: 'fx', durationSec: 1.8 },
  { index: 4, id: 'sub', label: 'Sub', category: 'bass', durationSec: 0.58 },
  { index: 5, id: 'rim', label: 'Rim', category: 'drums', durationSec: 0.07 },
  { index: 6, id: 'snare', label: 'Snare', category: 'drums', durationSec: 0.22 },
  { index: 7, id: 'stab', label: 'Stab', category: 'synth', durationSec: 0.38 },
]);

function clamp(v, min, max) {
  return Math.min(max, Math.max(min, Number.isFinite(v) ? v : min));
}

function createNoiseBuffer(ctx, durationSec) {
  const length = Math.max(1, Math.floor(ctx.sampleRate * durationSec));
  const buf = ctx.createBuffer(1, length, ctx.sampleRate);
  const data = buf.getChannelData(0);
  for (let i = 0; i < length; i += 1) {
    data[i] = Math.random() * 2 - 1;
  }
  return buf;
}

export class Sampler {
  constructor(ctx, destination = null) {
    this.ctx = ctx;
    this.masterGain = ctx.createGain();
    this.masterGain.gain.value = 0.85;
    this.noiseBuffer = createNoiseBuffer(ctx, 2.0);
    if (destination) {
      this.masterGain.connect(destination);
    } else {
      this.masterGain.connect(ctx.destination);
    }
  }

  connect(destination) {
    this.masterGain.connect(destination);
  }

  disconnect() {
    try {
      this.masterGain.disconnect();
    } catch {
      // ignore
    }
  }

  listPads() {
    return PADS.map((p) => ({ ...p }));
  }

  setMasterGain(val) {
    const g = clamp(val, 0, 1.5);
    this.masterGain.gain.setTargetAtTime(g, this.ctx.currentTime, 0.01);
  }

  trigger(padIndexOrName, gain = 0.8) {
    const pad =
      typeof padIndexOrName === 'number'
        ? PADS[padIndexOrName]
        : PADS.find((p) => p.id === String(padIndexOrName).toLowerCase());
    if (!pad) return false;

    if (this.ctx.state === 'suspended') {
      this.ctx.resume().catch(() => {});
    }

    const level = clamp(gain, 0.01, 1.5);
    const t0 = this.ctx.currentTime;

    switch (pad.id) {
      case 'kick':
        this.#playKick(t0, level);
        break;
      case 'clap':
        this.#playClap(t0, level);
        break;
      case 'hihat':
        this.#playHiHat(t0, level);
        break;
      case 'riser':
        this.#playRiser(t0, level);
        break;
      case 'sub':
        this.#playSub(t0, level);
        break;
      case 'rim':
        this.#playRim(t0, level);
        break;
      case 'snare':
        this.#playSnare(t0, level);
        break;
      case 'stab':
        this.#playStab(t0, level);
        break;
      default:
        return false;
    }
    return true;
  }

  #playKick(t0, level) {
    const osc = this.ctx.createOscillator();
    const env = this.ctx.createGain();
    osc.type = 'sine';
    osc.frequency.setValueAtTime(155, t0);
    osc.frequency.exponentialRampToValueAtTime(44, t0 + 0.11);

    env.gain.setValueAtTime(0.001, t0);
    env.gain.linearRampToValueAtTime(level, t0 + 0.003);
    env.gain.exponentialRampToValueAtTime(0.0008, t0 + 0.36);

    osc.connect(env);
    env.connect(this.masterGain);
    osc.onended = () => {
      osc.disconnect();
      env.disconnect();
    };
    osc.start(t0);
    osc.stop(t0 + 0.38);
  }

  #playClap(t0, level) {
    const src = this.ctx.createBufferSource();
    src.buffer = this.noiseBuffer;

    const filter = this.ctx.createBiquadFilter();
    filter.type = 'bandpass';
    filter.frequency.setValueAtTime(1250, t0);
    filter.Q.setValueAtTime(1.15, t0);

    const env = this.ctx.createGain();
    env.gain.setValueAtTime(0.0001, t0);
    const taps = [0, 0.011, 0.022];
    for (let i = 0; i < taps.length; i += 1) {
      const tp = t0 + taps[i];
      env.gain.setValueAtTime(level * 0.85, tp);
      env.gain.exponentialRampToValueAtTime(0.05 * level, tp + 0.009);
    }
    env.gain.setValueAtTime(level * 0.75, t0 + 0.032);
    env.gain.exponentialRampToValueAtTime(0.0008, t0 + 0.23);

    src.connect(filter);
    filter.connect(env);
    env.connect(this.masterGain);
    src.onended = () => {
      src.disconnect();
      filter.disconnect();
      env.disconnect();
    };
    src.start(t0);
    src.stop(t0 + 0.24);
  }

  #playHiHat(t0, level) {
    const src = this.ctx.createBufferSource();
    src.buffer = this.noiseBuffer;

    const hpf = this.ctx.createBiquadFilter();
    hpf.type = 'highpass';
    hpf.frequency.setValueAtTime(7400, t0);
    hpf.Q.setValueAtTime(0.8, t0);

    const env = this.ctx.createGain();
    env.gain.setValueAtTime(level * 0.65, t0);
    env.gain.exponentialRampToValueAtTime(0.0008, t0 + 0.068);

    const ratios = [263, 398, 523, 742];
    const oscEnv = this.ctx.createGain();
    oscEnv.gain.setValueAtTime(level * 0.14, t0);
    oscEnv.gain.exponentialRampToValueAtTime(0.0005, t0 + 0.05);
    oscEnv.connect(hpf);

    const oscs = ratios.map((freq) => {
      const o = this.ctx.createOscillator();
      o.type = 'square';
      o.frequency.setValueAtTime(freq, t0);
      o.connect(oscEnv);
      o.start(t0);
      o.stop(t0 + 0.06);
      return o;
    });

    src.connect(hpf);
    hpf.connect(env);
    env.connect(this.masterGain);
    src.onended = () => {
      src.disconnect();
      hpf.disconnect();
      env.disconnect();
      oscEnv.disconnect();
      for (const o of oscs) o.disconnect();
    };
    src.start(t0);
    src.stop(t0 + 0.075);
  }

  #playRiser(t0, level) {
    const dur = 1.75;
    const src = this.ctx.createBufferSource();
    src.buffer = this.noiseBuffer;

    const bp = this.ctx.createBiquadFilter();
    bp.type = 'bandpass';
    bp.Q.setValueAtTime(2.6, t0);
    bp.frequency.setValueAtTime(280, t0);
    bp.frequency.exponentialRampToValueAtTime(6800, t0 + dur);

    const env = this.ctx.createGain();
    env.gain.setValueAtTime(0.001, t0);
    env.gain.exponentialRampToValueAtTime(level * 0.72, t0 + dur - 0.12);
    env.gain.exponentialRampToValueAtTime(0.0008, t0 + dur);

    const osc = this.ctx.createOscillator();
    osc.type = 'sawtooth';
    osc.frequency.setValueAtTime(110, t0);
    osc.frequency.exponentialRampToValueAtTime(880, t0 + dur);
    const oscGain = this.ctx.createGain();
    oscGain.gain.setValueAtTime(0.001, t0);
    oscGain.gain.linearRampToValueAtTime(level * 0.18, t0 + dur - 0.15);
    oscGain.gain.exponentialRampToValueAtTime(0.0008, t0 + dur);

    src.connect(bp);
    osc.connect(oscGain);
    oscGain.connect(bp);
    bp.connect(env);
    env.connect(this.masterGain);

    src.onended = () => {
      src.disconnect();
      osc.disconnect();
      oscGain.disconnect();
      bp.disconnect();
      env.disconnect();
    };
    src.start(t0);
    osc.start(t0);
    src.stop(t0 + dur + 0.02);
    osc.stop(t0 + dur + 0.02);
  }

  #playSub(t0, level) {
    const osc = this.ctx.createOscillator();
    const env = this.ctx.createGain();
    osc.type = 'sine';
    osc.frequency.setValueAtTime(92, t0);
    osc.frequency.exponentialRampToValueAtTime(36, t0 + 0.35);

    env.gain.setValueAtTime(0.001, t0);
    env.gain.linearRampToValueAtTime(level * 0.95, t0 + 0.008);
    env.gain.exponentialRampToValueAtTime(0.0008, t0 + 0.56);

    osc.connect(env);
    env.connect(this.masterGain);
    osc.onended = () => {
      osc.disconnect();
      env.disconnect();
    };
    osc.start(t0);
    osc.stop(t0 + 0.58);
  }

  #playRim(t0, level) {
    const oscA = this.ctx.createOscillator();
    const oscB = this.ctx.createOscillator();
    const env = this.ctx.createGain();

    oscA.type = 'triangle';
    oscA.frequency.setValueAtTime(490, t0);
    oscB.type = 'sine';
    oscB.frequency.setValueAtTime(1680, t0);

    env.gain.setValueAtTime(level * 0.85, t0);
    env.gain.exponentialRampToValueAtTime(0.0008, t0 + 0.048);

    oscA.connect(env);
    oscB.connect(env);
    env.connect(this.masterGain);
    oscA.onended = () => {
      oscA.disconnect();
      oscB.disconnect();
      env.disconnect();
    };
    oscA.start(t0);
    oscB.start(t0);
    oscA.stop(t0 + 0.055);
    oscB.stop(t0 + 0.055);
  }

  #playSnare(t0, level) {
    const osc = this.ctx.createOscillator();
    osc.type = 'triangle';
    osc.frequency.setValueAtTime(205, t0);
    osc.frequency.exponentialRampToValueAtTime(125, t0 + 0.08);
    const bodyEnv = this.ctx.createGain();
    bodyEnv.gain.setValueAtTime(level * 0.65, t0);
    bodyEnv.gain.exponentialRampToValueAtTime(0.0008, t0 + 0.11);

    const src = this.ctx.createBufferSource();
    src.buffer = this.noiseBuffer;
    const hpf = this.ctx.createBiquadFilter();
    hpf.type = 'highpass';
    hpf.frequency.setValueAtTime(1850, t0);
    const noiseEnv = this.ctx.createGain();
    noiseEnv.gain.setValueAtTime(level * 0.72, t0);
    noiseEnv.gain.exponentialRampToValueAtTime(0.0008, t0 + 0.2);

    osc.connect(bodyEnv);
    bodyEnv.connect(this.masterGain);
    src.connect(hpf);
    hpf.connect(noiseEnv);
    noiseEnv.connect(this.masterGain);

    src.onended = () => {
      osc.disconnect();
      bodyEnv.disconnect();
      src.disconnect();
      hpf.disconnect();
      noiseEnv.disconnect();
    };
    osc.start(t0);
    osc.stop(t0 + 0.12);
    src.start(t0);
    src.stop(t0 + 0.21);
  }

  #playStab(t0, level) {
    const freqs = [220, 261.63, 329.63, 392.0, 493.88];
    const filter = this.ctx.createBiquadFilter();
    filter.type = 'lowpass';
    filter.Q.setValueAtTime(2.0, t0);
    filter.frequency.setValueAtTime(4200, t0);
    filter.frequency.exponentialRampToValueAtTime(420, t0 + 0.28);

    const env = this.ctx.createGain();
    env.gain.setValueAtTime(0.001, t0);
    env.gain.linearRampToValueAtTime(level * 0.24, t0 + 0.006);
    env.gain.exponentialRampToValueAtTime(0.0008, t0 + 0.36);

    const oscs = freqs.map((f, idx) => {
      const o = this.ctx.createOscillator();
      o.type = idx % 2 === 0 ? 'sawtooth' : 'triangle';
      o.frequency.setValueAtTime(f, t0);
      o.detune.setValueAtTime((idx - 2) * 5, t0);
      o.connect(filter);
      o.start(t0);
      o.stop(t0 + 0.37);
      return o;
    });

    filter.connect(env);
    env.connect(this.masterGain);
    oscs[0].onended = () => {
      for (const o of oscs) o.disconnect();
      filter.disconnect();
      env.disconnect();
    };
  }
}
