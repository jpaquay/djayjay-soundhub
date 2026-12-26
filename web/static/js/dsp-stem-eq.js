/**
 * Deck DSP chain: Trim -> Parallel LR4 3-Band Kill EQ -> Honest 4-Band Stem EQ (NM-DSP)
 * -> Bipolar Resonant Filter -> FX XY Wet/Dry Delay+Filter -> Channel Volume -> PFL & Master Taps.
 *
 * Pure Web Audio DSP module with zero DOM mutations or external imports.
 */

const SQRT1_2 = Math.SQRT1_2; // 0.7071067811865476

function clamp(v, min, max) {
  return Math.min(max, Math.max(min, Number.isFinite(v) ? v : min));
}

/**
 * Compute RBJ biquad coefficients for a single 2nd-order filter section.
 * @param {'lowpass'|'highpass'|'allpass'} type
 * @param {number} freqHz
 * @param {number} sampleRate
 * @param {number} [q=SQRT1_2]
 */
function rbjBiquadCoeffs(type, freqHz, sampleRate, q = SQRT1_2) {
  const sr = Math.max(8000, Number(sampleRate) || 48000);
  const fc = clamp(freqHz, 10, sr * 0.45);
  const w0 = (2 * Math.PI * fc) / sr;
  const cosW0 = Math.cos(w0);
  const sinW0 = Math.sin(w0);
  const alpha = sinW0 / (2 * q);
  const a0 = 1 + alpha;

  let b0 = 0;
  let b1 = 0;
  let b2 = 0;
  const a1 = (-2 * cosW0) / a0;
  const a2 = (1 - alpha) / a0;

  if (type === 'lowpass') {
    b0 = (1 - cosW0) / (2 * a0);
    b1 = (1 - cosW0) / a0;
    b2 = b0;
  } else if (type === 'highpass') {
    b0 = (1 + cosW0) / (2 * a0);
    b1 = -(1 + cosW0) / a0;
    b2 = b0;
  } else {
    // 2nd-order allpass
    b0 = (1 - alpha) / a0;
    b1 = (-2 * cosW0) / a0;
    b2 = (1 + alpha) / a0;
  }

  return { b0, b1, b2, a1, a2 };
}

function evalBiquadComplex(c, freqHz, sampleRate) {
  const w = (2 * Math.PI * freqHz) / sampleRate;
  const cos1 = Math.cos(w);
  const sin1 = -Math.sin(w);
  const cos2 = Math.cos(2 * w);
  const sin2 = -Math.sin(2 * w);

  const numRe = c.b0 + c.b1 * cos1 + c.b2 * cos2;
  const numIm = c.b1 * sin1 + c.b2 * sin2;
  const denRe = 1 + c.a1 * cos1 + c.a2 * cos2;
  const denIm = c.a1 * sin1 + c.a2 * sin2;
  const denMag2 = denRe * denRe + denIm * denIm || 1e-30;

  return {
    re: (numRe * denRe + numIm * denIm) / denMag2,
    im: (numIm * denRe - numRe * denIm) / denMag2,
  };
}

function mulComplex(a, b) {
  return {
    re: a.re * b.re - a.im * b.im,
    im: a.re * b.im + a.im * b.re,
  };
}

/**
 * Pure testable math reference for the Parallel LR4 3-Band Kill EQ crossover.
 * Includes the 250 Hz Q=0.7071 2nd-order allpass compensation on the 2.5 kHz HP2 path
 * so neutral sum magnitude is flat (< +-0.001 dB across 20 Hz .. 20 kHz).
 *
 * @param {number} [sampleRate=48000]
 * @param {number} [lowFreq=250]
 * @param {number} [highFreq=2500]
 */
export function lr4CrossoverCoeffs(sampleRate = 48000, lowFreq = 250, highFreq = 2500) {
  const sr = Math.max(8000, Number(sampleRate) || 48000);
  const low250 = rbjBiquadCoeffs('lowpass', lowFreq, sr, SQRT1_2);
  const high250 = rbjBiquadCoeffs('highpass', lowFreq, sr, SQRT1_2);
  const allpass250 = rbjBiquadCoeffs('allpass', lowFreq, sr, SQRT1_2);
  const low2500 = rbjBiquadCoeffs('lowpass', highFreq, sr, SQRT1_2);
  const high2500 = rbjBiquadCoeffs('highpass', highFreq, sr, SQRT1_2);

  function evaluateSumMagnitudeDb(freqHz, gains = { low: 1, mid: 1, high: 1 }) {
    const lp2500 = evalBiquadComplex(low2500, freqHz, sr);
    const lp2500Sq = mulComplex(lp2500, lp2500);
    const hp2500 = evalBiquadComplex(high2500, freqHz, sr);
    const hp2500Sq = mulComplex(hp2500, hp2500);

    const lp250 = evalBiquadComplex(low250, freqHz, sr);
    const lp250Sq = mulComplex(lp250, lp250);
    const hp250 = evalBiquadComplex(high250, freqHz, sr);
    const hp250Sq = mulComplex(hp250, hp250);
    const ap250 = evalBiquadComplex(allpass250, freqHz, sr);

    const lowPath = mulComplex(lp2500Sq, lp250Sq);
    const midPath = mulComplex(lp2500Sq, hp250Sq);
    const highPath = mulComplex(hp2500Sq, ap250);

    const gL = gains.low ?? 1;
    const gM = gains.mid ?? 1;
    const gH = gains.high ?? 1;

    const sumRe = gL * lowPath.re + gM * midPath.re + gH * highPath.re;
    const sumIm = gL * lowPath.im + gM * midPath.im + gH * highPath.im;
    const mag = Math.hypot(sumRe, sumIm);
    return 20 * Math.log10(Math.max(mag, 1e-12));
  }

  return {
    sampleRate: sr,
    lowFreq,
    highFreq,
    q: SQRT1_2,
    low250,
    high250,
    allpass250,
    low2500,
    high2500,
    evaluateSumMagnitudeDb,
  };
}

function makeBiquad(ctx, type, frequency, q = SQRT1_2) {
  const node = ctx.createBiquadFilter();
  node.type = type;
  node.frequency.value = frequency;
  node.Q.value = q;
  return node;
}

function smoothParam(param, value, ctx, tau = 0.015) {
  const now = ctx.currentTime;
  if (typeof param.setTargetAtTime === 'function') {
    param.setTargetAtTime(value, now, tau);
  } else {
    param.value = value;
  }
}

/**
 * Create a complete per-deck Web Audio DSP chain.
 * @param {AudioContext} ctx
 */
export function createDeckDSP(ctx) {
  const nodesToDisconnect = [];
  const track = (node) => {
    nodesToDisconnect.push(node);
    return node;
  };

  // 1. Input & Trim
  const input = track(ctx.createGain());
  const trimGain = track(ctx.createGain());
  input.connect(trimGain);

  // 2. Parallel LR4 3-Band Kill EQ (2.5 kHz split + 250 Hz split + 250 Hz Allpass on HP2)
  const lp2500A = track(makeBiquad(ctx, 'lowpass', 2500, SQRT1_2));
  const lp2500B = track(makeBiquad(ctx, 'lowpass', 2500, SQRT1_2));
  const hp2500A = track(makeBiquad(ctx, 'highpass', 2500, SQRT1_2));
  const hp2500B = track(makeBiquad(ctx, 'highpass', 2500, SQRT1_2));

  const lp250A = track(makeBiquad(ctx, 'lowpass', 250, SQRT1_2));
  const lp250B = track(makeBiquad(ctx, 'lowpass', 250, SQRT1_2));
  const hp250A = track(makeBiquad(ctx, 'highpass', 250, SQRT1_2));
  const hp250B = track(makeBiquad(ctx, 'highpass', 250, SQRT1_2));
  const ap250 = track(makeBiquad(ctx, 'allpass', 250, SQRT1_2));

  const eqLowGain = track(ctx.createGain());
  const eqMidGain = track(ctx.createGain());
  const eqHighGain = track(ctx.createGain());
  const eqSum = track(ctx.createGain());

  trimGain.connect(lp2500A);
  lp2500A.connect(lp2500B);
  lp2500B.connect(lp250A);
  lp250A.connect(lp250B);
  lp250B.connect(eqLowGain);
  eqLowGain.connect(eqSum);

  lp2500B.connect(hp250A);
  hp250A.connect(hp250B);
  hp250B.connect(eqMidGain);
  eqMidGain.connect(eqSum);

  trimGain.connect(hp2500A);
  hp2500A.connect(hp2500B);
  hp2500B.connect(ap250);
  ap250.connect(eqHighGain);
  eqHighGain.connect(eqSum);

  // 3. Honest 4-Band Stem EQ (NM-DSP): complementary LR4 + Mid/Side matrix with exact neutral unity
  const stemLp200A = track(makeBiquad(ctx, 'lowpass', 200, SQRT1_2));
  const stemLp200B = track(makeBiquad(ctx, 'lowpass', 200, SQRT1_2));
  const stemAp3500Bass = track(makeBiquad(ctx, 'allpass', 3500, SQRT1_2));

  const stemHp200A = track(makeBiquad(ctx, 'highpass', 200, SQRT1_2));
  const stemHp200B = track(makeBiquad(ctx, 'highpass', 200, SQRT1_2));

  const stemLp3500A = track(makeBiquad(ctx, 'lowpass', 3500, SQRT1_2));
  const stemLp3500B = track(makeBiquad(ctx, 'lowpass', 3500, SQRT1_2));
  const stemHp3500A = track(makeBiquad(ctx, 'highpass', 3500, SQRT1_2));
  const stemHp3500B = track(makeBiquad(ctx, 'highpass', 3500, SQRT1_2));

  const msSplitter = track(ctx.createChannelSplitter(2));
  const midMerger = track(ctx.createChannelMerger(2));
  const sideMerger = track(ctx.createChannelMerger(2));

  const midL = track(ctx.createGain());
  const midR = track(ctx.createGain());
  midL.gain.value = 0.5;
  midR.gain.value = 0.5;

  const sideLPos = track(ctx.createGain());
  const sideRNeg = track(ctx.createGain());
  const sideRPos = track(ctx.createGain());
  const sideLNeg = track(ctx.createGain());
  sideLPos.gain.value = 0.5;
  sideRNeg.gain.value = -0.5;
  sideRPos.gain.value = 0.5;
  sideLNeg.gain.value = -0.5;

  const stemBassGain = track(ctx.createGain());
  const stemVocalsGain = track(ctx.createGain());
  const stemHarmonicsGain = track(ctx.createGain());
  const stemDrumsGain = track(ctx.createGain());

  const drumPunchFilter = track(makeBiquad(ctx, 'bandpass', 140, 1.4));
  const drumPunchGain = track(ctx.createGain());
  drumPunchGain.gain.value = 0;

  const stemSum = track(ctx.createGain());

  eqSum.connect(stemLp200A);
  stemLp200A.connect(stemLp200B);
  stemLp200B.connect(stemAp3500Bass);
  stemAp3500Bass.connect(stemBassGain);
  stemBassGain.connect(stemSum);

  stemLp200B.connect(drumPunchFilter);
  drumPunchFilter.connect(drumPunchGain);
  drumPunchGain.connect(stemSum);

  eqSum.connect(stemHp200A);
  stemHp200A.connect(stemHp200B);

  stemHp200B.connect(stemLp3500A);
  stemLp3500A.connect(stemLp3500B);
  stemLp3500B.connect(msSplitter);

  msSplitter.connect(midL, 0);
  msSplitter.connect(midR, 1);
  midL.connect(midMerger, 0, 0);
  midR.connect(midMerger, 0, 0);
  midL.connect(midMerger, 0, 1);
  midR.connect(midMerger, 0, 1);
  midMerger.connect(stemVocalsGain);
  stemVocalsGain.connect(stemSum);

  msSplitter.connect(sideLPos, 0);
  msSplitter.connect(sideRNeg, 1);
  msSplitter.connect(sideRPos, 1);
  msSplitter.connect(sideLNeg, 0);
  sideLPos.connect(sideMerger, 0, 0);
  sideRNeg.connect(sideMerger, 0, 0);
  sideRPos.connect(sideMerger, 0, 1);
  sideLNeg.connect(sideMerger, 0, 1);
  sideMerger.connect(stemHarmonicsGain);
  stemHarmonicsGain.connect(stemSum);

  stemHp200B.connect(stemHp3500A);
  stemHp3500A.connect(stemHp3500B);
  stemHp3500B.connect(stemDrumsGain);
  stemDrumsGain.connect(stemSum);

  // 4. Bipolar Resonant Filter (-1 LPF 200..20kHz, 0 flat bypass, +1 HPF 20..4kHz)
  const filterDry = track(ctx.createGain());
  const filterWet = track(ctx.createGain());
  filterDry.gain.value = 1;
  filterWet.gain.value = 0;

  const filterLpf = track(makeBiquad(ctx, 'lowpass', 20000, 2.2));
  const filterHpf = track(makeBiquad(ctx, 'highpass', 20, 2.2));
  const filterLpfGate = track(ctx.createGain());
  const filterHpfGate = track(ctx.createGain());
  filterLpfGate.gain.value = 0;
  filterHpfGate.gain.value = 0;

  const postFilter = track(ctx.createGain());

  stemSum.connect(filterDry);
  filterDry.connect(postFilter);

  stemSum.connect(filterLpf);
  filterLpf.connect(filterLpfGate);
  filterLpfGate.connect(filterWet);

  stemSum.connect(filterHpf);
  filterHpf.connect(filterHpfGate);
  filterHpfGate.connect(filterWet);

  filterWet.connect(postFilter);

  // 5. FX XY Wet/Dry Delay+Filter send
  const fxDry = track(ctx.createGain());
  const fxWet = track(ctx.createGain());
  fxDry.gain.value = 1;
  fxWet.gain.value = 0;

  const fxDelay = track(ctx.createDelay(1.0));
  fxDelay.delayTime.value = 0.25;
  const fxTone = track(makeBiquad(ctx, 'lowpass', 2400, 1.8));
  const fxFeedback = track(ctx.createGain());
  fxFeedback.gain.value = 0.35;

  const postFx = track(ctx.createGain());

  postFilter.connect(fxDry);
  fxDry.connect(postFx);

  postFilter.connect(fxDelay);
  fxDelay.connect(fxTone);
  fxTone.connect(fxFeedback);
  fxFeedback.connect(fxDelay);
  fxTone.connect(fxWet);
  fxWet.connect(postFx);

  // 6. PFL Cue Tap (pre-channel-fader) & Channel Volume -> Master Output Tap
  const pflOutput = track(ctx.createGain());
  pflOutput.gain.value = 0;
  postFx.connect(pflOutput);

  const channelGain = track(ctx.createGain());
  channelGain.gain.value = 1;
  postFx.connect(channelGain);

  const output = track(ctx.createGain());
  output.gain.value = 1;
  channelGain.connect(output);

  const analyser = track(ctx.createAnalyser());
  analyser.fftSize = 256;
  analyser.smoothingTimeConstant = 0.75;
  postFx.connect(analyser);

  const meterBuf = new Float32Array(analyser.fftSize);
  let disconnected = false;

  function setTrim(val) {
    if (disconnected) return;
    smoothParam(trimGain.gain, clamp(val, 0, 2.5), ctx, 0.012);
  }

  function setEQ(low, mid, high) {
    if (disconnected) return;
    smoothParam(eqLowGain.gain, clamp(low, 0, 2), ctx, 0.012);
    smoothParam(eqMidGain.gain, clamp(mid, 0, 2), ctx, 0.012);
    smoothParam(eqHighGain.gain, clamp(high, 0, 2), ctx, 0.012);
  }

  function setStem(stem, val) {
    if (disconnected) return;
    const g = clamp(val, 0, 1.5);
    switch (stem) {
      case 'vocals':
        smoothParam(stemVocalsGain.gain, g, ctx, 0.015);
        break;
      case 'drums':
        smoothParam(stemDrumsGain.gain, g, ctx, 0.015);
        smoothParam(drumPunchGain.gain, g > 1 ? (g - 1) * 0.45 : 0, ctx, 0.015);
        break;
      case 'bass':
        smoothParam(stemBassGain.gain, g, ctx, 0.015);
        break;
      case 'harmonics':
        smoothParam(stemHarmonicsGain.gain, g, ctx, 0.015);
        break;
      default:
        break;
    }
  }

  function setFilter(pos) {
    if (disconnected) return;
    const p = clamp(pos, -1, 1);
    if (Math.abs(p) < 0.015) {
      smoothParam(filterDry.gain, 1, ctx, 0.012);
      smoothParam(filterWet.gain, 0, ctx, 0.012);
      smoothParam(filterLpfGate.gain, 0, ctx, 0.012);
      smoothParam(filterHpfGate.gain, 0, ctx, 0.012);
      return;
    }
    smoothParam(filterDry.gain, 0, ctx, 0.012);
    smoothParam(filterWet.gain, 1, ctx, 0.012);
    if (p < 0) {
      const norm = 1 + p;
      const freq = 200 * Math.pow(20000 / 200, norm);
      smoothParam(filterLpf.frequency, freq, ctx, 0.015);
      smoothParam(filterLpfGate.gain, 1, ctx, 0.012);
      smoothParam(filterHpfGate.gain, 0, ctx, 0.012);
    } else {
      const freq = 20 * Math.pow(4000 / 20, p);
      smoothParam(filterHpf.frequency, freq, ctx, 0.015);
      smoothParam(filterHpfGate.gain, 1, ctx, 0.012);
      smoothParam(filterLpfGate.gain, 0, ctx, 0.012);
    }
  }

  function setFX(x, y, wet) {
    if (disconnected) return;
    const cx = clamp(x, 0, 1);
    const cy = clamp(y, 0, 1);
    const cw = clamp(wet, 0, 1);

    const delayTime = 0.04 + cx * 0.61;
    const feedback = 0.15 + cx * 0.58;
    const toneFreq = 250 * Math.pow(12000 / 250, cy);

    smoothParam(fxDelay.delayTime, delayTime, ctx, 0.02);
    smoothParam(fxFeedback.gain, feedback, ctx, 0.02);
    smoothParam(fxTone.frequency, toneFreq, ctx, 0.02);
    smoothParam(fxDry.gain, Math.cos(cw * Math.PI * 0.5), ctx, 0.015);
    smoothParam(fxWet.gain, Math.sin(cw * Math.PI * 0.5), ctx, 0.015);
  }

  function setVolume(val) {
    if (disconnected) return;
    smoothParam(channelGain.gain, clamp(val, 0, 1), ctx, 0.012);
  }

  function setPFL(on) {
    if (disconnected) return;
    smoothParam(pflOutput.gain, on ? 1 : 0, ctx, 0.01);
  }

  function getMeterDetail() {
    if (disconnected) return { rms: 0, peak: 0, db: -96 };
    analyser.getFloatTimeDomainData(meterBuf);
    let sumSq = 0;
    let peak = 0;
    for (let i = 0; i < meterBuf.length; i += 1) {
      const s = Math.abs(meterBuf[i]);
      if (s > peak) peak = s;
      sumSq += s * s;
    }
    const rms = Math.sqrt(sumSq / meterBuf.length);
    const db = peak > 1e-6 ? 20 * Math.log10(peak) : -96;
    return {
      rms: clamp(rms, 0, 1),
      peak: clamp(peak, 0, 1),
      db,
    };
  }

  function getMeterLevel() {
    return getMeterDetail().peak;
  }

  function disconnect() {
    if (disconnected) return;
    disconnected = true;
    for (let i = 0; i < nodesToDisconnect.length; i += 1) {
      try {
        nodesToDisconnect[i].disconnect();
      } catch {
        // already disconnected
      }
    }
    nodesToDisconnect.length = 0;
  }

  return {
    input,
    output,
    pflOutput,
    analyser,
    setTrim,
    setEQ,
    setStem,
    setFilter,
    setFX,
    setVolume,
    setPFL,
    getMeterLevel,
    getMeterDetail,
    disconnect,
  };
}
