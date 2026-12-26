/**
 * Shared Camelot Wheel harmonic compatibility helpers.
 * Pure JS module with zero DOM or Web Audio dependencies.
 */

const CAMELOT_RE = /^([1-9]|1[0-2])([AB])$/;

/**
 * Parse a Camelot key string (e.g. '8A', '12B').
 * @param {string} key
 * @returns {{ num: number, letter: 'A'|'B' } | null}
 */
export function parseCamelot(key) {
  if (typeof key !== 'string') return null;
  const m = CAMELOT_RE.exec(key.trim().toUpperCase());
  return m ? { num: Number(m[1]), letter: /** @type {'A'|'B'} */ (m[2]) } : null;
}

/**
 * Return the short harmonic relationship label between two Camelot keys.
 * @param {string} keyA
 * @param {string} keyB
 * @returns {'='|'+1'|'-1'|'REL'|'+2'|'-2'|'CLASH'|null}
 */
export function camelotRelation(keyA, keyB) {
  const a = parseCamelot(keyA);
  const b = parseCamelot(keyB);
  if (!a || !b) return null;
  if (a.num === b.num && a.letter === b.letter) return '=';
  if (a.num === b.num && a.letter !== b.letter) return 'REL';
  if (a.letter === b.letter) {
    const fwd = (b.num - a.num + 12) % 12;
    const bwd = (a.num - b.num + 12) % 12;
    if (fwd === 1) return '+1';
    if (bwd === 1) return '-1';
    if (fwd === 2) return '+2';
    if (bwd === 2) return '-2';
  }
  return 'CLASH';
}

/**
 * Compute numeric harmonic compatibility score matching Go catalog.CamelotCompatibility:
 * 1.0 exact, 0.9 adjacent (+/-1) or relative (A<->B), 0.7 energy boost (+/-2), 0.0 incompatible.
 * @param {string} keyA
 * @param {string} keyB
 * @returns {number}
 */
export function camelotCompatibility(keyA, keyB) {
  const rel = camelotRelation(keyA, keyB);
  if (!rel) return 0;
  if (rel === '=') return 1.0;
  if (rel === '+1' || rel === '-1' || rel === 'REL') return 0.9;
  if (rel === '+2' || rel === '-2') return 0.7;
  return 0.0;
}

/**
 * Check if candidate key/BPM is harmonically compatible within +/-6% BPM (or octave).
 * @param {string} refKey
 * @param {string} candKey
 * @param {number} [refBpm]
 * @param {number} [candBpm]
 * @returns {boolean}
 */
export function isHarmonicMatch(refKey, candKey, refBpm = 0, candBpm = 0) {
  if (camelotCompatibility(refKey, candKey) < 0.7) {
    return false;
  }
  const rBpm = Number(refBpm);
  const cBpm = Number(candBpm);
  if (rBpm > 0 && cBpm > 0) {
    const directPct = Math.abs(cBpm - rBpm) / rBpm;
    const halfPct = Math.abs(cBpm * 2 - rBpm) / rBpm;
    const dblPct = Math.abs(cBpm * 0.5 - rBpm) / rBpm;
    return Math.min(directPct, halfPct, dblPct) <= 0.065;
  }
  return true;
}
