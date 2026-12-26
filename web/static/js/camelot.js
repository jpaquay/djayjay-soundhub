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

const KEY_TO_CAMELOT = new Map([
  // Minor (A ring)
  ['ABM', '1A'], ['G#M', '1A'], ['ABMIN', '1A'], ['G#MIN', '1A'], ['ABMINOR', '1A'], ['G#MINOR', '1A'], ['6M', '1A'],
  ['EBM', '2A'], ['D#M', '2A'], ['EBMIN', '2A'], ['D#MIN', '2A'], ['EBMINOR', '2A'], ['D#MINOR', '2A'], ['7M', '2A'],
  ['BBM', '3A'], ['A#M', '3A'], ['BBMIN', '3A'], ['A#MIN', '3A'], ['BBMINOR', '3A'], ['A#MINOR', '3A'], ['8M', '3A'],
  ['FM', '4A'], ['FMIN', '4A'], ['FMINOR', '4A'], ['9M', '4A'],
  ['CM', '5A'], ['CMIN', '5A'], ['CMINOR', '5A'], ['10M', '5A'],
  ['GM', '6A'], ['GMIN', '6A'], ['GMINOR', '6A'], ['11M', '6A'],
  ['DM', '7A'], ['DMIN', '7A'], ['DMINOR', '7A'], ['12M', '7A'],
  ['AM', '8A'], ['AMIN', '8A'], ['AMINOR', '8A'], ['1M', '8A'],
  ['EM', '9A'], ['EMIN', '9A'], ['EMINOR', '9A'], ['2M', '9A'],
  ['BM', '10A'], ['BMIN', '10A'], ['BMINOR', '10A'], ['3M', '10A'],
  ['F#M', '11A'], ['GBM', '11A'], ['F#MIN', '11A'], ['GBMIN', '11A'], ['F#MINOR', '11A'], ['GBMINOR', '11A'], ['4M', '11A'],
  ['C#M', '12A'], ['DBM', '12A'], ['C#MIN', '12A'], ['DBMIN', '12A'], ['C#MINOR', '12A'], ['DBMINOR', '12A'], ['5M', '12A'],
  // Major (B ring)
  ['B', '1B'], ['BMAJ', '1B'], ['BMAJOR', '1B'], ['CB', '1B'], ['6D', '1B'],
  ['F#', '2B'], ['GB', '2B'], ['F#MAJ', '2B'], ['GBMAJ', '2B'], ['F#MAJOR', '2B'], ['GBMAJOR', '2B'], ['7D', '2B'],
  ['DB', '3B'], ['C#', '3B'], ['DBMAJ', '3B'], ['C#MAJ', '3B'], ['DBMAJOR', '3B'], ['C#MAJOR', '3B'], ['8D', '3B'],
  ['AB', '4B'], ['G#', '4B'], ['ABMAJ', '4B'], ['G#MAJ', '4B'], ['ABMAJOR', '4B'], ['G#MAJOR', '4B'], ['9D', '4B'],
  ['EB', '5B'], ['D#', '5B'], ['EBMAJ', '5B'], ['D#MAJ', '5B'], ['EBMAJOR', '5B'], ['D#MAJOR', '5B'], ['10D', '5B'],
  ['BB', '6B'], ['A#', '6B'], ['BBMAJ', '6B'], ['A#MAJ', '6B'], ['BBMAJOR', '6B'], ['A#MAJOR', '6B'], ['11D', '6B'],
  ['F', '7B'], ['FMAJ', '7B'], ['FMAJOR', '7B'], ['12D', '7B'],
  ['C', '8B'], ['CMAJ', '8B'], ['CMAJOR', '8B'], ['1D', '8B'],
  ['G', '9B'], ['GMAJ', '9B'], ['GMAJOR', '9B'], ['2D', '9B'],
  ['D', '10B'], ['DMAJ', '10B'], ['DMAJOR', '10B'], ['3D', '10B'],
  ['A', '11B'], ['AMAJ', '11B'], ['AMAJOR', '11B'], ['4D', '11B'],
  ['E', '12B'], ['EMAJ', '12B'], ['EMAJOR', '12B'], ['5D', '12B'],
]);

/**
 * Normalize Camelot, OpenKey, or standard musical key notation into Camelot (1A..12B).
 * @param {string} raw
 * @returns {string}
 */
export function normalizeKeyToCamelot(raw) {
  if (typeof raw !== 'string') return '';
  const cleaned = raw.trim().toUpperCase().replace(/\s+/g, '');
  if (!cleaned) return '';
  const direct = CAMELOT_RE.exec(cleaned);
  if (direct) return `${Number(direct[1])}${direct[2]}`;
  return KEY_TO_CAMELOT.get(cleaned) || '';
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
