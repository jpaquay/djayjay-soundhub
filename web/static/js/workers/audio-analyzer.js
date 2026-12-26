/**
 * Dedicated Web Worker for client-side TrackSense audio analysis.
 * Receives transferred mono Float32Array + { trackId, sampleRate, durationSec }.
 * Uses transferable ArrayBuffers only; zero DOM dependencies or external imports.
 */

const MAJOR_PROFILE = [6.35, 2.23, 3.48, 2.33, 4.38, 4.09, 2.52, 5.19, 2.39, 3.66, 2.29, 2.88];
const MINOR_PROFILE = [6.33, 2.68, 3.52, 5.38, 2.60, 3.53, 2.54, 4.75, 3.98, 2.69, 3.34, 3.17];

const CAMELOT_MAJOR = ['8B', '3B', '10B', '5B', '12B', '7B', '2B', '9B', '4B', '11B', '6B', '1B'];
const CAMELOT_MINOR = ['5A', '12A', '7A', '2A', '9A', '4A', '11A', '6A', '1A', '8A', '3A', '10A'];

function clamp(v, min, max) {
  return Math.min(max, Math.max(min, Number.isFinite(v) ? v : min));
}

function pearsonCorr(a, b) {
  let sumA = 0;
  let sumB = 0;
  for (let i = 0; i < 12; i += 1) {
    sumA += a[i];
    sumB += b[i];
  }
  const meanA = sumA / 12;
  const meanB = sumB / 12;
  let num = 0;
  let denA = 0;
  let denB = 0;
  for (let i = 0; i < 12; i += 1) {
    const da = a[i] - meanA;
    const db = b[i] - meanB;
    num += da * db;
    denA += da * da;
    denB += db * db;
  }
  const den = Math.sqrt(denA * denB);
  return den > 1e-12 ? num / den : 0;
}

function scanSignal(samples, sampleRate, durationSec) {
  const n = samples.length;
  const numBins = Math.min(4096, Math.max(1024, Math.round(durationSec * 8)));
  const peaks = new Uint8Array(numBins * 4);
  const samplesPerBin = n / numBins;

  const onsetHop = Math.max(128, Math.round(sampleRate / 100));
  const onsetRate = sampleRate / onsetHop;
  const numOnsetFrames = Math.max(1, Math.floor(n / onsetHop));
  const onsetEnv = new Float32Array(numOnsetFrames);

  const blockHop = Math.max(1, Math.round(sampleRate * 0.4));
  const numBlocks = Math.max(1, Math.floor(n / blockHop));
  const blockMeanSq = new Float32Array(numBlocks);

  const aLow = 1 - Math.exp((-2 * Math.PI * 250) / sampleRate);
  const aMid = 1 - Math.exp((-2 * Math.PI * 2500) / sampleRate);
  const aRms = 1 - Math.exp(-1 / (sampleRate * 0.025));
  let lpLow = 0;
  let lpMid = 0;
  let rmsLowSq = 0;
  let rmsHighSq = 0;

  let prevSample = 0;
  let truePeak = 0;

  let binIdx = 0;
  let nextBinEnd = samplesPerBin;
  let bLowPeak = 0;
  let bMidPeak = 0;
  let bHighPeak = 0;
  let bTotPeak = 0;

  let onsetIdx = 0;
  let nextOnsetEnd = onsetHop;
  let oLowPeak = 0;
  let oHighPeak = 0;
  let prevOLow = 0;
  let prevOHigh = 0;

  let blockIdx = 0;
  let nextBlockEnd = blockHop;
  let blockSqSum = 0;
  let blockCount = 0;

  for (let i = 0; i < n; i += 1) {
    const s = samples[i];
    const absS = s < 0 ? -s : s;
    if (absS > truePeak) truePeak = absS;

    lpLow += aLow * (s - lpLow);
    lpMid += aMid * (s - lpMid);
    const bandLow = lpLow;
    const bandMid = lpMid - lpLow;
    const bandHigh = s - lpMid;

    const aL = bandLow < 0 ? -bandLow : bandLow;
    const aM = bandMid < 0 ? -bandMid : bandMid;
    const aH = bandHigh < 0 ? -bandHigh : bandHigh;

    if (aL > bLowPeak) bLowPeak = aL;
    if (aM > bMidPeak) bMidPeak = aM;
    if (aH > bHighPeak) bHighPeak = aH;
    if (absS > bTotPeak) bTotPeak = absS;

    rmsLowSq += aRms * (bandLow * bandLow - rmsLowSq);
    rmsHighSq += aRms * (bandHigh * bandHigh - rmsHighSq);
    if (rmsLowSq > oLowPeak) oLowPeak = rmsLowSq;
    if (rmsHighSq > oHighPeak) oHighPeak = rmsHighSq;

    const weighted = s - 0.35 * prevSample;
    prevSample = s;
    blockSqSum += weighted * weighted;
    blockCount += 1;

    if (i + 1 >= nextBinEnd && binIdx < numBins) {
      const off = binIdx * 4;
      peaks[off] = Math.min(255, Math.round(clamp(bLowPeak * 1.15, 0, 1) * 255));
      peaks[off + 1] = Math.min(255, Math.round(clamp(bMidPeak * 1.35, 0, 1) * 255));
      peaks[off + 2] = Math.min(255, Math.round(clamp(bHighPeak * 1.7, 0, 1) * 255));
      peaks[off + 3] = Math.min(255, Math.round(clamp(bTotPeak, 0, 1) * 255));
      bLowPeak = 0;
      bMidPeak = 0;
      bHighPeak = 0;
      bTotPeak = 0;
      binIdx += 1;
      nextBinEnd = (binIdx + 1) * samplesPerBin;
    }

    if (i + 1 >= nextOnsetEnd && onsetIdx < numOnsetFrames) {
      const curLow = Math.log1p(25 * Math.sqrt(oLowPeak));
      const curHigh = Math.log1p(25 * Math.sqrt(oHighPeak));
      const fluxLow = Math.max(0, curLow - prevOLow);
      const fluxHigh = Math.max(0, curHigh - prevOHigh);
      onsetEnv[onsetIdx] = 1.5 * fluxLow + 0.8 * fluxHigh;
      prevOLow = curLow;
      prevOHigh = curHigh;
      oLowPeak = 0;
      oHighPeak = 0;
      onsetIdx += 1;
      nextOnsetEnd = (onsetIdx + 1) * onsetHop;
    }

    if (i + 1 >= nextBlockEnd && blockIdx < numBlocks) {
      blockMeanSq[blockIdx] = blockCount > 0 ? blockSqSum / blockCount : 0;
      blockSqSum = 0;
      blockCount = 0;
      blockIdx += 1;
      nextBlockEnd = (blockIdx + 1) * blockHop;
    }
  }

  return { peaks, onsetEnv, onsetRate, blockMeanSq, truePeak };
}

/**
 * Autocorrelation BPM estimator (55..195 BPM, octave-clamped) + beat offset phase search.
 */
function estimateTempo(onsetEnv, onsetRate) {
  const len = onsetEnv.length;
  if (len < Math.round(onsetRate * 4)) {
    return { bpm: 120.0, beatOffsetMs: 0, confidence: 0.1 };
  }

  const smoothed = new Float32Array(len);
  for (let i = 0; i < len; i += 1) {
    const p = i > 0 ? onsetEnv[i - 1] : 0;
    const c = onsetEnv[i];
    const q = i + 1 < len ? onsetEnv[i + 1] : 0;
    smoothed[i] = 0.25 * p + 0.5 * c + 0.25 * q;
  }

  let mean = 0;
  for (let i = 0; i < len; i += 1) mean += smoothed[i];
  mean /= len;

  const centered = new Float32Array(len);
  let energySum = 0;
  for (let i = 0; i < len; i += 1) {
    const v = smoothed[i] - mean;
    centered[i] = v;
    energySum += v * v;
  }
  if (energySum <= 1e-12) {
    return { bpm: 120.0, beatOffsetMs: 0, confidence: 0.05 };
  }

  const minLag = Math.max(10, Math.floor((60 * onsetRate) / 195));
  const maxLag = Math.min(len - 2, Math.ceil((60 * onsetRate) / 55));
  const acf = new Float32Array(maxLag + 2);

  let bestLag = minLag;
  let bestScore = -Infinity;

  const stride = len > 18000 ? 2 : 1;
  for (let lag = minLag; lag <= maxLag; lag += 1) {
    let sum = 0;
    let count = 0;
    for (let i = 0; i < len - lag; i += stride) {
      sum += centered[i] * centered[i + lag];
      count += 1;
    }
    const raw = count > 0 ? sum / count : 0;
    acf[lag] = raw;

    const candBpm = (60 * onsetRate) / lag;
    const octDist = Math.log2(candBpm / 122);
    const prior = Math.exp(-0.5 * (octDist / 0.55) * (octDist / 0.55));
    const weighted = raw * prior;

    if (weighted > bestScore) {
      bestScore = weighted;
      bestLag = lag;
    }
  }

  let refinedLag = bestLag;
  if (bestLag > minLag && bestLag < maxLag) {
    const y0 = acf[bestLag - 1];
    const y1 = acf[bestLag];
    const y2 = acf[bestLag + 1];
    const denom = 2 * (y0 - 2 * y1 + y2);
    if (Math.abs(denom) > 1e-12) {
      const delta = clamp((y0 - y2) / denom, -0.5, 0.5);
      refinedLag = bestLag + delta;
    }
  }

  let bpm = (60 * onsetRate) / refinedLag;
  while (bpm < 55) bpm *= 2;
  while (bpm > 195) bpm /= 2;
  bpm = Math.round(clamp(bpm, 55, 195) * 10) / 10;

  const periodFrames = (60 * onsetRate) / bpm;
  const steps = Math.max(8, Math.round(periodFrames));
  let bestPhase = 0;
  let bestPhaseSum = -Infinity;
  let phaseSumTotal = 0;

  for (let p = 0; p < steps; p += 1) {
    let s = 0;
    let beats = 0;
    for (let k = 0; ; k += 1) {
      const idx = Math.round(p + k * periodFrames);
      if (idx >= len) break;
      s += onsetEnv[idx];
      beats += 1;
    }
    const avg = beats > 0 ? s / beats : 0;
    phaseSumTotal += avg;
    if (avg > bestPhaseSum) {
      bestPhaseSum = avg;
      bestPhase = p;
    }
  }

  const beatOffsetMs = Math.round((bestPhase / onsetRate) * 1000);
  const meanPhaseAvg = phaseSumTotal / steps;
  const normPeak = acf[bestLag] / (energySum / len);
  const phaseContrast = meanPhaseAvg > 1e-9 ? (bestPhaseSum - meanPhaseAvg) / bestPhaseSum : 0;
  const confidence = Math.round(clamp(normPeak * 1.4 + phaseContrast * 0.6, 0.05, 0.99) * 100) / 100;

  return { bpm, beatOffsetMs, confidence };
}

function estimateKey(samples, sampleRate) {
  const n = samples.length;
  if (n < sampleRate) {
    return { keyCamelot: '8A', confidence: 0.1 };
  }

  const dec = 4;
  const sr = sampleRate / dec;
  const winLen = 2048;
  const numWindows = 28;
  const startMargin = Math.floor(n * 0.1);
  const span = Math.max(winLen * dec, Math.floor(n * 0.8));
  const step = Math.max(winLen * dec, Math.floor(span / numWindows));

  const hann = new Float32Array(winLen);
  for (let i = 0; i < winLen; i += 1) {
    hann[i] = 0.5 * (1 - Math.cos((2 * Math.PI * i) / (winLen - 1)));
  }

  const coeffs = new Float32Array(48);
  for (let m = 0; m < 48; m += 1) {
    const midi = 36 + m;
    const freq = 440 * Math.pow(2, (midi - 69) / 12);
    const omega = (2 * Math.PI * freq) / sr;
    coeffs[m] = 2 * Math.cos(omega);
  }

  const chroma = new Float64Array(12);
  const winBuf = new Float32Array(winLen);

  for (let w = 0; w < numWindows; w += 1) {
    const base = startMargin + w * step;
    if (base + winLen * dec >= n) break;

    for (let i = 0; i < winLen; i += 1) {
      winBuf[i] = samples[base + i * dec] * hann[i];
    }

    for (let m = 0; m < 48; m += 1) {
      const coeff = coeffs[m];
      let s0 = 0;
      let s1 = 0;
      let s2 = 0;
      for (let i = 0; i < winLen; i += 1) {
        s0 = winBuf[i] + coeff * s1 - s2;
        s2 = s1;
        s1 = s0;
      }
      const power = s1 * s1 + s2 * s2 - coeff * s1 * s2;
      if (power > 0) {
        chroma[(36 + m) % 12] += Math.sqrt(power);
      }
    }
  }

  let bestCorr = -Infinity;
  let secondCorr = -Infinity;
  let bestCamelot = '8A';

  for (let tonic = 0; tonic < 12; tonic += 1) {
    const rotated = new Float64Array(12);
    for (let i = 0; i < 12; i += 1) {
      rotated[i] = chroma[(tonic + i) % 12];
    }

    const corrMaj = pearsonCorr(rotated, MAJOR_PROFILE);
    if (corrMaj > bestCorr) {
      secondCorr = bestCorr;
      bestCorr = corrMaj;
      bestCamelot = CAMELOT_MAJOR[tonic];
    } else if (corrMaj > secondCorr) {
      secondCorr = corrMaj;
    }

    const corrMin = pearsonCorr(rotated, MINOR_PROFILE);
    if (corrMin > bestCorr) {
      secondCorr = bestCorr;
      bestCorr = corrMin;
      bestCamelot = CAMELOT_MINOR[tonic];
    } else if (corrMin > secondCorr) {
      secondCorr = corrMin;
    }
  }

  const margin = Math.max(0, bestCorr - secondCorr);
  const confidence = Math.round(clamp(bestCorr * 0.65 + margin * 1.8, 0.05, 0.99) * 100) / 100;
  return { keyCamelot: bestCamelot, confidence };
}

function computeLoudnessAndMarkers(blockMeanSq, truePeak, durationSec, bpm, beatOffsetMs) {
  const numBlocks = blockMeanSq.length;
  const absThresh = Math.pow(10, (-70 + 0.691) / 10);

  let sum1 = 0;
  let count1 = 0;
  for (let i = 0; i < numBlocks; i += 1) {
    if (blockMeanSq[i] > absThresh) {
      sum1 += blockMeanSq[i];
      count1 += 1;
    }
  }

  let lufs = -60;
  if (count1 > 0) {
    const mean1 = sum1 / count1;
    const lufs1 = -0.691 + 10 * Math.log10(mean1);
    const relThresh = Math.pow(10, (lufs1 - 10 + 0.691) / 10);

    let sum2 = 0;
    let count2 = 0;
    for (let i = 0; i < numBlocks; i += 1) {
      if (blockMeanSq[i] > relThresh) {
        sum2 += blockMeanSq[i];
        count2 += 1;
      }
    }
    const finalMean = count2 > 0 ? sum2 / count2 : mean1;
    lufs = clamp(-0.691 + 10 * Math.log10(Math.max(finalMean, 1e-12)), -60, 0);
  }

  lufs = Math.round(lufs * 10) / 10;
  const truePeakDb = truePeak > 1e-6 ? 20 * Math.log10(truePeak) : -96;
  const rawGain = -14.0 - lufs;
  const maxHeadroomGain = -1.0 - truePeakDb;
  const replayGainDb = Math.round(clamp(Math.min(rawGain, maxHeadroomGain), -18, 12) * 10) / 10;
  const energy = Math.round(clamp((lufs + 32) / 26, 0.05, 1.0) * 100) / 100;

  const sorted = Array.from(blockMeanSq).sort((a, b) => a - b);
  const medianPower = sorted[Math.floor(sorted.length * 0.5)] || 1e-6;
  const activeThresh = medianPower * 0.35;
  const durationMs = Math.round(durationSec * 1000);
  const beatMs = 60000 / Math.max(55, bpm);

  const snapToBeat = (ms) => {
    const k = Math.max(0, Math.round((ms - beatOffsetMs) / beatMs));
    return Math.round(clamp(beatOffsetMs + k * beatMs, 0, durationMs));
  };

  let mixInBlock = 0;
  for (let i = 0; i < numBlocks; i += 1) {
    if (blockMeanSq[i] >= activeThresh) {
      mixInBlock = i;
      break;
    }
  }
  let mixOutBlock = numBlocks - 1;
  for (let i = numBlocks - 1; i >= 0; i -= 1) {
    if (blockMeanSq[i] >= activeThresh) {
      mixOutBlock = i;
      break;
    }
  }

  const rawMixInMs = clamp(mixInBlock * 400, 0, Math.min(durationMs * 0.35, 60000));
  const rawMixOutMs = clamp(mixOutBlock * 400, Math.max(rawMixInMs + 8000, durationMs * 0.65), durationMs);

  const mixInMs = snapToBeat(rawMixInMs);
  const mixOutMs = Math.max(mixInMs + 4000, snapToBeat(rawMixOutMs));

  return {
    lufs_integrated: lufs,
    replay_gain_db: replayGainDb,
    energy,
    mix_in_ms: mixInMs,
    mix_out_ms: mixOutMs,
  };
}

self.onmessage = (event) => {
  const payload = event.data || {};
  const trackId = payload.trackId;
  const sampleRate = Math.max(8000, Number(payload.sampleRate) || 48000);
  const rawSamples = payload.samples instanceof Float32Array
    ? payload.samples
    : payload.samples instanceof ArrayBuffer
      ? new Float32Array(payload.samples)
      : payload.channelData instanceof Float32Array
        ? payload.channelData
        : null;

  if (!rawSamples || rawSamples.length === 0) {
    self.postMessage({
      trackId,
      error: 'empty_audio_buffer',
    });
    return;
  }

  const durationSec = Number(payload.durationSec) > 0
    ? Number(payload.durationSec)
    : rawSamples.length / sampleRate;

  const { peaks, onsetEnv, onsetRate, blockMeanSq, truePeak } = scanSignal(
    rawSamples,
    sampleRate,
    durationSec,
  );
  const tempo = estimateTempo(onsetEnv, onsetRate);
  const key = estimateKey(rawSamples, sampleRate);
  const loudness = computeLoudnessAndMarkers(
    blockMeanSq,
    truePeak,
    durationSec,
    tempo.bpm,
    tempo.beatOffsetMs,
  );

  self.postMessage(
    {
      trackId,
      bpm: tempo.bpm,
      beat_offset_ms: tempo.beatOffsetMs,
      key_camelot: key.keyCamelot,
      key_confidence: key.confidence,
      energy: loudness.energy,
      lufs_integrated: loudness.lufs_integrated,
      replay_gain_db: loudness.replay_gain_db,
      mix_in_ms: loudness.mix_in_ms,
      mix_out_ms: loudness.mix_out_ms,
      beatgrid_confidence: tempo.confidence,
      provenance: 'measured',
      peaks,
    },
    [peaks.buffer],
  );
};
