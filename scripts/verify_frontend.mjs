#!/usr/bin/env node
/**
 * Frontend Static Lint, Module Integrity, Camelot & LR4 DSP Unity Gate
 * for DJayJay SoundHub (by netdev).
 *
 * Usage:
 *   node scripts/verify_frontend.mjs
 */

import { execFileSync } from 'node:child_process';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';

const SCRIPTS_DIR = path.dirname(fileURLToPath(import.meta.url));
const REPO_ROOT = path.resolve(SCRIPTS_DIR, '..');
const STATIC_DIR = path.join(REPO_ROOT, 'web', 'static');
const JS_DIR = path.join(STATIC_DIR, 'js');

const failures = [];

function fail(msg) {
  failures.push(msg);
}

function collectJsFiles(dir) {
  const out = [];
  if (!fs.existsSync(dir)) {
    fail(`Missing JS directory: ${dir}`);
    return out;
  }
  const entries = fs.readdirSync(dir, { withFileTypes: true });
  for (const entry of entries) {
    const full = path.join(dir, entry.name);
    if (entry.isDirectory()) {
      out.push(...collectJsFiles(full));
    } else if (entry.isFile() && (entry.name.endsWith('.js') || entry.name.endsWith('.mjs'))) {
      out.push(full);
    }
  }
  return out.sort();
}

function stripJsComments(source) {
  let out = '';
  let i = 0;
  const n = source.length;
  let state = 'code';
  let escaped = false;

  while (i < n) {
    const ch = source[i];
    const next = i + 1 < n ? source[i + 1] : '';

    if (state === 'lineComment') {
      if (ch === '\n') {
        out += '\n';
        state = 'code';
      }
      i += 1;
      continue;
    }

    if (state === 'blockComment') {
      if (ch === '*' && next === '/') {
        state = 'code';
        i += 2;
      } else {
        if (ch === '\n') out += '\n';
        i += 1;
      }
      continue;
    }

    if (state === 'single' || state === 'double' || state === 'template') {
      out += ch;
      if (escaped) {
        escaped = false;
      } else if (ch === '\\') {
        escaped = true;
      } else if (
        (state === 'single' && ch === "'")
        || (state === 'double' && ch === '"')
        || (state === 'template' && ch === '`')
      ) {
        state = 'code';
      }
      i += 1;
      continue;
    }

    if (ch === '/' && next === '/') {
      state = 'lineComment';
      i += 2;
      continue;
    }
    if (ch === '/' && next === '*') {
      state = 'blockComment';
      i += 2;
      continue;
    }
    if (ch === "'") {
      state = 'single';
    } else if (ch === '"') {
      state = 'double';
    } else if (ch === '`') {
      state = 'template';
    }
    out += ch;
    i += 1;
  }
  return out;
}

function lineNumberAt(text, index) {
  let line = 1;
  for (let i = 0; i < index && i < text.length; i += 1) {
    if (text[i] === '\n') line += 1;
  }
  return line;
}

function checkSyntax(files) {
  for (const file of files) {
    const rel = path.relative(REPO_ROOT, file);
    try {
      execFileSync(process.execPath, ['--check', file], { stdio: 'pipe' });
    } catch (err) {
      const stderr = err?.stderr ? String(err.stderr).trim() : String(err);
      fail(`Syntax check failed in ${rel}: ${stderr}`);
    }
  }
}

const CDN_URL_RE = /https?:\/\/(?:fonts\.googleapis\.com|fonts\.gstatic\.com|unpkg\.com|cdnjs\.cloudflare\.com|cdn\.jsdelivr\.net|esm\.sh|cdn\.skypack\.dev|ajax\.googleapis\.com)/i;

function checkStaticSafetyAndImports(files) {
  const staticImportRe = /(?:^|[;\n])\s*(?:import|export)\s+(?:[^'"`\n;]*?\bfrom\s+)?['"]([^'"]+)['"]/gm;
  const dynamicImportRe = /\bimport\s*\(\s*['"]([^'"]+)['"]\s*\)/g;
  const forbiddenPatterns = [
    { name: 'eval(', re: /(?<![.\w$])eval\s*\(/g },
    { name: 'new Function(', re: /\bnew\s+Function\s*\(/g },
    { name: 'SharedArrayBuffer', re: /\bSharedArrayBuffer\b/g },
    { name: 'MediaRecorder', re: /\bMediaRecorder\b/g },
  ];

  for (const file of files) {
    const rel = path.relative(REPO_ROOT, file);
    const raw = fs.readFileSync(file, 'utf8');
    const code = stripJsComments(raw);

    if (CDN_URL_RE.test(raw)) {
      const m = CDN_URL_RE.exec(raw);
      fail(`External CDN URL forbidden in ${rel}:${lineNumberAt(raw, m.index)}: ${m[0]}`);
    }

    for (const pat of forbiddenPatterns) {
      pat.re.lastIndex = 0;
      let m;
      while ((m = pat.re.exec(code)) !== null) {
        fail(`Forbidden API ${pat.name} found in ${rel}:${lineNumberAt(code, m.index)}`);
      }
    }

    const specifiers = [];
    let m;
    staticImportRe.lastIndex = 0;
    while ((m = staticImportRe.exec(code)) !== null) {
      specifiers.push({ spec: m[1], line: lineNumberAt(code, m.index) });
    }
    dynamicImportRe.lastIndex = 0;
    while ((m = dynamicImportRe.exec(code)) !== null) {
      specifiers.push({ spec: m[1], line: lineNumberAt(code, m.index) });
    }

    for (const { spec, line } of specifiers) {
      if (/^https?:\/\//i.test(spec)) {
        fail(`External HTTP(S) module import forbidden in ${rel}:${line}: "${spec}"`);
        continue;
      }
      if (CDN_URL_RE.test(spec)) {
        fail(`CDN module import forbidden in ${rel}:${line}: "${spec}"`);
        continue;
      }
      if (!spec.startsWith('./') && !spec.startsWith('../') && !spec.startsWith('/')) {
        fail(`Bare non-relative module import forbidden in ${rel}:${line}: "${spec}"`);
        continue;
      }
      const cleanSpec = spec.split('?')[0].split('#')[0];
      const target = cleanSpec.startsWith('/')
        ? path.join(STATIC_DIR, cleanSpec)
        : path.resolve(path.dirname(file), cleanSpec);
      if (!fs.existsSync(target) || !fs.statSync(target).isFile()) {
        fail(`Broken ES module import in ${rel}:${line}: "${spec}" -> missing ${path.relative(REPO_ROOT, target)}`);
      }
    }
  }
}

async function checkLr4CrossoverUnity() {
  const dspPath = path.join(JS_DIR, 'dsp-stem-eq.js');
  if (!fs.existsSync(dspPath)) {
    fail(`Missing ${path.relative(REPO_ROOT, dspPath)}`);
    return;
  }

  let mod;
  try {
    mod = await import(pathToFileURL(dspPath).href);
  } catch (err) {
    fail(`Failed to import dsp-stem-eq.js: ${err?.message || err}`);
    return;
  }

  if (typeof mod.lr4CrossoverCoeffs !== 'function') {
    fail('dsp-stem-eq.js must export lr4CrossoverCoeffs(sampleRate, lowFreq, highFreq)');
    return;
  }

  const sampleRates = [48000, 44100];
  const freqs = [];
  const steps = 250;
  for (let i = 0; i <= steps; i += 1) {
    const f = 20 * Math.pow(20000 / 20, i / steps);
    freqs.push(f);
  }
  for (const critical of [20, 60, 125, 250, 500, 1000, 2500, 5000, 10000, 16000, 18000, 20000]) {
    freqs.push(critical);
  }

  for (const sr of sampleRates) {
    const coeffs = mod.lr4CrossoverCoeffs(sr, 250, 2500);
    if (!coeffs || typeof coeffs.evaluateSumMagnitudeDb !== 'function') {
      fail(`lr4CrossoverCoeffs(${sr}) did not return evaluateSumMagnitudeDb`);
      return;
    }
    let maxDevDb = 0;
    let worstFreq = 0;
    for (const f of freqs) {
      const db = coeffs.evaluateSumMagnitudeDb(f, { low: 1, mid: 1, high: 1 });
      const dev = Math.abs(db);
      if (dev > maxDevDb) {
        maxDevDb = dev;
        worstFreq = f;
      }
      if (!Number.isFinite(db) || dev >= 0.001) {
        fail(
          `LR4 crossover unity deviation >= 0.001 dB at sr=${sr} Hz, f=${f.toFixed(1)} Hz: ${db.toFixed(6)} dB`
        );
        return;
      }
    }
    console.log(
      `PASS: LR4 crossover neutral unity at sr=${sr} Hz (max |dev|=${maxDevDb.toFixed(6)} dB at ${worstFreq.toFixed(1)} Hz < 0.001 dB)`
    );
  }
}

async function checkCamelotHelper(jsFiles) {
  const candidates = [
    path.join(JS_DIR, 'camelot.js'),
    path.join(JS_DIR, 'dsp-stem-eq.js'),
    path.join(JS_DIR, 'crate-dialog.js'),
    path.join(JS_DIR, 'beatbox-view.js'),
    ...jsFiles,
  ];
  const seen = new Set();
  const fnNames = [
    'camelotCompatibility',
    'camelotScore',
    'camelotRelation',
    'getCamelotRelation',
    'isCamelotCompatible',
  ];

  let foundMod = null;
  let foundFnName = null;
  let foundFn = null;

  for (const file of candidates) {
    if (!fs.existsSync(file) || seen.has(file)) continue;
    seen.add(file);
    // Avoid importing browser-DOM-heavy modules that touch window/document at top-level
    const raw = fs.readFileSync(file, 'utf8');
    if (!fnNames.some((n) => raw.includes(`export function ${n}`) || raw.includes(`export const ${n}`))) {
      continue;
    }
    try {
      const mod = await import(pathToFileURL(file).href);
      for (const name of fnNames) {
        if (typeof mod[name] === 'function') {
          foundMod = path.relative(REPO_ROOT, file);
          foundFnName = name;
          foundFn = mod[name];
          break;
        }
      }
      if (foundFn) break;
    } catch (err) {
      fail(`Failed importing Camelot helper from ${path.relative(REPO_ROOT, file)}: ${err?.message || err}`);
      return;
    }
  }

  if (!foundFn) {
    fail(
      `No pure ES-exported Camelot compatibility helper found (expected export ${fnNames.join(' | ')} in web/static/js/camelot.js or helper module)`
    );
    return;
  }

  // Verify semantic properties across exact, adjacent (+/-1, wrap 12<->1), relative (A<->B), and clash (8A vs 2B)
  const exact = foundFn('8A', '8A');
  const adjPlus = foundFn('8A', '9A');
  const wrap = foundFn('12A', '1A');
  const rel = foundFn('8A', '8B');
  const clash = foundFn('8A', '2B');

  const isScoreStyle = typeof exact === 'number';
  if (isScoreStyle) {
    if (!(exact >= 0.99 && adjPlus >= 0.8 && wrap >= 0.8 && rel >= 0.8 && clash === 0)) {
      fail(
        `Camelot score sanity failed in ${foundMod}:${foundFnName}: 8A/8A=${exact}, 8A/9A=${adjPlus}, 12A/1A=${wrap}, 8A/8B=${rel}, 8A/2B=${clash}`
      );
      return;
    }
  } else {
    const exactOk = Boolean(exact && (exact === true || exact.compatible !== false || exact.score > 0 || exact.tier));
    const adjOk = Boolean(adjPlus && (adjPlus === true || adjPlus.compatible !== false || adjPlus.score > 0 || adjPlus.tier));
    const wrapOk = Boolean(wrap && (wrap === true || wrap.compatible !== false || wrap.score > 0 || wrap.tier));
    const relOk = Boolean(rel && (rel === true || rel.compatible !== false || rel.score > 0 || rel.tier));
    const clashFalse = clash === false || clash === null || clash === '' || (typeof clash === 'object' && (clash.compatible === false || clash.score === 0));
    if (!exactOk || !adjOk || !wrapOk || !relOk || !clashFalse) {
      fail(
        `Camelot relation sanity failed in ${foundMod}:${foundFnName}: exact=${JSON.stringify(exact)}, adj=${JSON.stringify(adjPlus)}, wrap=${JSON.stringify(wrap)}, rel=${JSON.stringify(rel)}, clash=${JSON.stringify(clash)}`
      );
      return;
    }
  }

  try {
    const mod = await import(pathToFileURL(path.join(JS_DIR, 'camelot.js')).href);
    if (typeof mod.normalizeKeyToCamelot !== 'function') {
      fail('camelot.js must export normalizeKeyToCamelot(raw)');
      return;
    }
    const keyCases = [
      ['Am', '8A'],
      ['A minor', '8A'],
      ['C', '8B'],
      ['F#m', '11A'],
      ['12B', '12B'],
      ['unknown-key', ''],
    ];
    for (const [raw, want] of keyCases) {
      const got = mod.normalizeKeyToCamelot(raw);
      if (got !== want) {
        fail(`normalizeKeyToCamelot(${JSON.stringify(raw)}) = ${JSON.stringify(got)}, want ${JSON.stringify(want)}`);
        return;
      }
    }
  } catch (err) {
    fail(`Failed verifying normalizeKeyToCamelot: ${err?.message || err}`);
    return;
  }

  console.log(`PASS: Camelot compatibility helper verified (${foundMod} -> ${foundFnName})`);
}

async function checkDemoSynthCatalog() {
  const demoPath = path.join(JS_DIR, 'demo-synth.js');
  if (!fs.existsSync(demoPath)) {
    fail(`Missing ${path.relative(REPO_ROOT, demoPath)}`);
    return;
  }

  let mod;
  try {
    mod = await import(pathToFileURL(demoPath).href);
  } catch (err) {
    fail(`Failed to import demo-synth.js: ${err?.message || err}`);
    return;
  }

  let tracks = null;
  if (Array.isArray(mod.DEMO_TRACKS)) {
    tracks = mod.DEMO_TRACKS;
  } else if (Array.isArray(mod.demoTracks)) {
    tracks = mod.demoTracks;
  } else if (typeof mod.getDemoTracks === 'function') {
    tracks = mod.getDemoTracks();
  } else if (typeof mod.getDemoCatalog === 'function') {
    tracks = mod.getDemoCatalog();
  } else if (typeof mod.listDemoTracks === 'function') {
    tracks = mod.listDemoTracks();
  }

  if (!Array.isArray(tracks)) {
    fail('demo-synth.js must export DEMO_TRACKS (array) or getDemoTracks()/getDemoCatalog() returning 6 tracks');
    return;
  }
  if (tracks.length !== 6) {
    fail(`demo-synth.js must export exactly 6 demo tracks, found ${tracks.length}`);
    return;
  }

  const camelotRe = /^(?:[1-9]|1[0-2])[AB]$/;
  const ids = new Set();
  for (let i = 0; i < tracks.length; i += 1) {
    const t = tracks[i];
    if (!t || typeof t !== 'object') {
      fail(`demo-synth.js track[${i}] is not an object`);
      continue;
    }
    const id = t.id ?? t.slug ?? t.title;
    if (!id || ids.has(id)) {
      fail(`demo-synth.js track[${i}] has missing or duplicate id/slug: ${id}`);
    }
    ids.add(id);

    if (typeof t.title !== 'string' || !t.title.trim()) {
      fail(`demo-synth.js track[${i}] missing title`);
    }
    const bpm = Number(t.bpm);
    if (!Number.isFinite(bpm) || bpm < 55 || bpm > 210) {
      fail(`demo-synth.js track[${i}] (${t.title}) invalid BPM: ${t.bpm}`);
    }
    const key = t.key_camelot ?? t.keyCamelot ?? t.camelot ?? t.key;
    if (typeof key !== 'string' || !camelotRe.test(key.trim())) {
      fail(`demo-synth.js track[${i}] (${t.title}) invalid Camelot key: ${key}`);
    }
    const durSec = Number(t.durationSec ?? t.duration_sec ?? (Number(t.duration_ms) / 1000));
    if (!Number.isFinite(durSec) || durSec < 15) {
      fail(`demo-synth.js track[${i}] (${t.title}) missing/short duration: ${durSec}`);
    }
  }

  console.log(`PASS: demo-synth.js catalog verified (6 tracks, valid BPM 55..210 & Camelot keys)`);
}

async function main() {
  const jsFiles = collectJsFiles(JS_DIR);
  if (jsFiles.length === 0) {
    fail(`No .js/.mjs files found under ${JS_DIR}`);
  } else {
    checkSyntax(jsFiles);
    checkStaticSafetyAndImports(jsFiles);
  }

  await checkLr4CrossoverUnity();
  await checkCamelotHelper(jsFiles);
  await checkDemoSynthCatalog();

  if (failures.length > 0) {
    console.error(`\nverify_frontend.mjs FAILED (${failures.length} issue(s)):`);
    for (const msg of failures) {
      console.error(`  - ${msg}`);
    }
    process.exit(1);
  }

  console.log(
    `PASS: Verified ${jsFiles.length} JS modules (syntax, imports, CSP-safe APIs, LR4 unity <0.001 dB, Camelot, 6-track demo-synth catalog).`
  );
  process.exit(0);
}

main();
