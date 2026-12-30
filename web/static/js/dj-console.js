import { camelotRelation } from './camelot.js';
import { clamp, formatTime, h, clear, mount, scaleClass } from './dom.js';
import { icon } from './icons.js';
import { attachMomentaryPad, attachPointerDrag, createVerticalFader } from './pointer-capture.js';
import { WaveformView, OverviewStrip, JogWheelView } from './viz-canvas.js';
import { initBeatboxView } from './beatbox-view.js';

const LOOP_BEATS = [
  { label: '1/8', value: 0.125 },
  { label: '1/4', value: 0.25 },
  { label: '1/2', value: 0.5 },
  { label: '1', value: 1 },
  { label: '2', value: 2 },
  { label: '4', value: 4 },
  { label: '8', value: 8 },
  { label: '16', value: 16 },
];

const ROLL_BEATS = [
  { label: 'Roll 1/8', value: 0.125 },
  { label: 'Roll 1/4', value: 0.25 },
  { label: 'Roll 1/2', value: 0.5 },
  { label: 'Roll 1', value: 1 },
];

const JUMP_SIZES = [0.5, 1, 4, 8, 16];

const SAMPLER_PADS = [
  { id: 'kick', label: 'Kick' },
  { id: 'clap', label: 'Clap' },
  { id: 'hihat', label: 'Hi-Hat' },
  { id: 'riser', label: 'Riser' },
  { id: 'sub', label: 'Sub' },
  { id: 'rim', label: 'Rim' },
  { id: 'snare', label: 'Snare' },
  { id: 'stab', label: 'Stab' },
];

const PARTY_SFX_PADS = [
  { id: 'kick', label: 'Kick' },
  { id: 'clap', label: 'Clap' },
  { id: 'riser', label: 'Riser' },
  { id: 'stab', label: 'Stab' },
];

const FUSION_MODES = [
  { id: 'smooth', label: 'Smooth' },
  { id: 'filter', label: 'Filter' },
  { id: 'echo', label: 'Echo' },
  { id: 'cut', label: 'Cut' },
];

let rootEl = null;
let appCtx = null;

let consoleRefs = null;
let canvasControllers = [];
let cleanupFns = [];
let beatboxCleanup = null;
let meterRafId = 0;
const lastTempoAriaMs = { A: 0, B: 0 };
let selectedStemDeck = 'A';
let activeModeBuilt = null;

function effectiveMode(st) {
  const raw = st?.density || 'party';
  const isSmall = typeof window !== 'undefined' && window.innerWidth < 1024;
  if (isSmall && raw === 'pro') return 'party';
  if (raw === 'pro' || raw === 'beatbox') return raw;
  return 'party';
}

function setupRovingDefaults(toolbarEl) {
  const items = Array.from(toolbarEl.querySelectorAll('button, input'));
  items.forEach((item, i) => {
    item.tabIndex = i === 0 ? 0 : -1;
  });
  toolbarEl.addEventListener('keydown', (ev) => {
    const curItems = Array.from(toolbarEl.querySelectorAll('button:not([disabled]), input:not([disabled])'));
    if (!curItems.length) return;
    const idx = curItems.indexOf(document.activeElement);
    if (idx < 0) return;
    let nextIdx = -1;
    if (ev.key === 'ArrowRight' || ev.key === 'ArrowDown') nextIdx = (idx + 1) % curItems.length;
    else if (ev.key === 'ArrowLeft' || ev.key === 'ArrowUp') nextIdx = (idx - 1 + curItems.length) % curItems.length;
    else if (ev.key === 'Home') nextIdx = 0;
    else if (ev.key === 'End') nextIdx = curItems.length - 1;
    if (nextIdx >= 0) {
      ev.preventDefault();
      curItems.forEach((item, i) => {
        item.tabIndex = i === nextIdx ? 0 : -1;
      });
      curItems[nextIdx].focus();
    }
  });
}

function stopCanvasControllers() {
  for (const ctrl of canvasControllers) {
    try {
      ctrl.destroy();
    } catch {
      // ignore
    }
  }
  canvasControllers = [];
  for (const fn of cleanupFns) {
    try {
      fn();
    } catch {
      // ignore
    }
  }
  cleanupFns = [];
  if (beatboxCleanup) {
    try {
      beatboxCleanup();
    } catch {
      // ignore
    }
    beatboxCleanup = null;
  }
}

function stopMeterLoop() {
  if (meterRafId) {
    cancelAnimationFrame(meterRafId);
    meterRafId = 0;
  }
}

function startMeterLoop() {
  if (meterRafId || !consoleRefs || document.hidden) return;
  if (consoleRefs.mode === 'beatbox') return;

  const tick = () => {
    meterRafId = 0;
    const cur = appCtx?.store?.getState();
    if (!cur || consoleRefs?.mode === 'beatbox' || document.hidden) return;
    updateLiveReadouts();
    if (cur.decks.A.playing || cur.decks.B.playing) {
      meterRafId = requestAnimationFrame(tick);
    }
  };
  meterRafId = requestAnimationFrame(tick);
}

function readXyColors(canvas) {
  if (typeof getComputedStyle !== 'function') {
    return { line: '#6b82a6', dot: '#4fd1c5' };
  }
  const cs = getComputedStyle(canvas);
  return {
    line: cs.getPropertyValue('--border-strong').trim() || '#6b82a6',
    dot: cs.getPropertyValue('--accent').trim() || '#4fd1c5',
  };
}

function drawXyPad(canvas, x, y) {
  const ctx = canvas.getContext('2d');
  if (!ctx) return;
  const dpr = Math.min(window.devicePixelRatio || 1, 2);
  const w = Math.max(1, canvas.clientWidth || 220);
  const hPx = Math.max(1, canvas.clientHeight || 88);
  if (canvas.width !== Math.floor(w * dpr) || canvas.height !== Math.floor(hPx * dpr)) {
    canvas.width = Math.floor(w * dpr);
    canvas.height = Math.floor(hPx * dpr);
  }
  const pal = readXyColors(canvas);
  ctx.save();
  ctx.scale(dpr, dpr);
  ctx.clearRect(0, 0, w, hPx);

  const px = clamp(x, 0, 1) * w;
  const py = (1 - clamp(y, 0, 1)) * hPx;

  ctx.strokeStyle = pal.line;
  ctx.globalAlpha = 0.55;
  ctx.lineWidth = 1;
  ctx.beginPath();
  ctx.moveTo(px, 0);
  ctx.lineTo(px, hPx);
  ctx.moveTo(0, py);
  ctx.lineTo(w, py);
  ctx.stroke();

  ctx.globalAlpha = 1;
  ctx.fillStyle = pal.dot;
  ctx.beginPath();
  ctx.arc(px, py, 6, 0, Math.PI * 2);
  ctx.fill();
  ctx.restore();
}

function crossfaderValueText(v) {
  const n = clamp(Number(v) || 0, 0, 1);
  if (n <= 0.05) return 'Full Deck A';
  if (n >= 0.95) return 'Full Deck B';
  if (Math.abs(n - 0.5) <= 0.05) return 'Center blend';
  const pctB = Math.round(n * 100);
  return `${100 - pctB} percent Deck A, ${pctB} percent Deck B`;
}

function createXyPadWidget(getDeckId) {
  const engine = appCtx.engine;
  const fxState = { x: 0.35, y: 0.5, wet: 0 };
  const suffix = String(getDeckId() || 'a').toLowerCase();

  const xyCanvas = h('canvas', {
    class: 'xy-pad-canvas',
    role: 'img',
    width: '240',
    height: '88',
    'aria-label': `Deck ${getDeckId()} delay and tone XY FX pad`,
  });

  const fxXId = `fx-x-${suffix}`;
  const fxYId = `fx-y-${suffix}`;
  const fxWetId = `fx-wet-${suffix}`;
  const fxXSlider = h('input', {
    id: fxXId,
    type: 'range',
    class: 'range-touch',
    min: '0',
    max: '1',
    step: '0.01',
    value: String(fxState.x),
    'aria-label': `Deck ${getDeckId()} FX delay time`,
    'aria-valuetext': `${Math.round(fxState.x * 100)} percent`,
  });
  const fxYSlider = h('input', {
    id: fxYId,
    type: 'range',
    class: 'range-touch',
    min: '0',
    max: '1',
    step: '0.01',
    value: String(fxState.y),
    'aria-label': `Deck ${getDeckId()} FX bandpass tone`,
    'aria-valuetext': `${Math.round(fxState.y * 100)} percent`,
  });
  const fxWetSlider = h('input', {
    id: fxWetId,
    type: 'range',
    class: 'range-touch',
    min: '0',
    max: '1',
    step: '0.01',
    value: String(fxState.wet),
    'aria-label': `Deck ${getDeckId()} FX wet mix`,
    'aria-valuetext': `${Math.round(fxState.wet * 100)} percent`,
  });

  function applyFx(x, y, wet) {
    fxState.x = clamp(x, 0, 1);
    fxState.y = clamp(y, 0, 1);
    fxState.wet = clamp(wet, 0, 1);
    fxXSlider.value = String(fxState.x);
    fxYSlider.value = String(fxState.y);
    fxWetSlider.value = String(fxState.wet);
    fxXSlider.setAttribute('aria-valuetext', `${Math.round(fxState.x * 100)} percent`);
    fxYSlider.setAttribute('aria-valuetext', `${Math.round(fxState.y * 100)} percent`);
    fxWetSlider.setAttribute('aria-valuetext', `${Math.round(fxState.wet * 100)} percent`);
    engine.setFX(getDeckId(), fxState.x, fxState.y, fxState.wet);
    drawXyPad(xyCanvas, fxState.x, fxState.y);
  }

  const detach = attachPointerDrag(xyCanvas, {
    onMove: (ev) => {
      const rect = xyCanvas.getBoundingClientRect();
      const nx = clamp((ev.clientX - rect.left) / Math.max(1, rect.width), 0, 1);
      const ny = clamp(1 - (ev.clientY - rect.top) / Math.max(1, rect.height), 0, 1);
      const nextWet = fxState.wet < 0.05 ? 0.65 : fxState.wet;
      applyFx(nx, ny, nextWet);
    },
  });
  cleanupFns.push(detach);

  const onTheme = () => drawXyPad(xyCanvas, fxState.x, fxState.y);
  window.addEventListener('themechange', onTheme);
  cleanupFns.push(() => window.removeEventListener('themechange', onTheme));

  fxXSlider.addEventListener('input', (ev) => applyFx(Number(ev.target.value), fxState.y, fxState.wet));
  fxYSlider.addEventListener('input', (ev) => applyFx(fxState.x, Number(ev.target.value), fxState.wet));
  fxWetSlider.addEventListener('input', (ev) => applyFx(fxState.x, fxState.y, Number(ev.target.value)));

  requestAnimationFrame(() => drawXyPad(xyCanvas, fxState.x, fxState.y));

  return h('div', { class: 'xy-pad-well' }, [
    h('div', { class: 'control-label' }, [h('span', null, 'FX XY Pad (Delay / Tone)'), h('span', null, 'Wet')]),
    xyCanvas,
    h('div', { class: 'mixer-eq-grid' }, [
      h('div', { class: 'control-pair' }, [h('label', { class: 'control-label', for: fxXId }, 'X Delay'), fxXSlider]),
      h('div', { class: 'control-pair' }, [h('label', { class: 'control-label', for: fxYId }, 'Y Tone'), fxYSlider]),
    ]),
    h('div', { class: 'control-pair' }, [h('label', { class: 'control-label', for: fxWetId }, 'FX Wet'), fxWetSlider]),
  ]);
}

function updateSourceBadge(badgeEl, stateDeck, engDeck) {
  const reason = stateDeck.playableReason || stateDeck.track?.playable_reason || '';
  const src = stateDeck.track?.source || '';
  if (stateDeck.error === 'drm_m4p' || reason === 'drm_m4p') {
    badgeEl.textContent = 'M4P DRM';
    badgeEl.className = 'badge badge-alert';
  } else if (src === 'demo' || reason === 'demo_synth') {
    badgeEl.textContent = 'Demo';
    badgeEl.className = 'badge badge-info';
  } else if (src === 'audius') {
    badgeEl.textContent = 'Audius';
    badgeEl.className = 'badge badge-live';
  } else if (src === 'subsonic') {
    badgeEl.textContent = 'Media Server';
    badgeEl.className = 'badge badge-live';
  } else if (src === 'dlna') {
    badgeEl.textContent = 'LAN DLNA';
    badgeEl.className = 'badge badge-live';
  } else if (src === 'preview' || reason === 'preview_30s') {
    badgeEl.textContent = '30s Preview';
    badgeEl.className = 'badge badge-info';
  } else if (src === 'local_file') {
    badgeEl.textContent = 'Local';
    badgeEl.className = 'badge badge-live';
  } else if (reason === 'transcode') {
    badgeEl.textContent = stateDeck.loading ? 'Transcoding...' : 'Transcode';
    badgeEl.className = 'badge badge-info';
  } else if (engDeck.track) {
    badgeEl.textContent = 'Library';
    badgeEl.className = 'badge badge-live';
  } else {
    badgeEl.textContent = 'Empty';
    badgeEl.className = 'badge';
  }
}

/* ============================================================
   PARTY MODE: Lightweight, Mobile-First 2-Deck Automated Booth
   ============================================================ */

function createPartyDeckPanel(deckId) {
  const isB = deckId === 'B';
  const engine = appCtx.engine;
  const panel = h('section', {
    class: `deck-panel party-deck-panel ${isB ? 'deck-b' : 'deck-a'}`,
    'aria-label': `Party Deck ${deckId}`,
  });

  const glyphEl = h('span', { class: 'deck-glyph' }, deckId);
  const titleEl = h('h3', { class: 'deck-track-title' }, 'No track loaded');
  const artistEl = h('p', { class: 'deck-track-artist' }, 'Tap Load to pick streaming or local music');
  const reasonBadge = h('span', { class: 'badge' }, 'Empty');
  const bpmEl = h('span', { class: 'deck-bpm tabular' }, '120 BPM');
  const timeEl = h('span', { class: 'deck-submeta tabular' }, '0:00');

  const loadBtn = h('button', {
    type: 'button',
    class: 'btn btn-primary btn-sm',
    dataset: { action: `open-crate-${deckId.toLowerCase()}` },
    'aria-label': `Load track to Deck ${deckId}`,
    onClick: () => appCtx.openCrate({ targetDeck: deckId }),
  }, [icon('search', 14), 'Load']);

  const header = h('div', { class: 'deck-header' }, [
    h('div', { class: 'deck-title-wrap' }, [
      glyphEl,
      h('div', { class: 'deck-meta' }, [
        titleEl,
        artistEl,
        h('div', { class: 'row-actions' }, [reasonBadge, bpmEl, timeEl]),
      ]),
    ]),
    loadBtn,
  ]);

  const demoPairBtn = h('button', {
    type: 'button',
    class: 'btn btn-secondary btn-sm',
    dataset: { action: `load-demo-${deckId.toLowerCase()}` },
    onClick: () => appCtx.loadDemoMix(),
  }, [icon('music', 14), 'Load Demo Mix (A+B)']);

  const emptyCtaRow = h('div', { class: 'row-actions' }, [demoPairBtn]);

  const playBtn = h('button', {
    type: 'button',
    class: 'btn btn-primary',
    'aria-pressed': 'false',
    'aria-label': `Play Deck ${deckId}`,
    onClick: () => engine.togglePlay(deckId, { autoSync: appCtx.store.getState().autoSyncEnabled }),
  }, [icon('play', 16), 'Play']);

  const cueBtn = h('button', {
    type: 'button',
    class: 'btn btn-secondary',
    title: 'Jump to Auto-Cue point',
    'aria-label': `Cue Deck ${deckId}`,
    onClick: () => engine.jumpCue(deckId, 0),
  }, [icon('cue', 16), 'Cue']);

  const syncBtn = h('button', {
    type: 'button',
    class: 'btn btn-secondary',
    'aria-pressed': 'false',
    'aria-label': `Sync Deck ${deckId} BPM`,
    onClick: () => {
      engine.syncDeck(deckId);
      const st = engine.getDeckState(deckId);
      appCtx.actions.updateDeck(deckId, { sync: true, tempoPct: (st.playbackRate - 1) * 100 });
      appCtx.toast(`Deck ${deckId} synced`, 'info', 2000);
    },
  }, [icon('sync', 16), 'Sync']);

  const filterSlider = h('input', {
    type: 'range',
    class: 'range-touch',
    min: '-1',
    max: '1',
    step: '0.02',
    value: '0',
    'aria-label': `Deck ${deckId} tone filter`,
    'aria-valuetext': 'Clean tone',
    onInput: (ev) => {
      const v = Number(ev.target.value);
      engine.setFilter(deckId, v);
      filterSlider.setAttribute('aria-valuetext', v < -0.1 ? 'Bass cut' : v > 0.1 ? 'Bright sweep' : 'Clean tone');
    },
  });

  const controls = h('div', { class: 'party-deck-controls' }, [
    playBtn,
    cueBtn,
    syncBtn,
    h('div', { class: 'party-filter-wrap' }, [
      h('span', { class: 'control-label' }, 'Tone Filter'),
      filterSlider,
    ]),
  ]);

  mount(panel, header, emptyCtaRow, controls);

  return {
    panel,
    titleEl,
    artistEl,
    reasonBadge,
    bpmEl,
    timeEl,
    emptyCtaRow,
    playBtn,
    syncBtn,
    filterSlider,
  };
}

function createPartyMixerColumn() {
  const engine = appCtx.engine;
  const col = h('aside', { class: 'mixer-column party-desktop-mixer', 'aria-label': 'Party Mixer' });

  const fadeToABtn = h('button', {
    type: 'button',
    class: 'btn btn-primary btn-sm',
    'aria-pressed': 'false',
    'aria-label': 'Fade A (4 seconds)',
    onClick: () => triggerAutoFade('A'),
  }, [icon('arrowLeft', 14), 'Fade A']);

  const fusionSelect = h('select', {
    class: 'select-ctrl',
    'aria-label': 'Crossfader Fusion mode',
    onChange: (ev) => {
      engine.setCrossfaderMode(ev.target.value);
      appCtx.actions.setCrossfaderMode(ev.target.value);
    },
  }, FUSION_MODES.map((m) => h('option', { value: m.id }, `Mix: ${m.label}`)));

  const fadeToBBtn = h('button', {
    type: 'button',
    class: 'btn btn-primary btn-sm',
    'aria-pressed': 'false',
    'aria-label': 'Fade B (4 seconds)',
    onClick: () => triggerAutoFade('B'),
  }, ['Fade B', icon('arrowRight', 14)]);

  const initXf = appCtx.store.getState().crossfader ?? 0.5;
  const crossfaderInput = h('input', {
    type: 'range',
    class: 'crossfader range-touch',
    dataset: { crossfader: 'true' },
    min: '0',
    max: '1',
    step: '0.005',
    value: String(initXf),
    'aria-label': 'Party crossfader A to B',
    'aria-valuetext': crossfaderValueText(initXf),
    onInput: (ev) => {
      engine.cancelAutoFade();
      appCtx.actions.setAutoFadeActive(null);
      const v = Number(ev.target.value);
      crossfaderInput.setAttribute('aria-valuetext', crossfaderValueText(v));
      engine.setCrossfader(v);
      appCtx.actions.setCrossfader(v);
    },
  });

  const initMaster = appCtx.store.getState().masterVolume ?? 0.85;
  const masterSlider = h('input', {
    id: 'party-master-volume',
    type: 'range',
    class: 'range-touch',
    min: '0',
    max: '1.2',
    step: '0.01',
    value: String(initMaster),
    'aria-label': 'Master output volume',
    'aria-valuetext': `${Math.round(initMaster * 100)} percent`,
    onInput: (ev) => {
      const v = Number(ev.target.value);
      masterSlider.setAttribute('aria-valuetext', `${Math.round(v * 100)} percent`);
      engine.setMasterGain(v);
      appCtx.actions.setMasterVolume(v);
    },
  });

  const sfxGrid = h('div', { class: 'party-sfx-grid' });
  for (const pad of PARTY_SFX_PADS) {
    sfxGrid.appendChild(h('button', {
      type: 'button',
      class: 'pad-btn',
      'aria-label': `Trigger ${pad.label} sound effect`,
      onClick: async () => {
        await engine.resume();
        engine.getSampler().trigger(pad.id, 0.85);
      },
    }, pad.label));
  }

  mount(col, [
    h('div', { class: 'panel-card-head' }, [
      h('h3', { class: 'panel-card-title' }, 'Party Mix'),
      fusionSelect,
    ]),
    h('div', { class: 'party-fade-row' }, [fadeToABtn, h('span', { class: 'badge' }, '4s Auto'), fadeToBBtn]),
    h('div', { class: 'crossfader-box' }, [
      h('div', { class: 'control-label' }, [h('span', null, 'Deck A'), h('span', null, 'Crossfader'), h('span', null, 'Deck B')]),
      crossfaderInput,
    ]),
    h('div', { class: 'control-pair' }, [
      h('label', { class: 'control-label', for: 'party-master-volume' }, 'Master Volume'),
      masterSlider,
    ]),
    h('div', { class: 'party-sfx-panel' }, [
      h('span', { class: 'control-label' }, 'Quick SFX'),
      sfxGrid,
    ]),
  ]);

  return {
    col,
    fadeToABtn,
    fadeToBBtn,
    crossfaderInput,
    fusionSelect,
    masterSlider,
  };
}

async function triggerAutoFade(targetDeck) {
  const engine = appCtx.engine;
  const st = appCtx.store.getState();
  if (!st.decks[targetDeck]?.track) {
    appCtx.openCrate({ targetDeck });
    appCtx.toast(`Pick a track for Deck ${targetDeck} first`, 'info');
    return;
  }
  appCtx.actions.setAutoFadeActive(targetDeck);
  try {
    await engine.autoFadeTo(targetDeck, 4.0, (v) => {
      appCtx.actions.setCrossfader(v);
    });
  } catch (err) {
    appCtx.toast(err.message || 'Fade failed', 'alert');
  } finally {
    appCtx.actions.setAutoFadeActive(null);
  }
}

/* ============================================================
   PRO MODE: Full Desktop & Large Tablet Booth
   ============================================================ */

function createProDeckPanel(deckId) {
  const isB = deckId === 'B';
  const engine = appCtx.engine;
  const panel = h('section', { class: `deck-panel ${isB ? 'deck-b' : 'deck-a'}`, 'aria-label': `Deck ${deckId}` });

  const glyphEl = h('span', { class: 'deck-glyph' }, deckId);
  const titleEl = h('h3', { class: 'deck-track-title' }, 'No track loaded');
  const artistEl = h('p', { class: 'deck-track-artist' }, 'Load Streaming, Media Server, or Local Crate');
  const provenanceBadge = h('span', { class: 'badge' }, 'EST');
  const reasonBadge = h('span', { class: 'badge' }, 'Empty');
  const trimBadge = h('span', { class: 'badge tabular' }, 'Trim: 0.0 dB');
  const bpmEl = h('div', { class: 'deck-bpm tabular' }, '120.0 BPM');
  const timeEl = h('div', { class: 'deck-submeta tabular' }, '0:00 / -0:00');
  const keyEl = h('span', { class: 'badge' }, 'Key: --');

  const quickLoadBtn = h(
    'button',
    {
      type: 'button',
      class: 'btn btn-primary btn-sm',
      onClick: () => appCtx.openCrate({ targetDeck: deckId }),
    },
    [icon('search', 14), `Load ${deckId}`],
  );

  const quickDemoBtn = h(
    'button',
    {
      type: 'button',
      class: 'btn btn-secondary btn-sm',
      dataset: { action: `load-demo-${deckId.toLowerCase()}` },
      onClick: () => appCtx.loadDemoTrackToDeck(deckId),
    },
    [icon('music', 14), `Demo ${deckId}`],
  );

  const emptyCtaRow = h('div', { class: 'row-actions' }, [quickLoadBtn, quickDemoBtn]);

  const header = h('div', { class: 'deck-header' }, [
    h('div', { class: 'deck-title-wrap' }, [
      glyphEl,
      h('div', { class: 'deck-meta' }, [
        titleEl,
        artistEl,
        h('div', { class: 'row-actions' }, [provenanceBadge, reasonBadge, keyEl, trimBadge]),
      ]),
    ]),
    h('div', { class: 'deck-readout' }, [bpmEl, timeEl]),
  ]);

  const jogCanvas = h('canvas', {
    class: 'jog-surface',
    role: 'img',
    width: '118',
    height: '118',
    'aria-label': `Deck ${deckId} jog wheel`,
  });
  let wasPlayingBeforeScrub = false;
  const jogCtrl = new JogWheelView(jogCanvas, {
    deckId,
    getPlayheadSec: () => engine.getPlayheadSec(deckId),
    getDurationSec: () => engine.getDeckState(deckId).durationSec,
    getTrackMeta: () => engine.getDeckState(deckId),
    isPlaying: () => engine.isPlaying(deckId),
    onScrubStart: () => {
      wasPlayingBeforeScrub = engine.isPlaying(deckId);
      if (wasPlayingBeforeScrub) engine.pause(deckId);
    },
    onScrubDelta: (deltaSec) => {
      const next = clamp(engine.getPlayheadSec(deckId) + deltaSec, 0, engine.getDeckState(deckId).durationSec || 86400);
      engine.seek(deckId, next, { preserveSlip: true });
    },
    onScrubEnd: () => {
      if (wasPlayingBeforeScrub) engine.play(deckId);
    },
    onPitchBend: (bendRatio) => engine.setPitchBend(deckId, bendRatio),
  });
  canvasControllers.push(jogCtrl);

  const playBtn = h('button', {
    type: 'button',
    class: 'btn btn-primary',
    'aria-pressed': 'false',
    'aria-label': `Play Deck ${deckId}`,
    onClick: () => engine.togglePlay(deckId),
  }, [icon('play', 16), 'Play']);

  const cueBtn = h('button', {
    type: 'button',
    class: 'btn btn-secondary',
    'aria-label': `Cue Deck ${deckId}`,
    onClick: () => engine.jumpCue(deckId, 0),
  }, [icon('cue', 16), 'Cue']);

  const syncBtn = h('button', {
    type: 'button',
    class: 'btn btn-secondary',
    'aria-pressed': 'false',
    'aria-label': `Sync Deck ${deckId} BPM`,
    onClick: () => {
      engine.syncDeck(deckId);
      const st = engine.getDeckState(deckId);
      appCtx.actions.updateDeck(deckId, { sync: true, tempoPct: (st.playbackRate - 1) * 100 });
      appCtx.announce(`Deck ${deckId} synced`);
    },
  }, [icon('sync', 16), 'Sync']);

  const slipBtn = h('button', {
    type: 'button',
    class: 'btn btn-ghost btn-sm',
    'aria-pressed': 'false',
    'aria-label': `Slip mode Deck ${deckId}`,
    onClick: () => engine.setSlip(deckId, !engine.getDeckState(deckId).slipActive),
  }, [icon('slip', 14), 'Slip']);

  const quantizeBtn = h('button', {
    type: 'button',
    class: 'btn btn-primary btn-sm',
    'aria-pressed': 'true',
    'aria-label': `Quantize Deck ${deckId}`,
    onClick: () => engine.setQuantize(deckId, !engine.getDeckState(deckId).quantize),
  }, [icon('quantize', 14), 'Quantize']);

  const keyLockBtn = h('button', {
    type: 'button',
    class: 'btn btn-ghost btn-sm',
    'aria-pressed': 'false',
    'aria-label': `Key lock Deck ${deckId}`,
    onClick: () => engine.setKeyLock(deckId, !engine.getDeckState(deckId).keyLock),
  }, [icon('music', 14), 'Key lock']);

  const lockBtn = h('button', {
    type: 'button',
    class: 'btn btn-ghost btn-sm',
    'aria-pressed': 'false',
    'aria-label': `Lock Deck ${deckId}`,
    title: 'Prevent accidental track overwrite on this deck',
    onClick: () => {
      const cur = Boolean(appCtx.store.getState().decks[deckId]?.deckLock);
      appCtx.actions.updateDeck(deckId, { deckLock: !cur });
    },
  }, [icon('unlock', 14), 'Lock']);

  const ejectBtn = h('button', {
    type: 'button',
    class: 'btn btn-ghost btn-sm',
    'aria-label': `Eject Deck ${deckId}`,
    onClick: () => {
      if (appCtx.store.getState().decks[deckId]?.deckLock) {
        appCtx.toast(`Deck ${deckId} is locked. Unlock before ejecting.`, 'alert');
        return;
      }
      engine.ejectDeck(deckId);
      appCtx.actions.updateDeck(deckId, {
        track: null,
        trackId: null,
        source: 'none',
        title: 'No track loaded',
        artist: 'Load Streaming, Media Server, or Local Crate',
        playing: false,
        error: null,
        playableReason: 'native',
      });
    },
  }, 'Eject');

  const transportWrap = h('div', { class: 'deck-transport' }, [
    cueBtn,
    playBtn,
    syncBtn,
    slipBtn,
    quantizeBtn,
    keyLockBtn,
    lockBtn,
    ejectBtn,
  ]);

  const platterRow = h('div', { class: 'deck-platter-row' }, [
    h('div', { class: 'jog-well' }, jogCanvas),
    transportWrap,
  ]);

  const jumpSizeSelect = h(
    'select',
    {
      class: 'select-ctrl',
      'aria-label': `Deck ${deckId} beat jump size`,
      onChange: (ev) => engine.setBeatJumpSize(deckId, Number(ev.target.value)),
    },
    JUMP_SIZES.map((sz) => h('option', { value: String(sz), selected: sz === 4 }, `${sz} beats`)),
  );

  const tempoLabel = h('span', { class: 'tabular' }, '0.0%');
  const tempoSlider = h('input', {
    type: 'range',
    class: 'range-touch',
    min: '0.84',
    max: '1.16',
    step: '0.001',
    value: '1',
    'aria-label': `Deck ${deckId} tempo`,
    'aria-valuetext': '0.0 percent, 120.0 BPM',
    onInput: (ev) => {
      const rate = Number(ev.target.value);
      engine.setTempo(deckId, rate);
      const pct = (rate - 1) * 100;
      tempoLabel.textContent = `${pct >= 0 ? '+' : ''}${pct.toFixed(1)}%`;
      const now = performance.now();
      if (now - lastTempoAriaMs[deckId] >= 1000) {
        lastTempoAriaMs[deckId] = now;
        const st = engine.getDeckState(deckId);
        tempoSlider.setAttribute('aria-valuetext', `${pct.toFixed(1)} percent, ${st.effectiveBpm} BPM`);
      }
    },
  });

  const tempoControls = h('div', { class: 'deck-section' }, [
    h('div', { class: 'control-label' }, [h('span', null, 'Tempo'), tempoLabel]),
    tempoSlider,
    h('div', { class: 'row-actions' }, [
      h('button', { type: 'button', class: 'btn btn-ghost btn-sm', 'aria-label': `Deck ${deckId} Jump -`, onClick: () => engine.beatJump(deckId, -engine.getDeckState(deckId).beatJumpBeats) }, 'Jump -'),
      jumpSizeSelect,
      h('button', { type: 'button', class: 'btn btn-ghost btn-sm', 'aria-label': `Deck ${deckId} Jump +`, onClick: () => engine.beatJump(deckId, engine.getDeckState(deckId).beatJumpBeats) }, 'Jump +'),
    ]),
    h('div', { class: 'row-actions' }, [
      h('button', {
        type: 'button',
        class: 'btn btn-secondary btn-sm',
        'aria-label': `Deck ${deckId} Tap BPM`,
        onClick: () => {
          const bpm = engine.tapTempo(deckId);
          appCtx.actions.updateDeck(deckId, { bpm, effectiveBpm: bpm });
        },
      }, 'Tap BPM'),
      h('button', { type: 'button', class: 'btn btn-ghost btn-sm', 'aria-label': `Deck ${deckId} halve BPM /2`, onClick: () => engine.flipBpmOctave(deckId, 0.5) }, '/2'),
      h('button', { type: 'button', class: 'btn btn-ghost btn-sm', 'aria-label': `Deck ${deckId} double BPM x2`, onClick: () => engine.flipBpmOctave(deckId, 2) }, 'x2'),
      h('button', { type: 'button', class: 'btn btn-ghost btn-sm', 'aria-label': `Deck ${deckId} beatgrid -10ms`, onClick: () => engine.nudgeBeatgrid(deckId, -10) }, '-10ms'),
      h('button', { type: 'button', class: 'btn btn-ghost btn-sm', 'aria-label': `Deck ${deckId} beatgrid +10ms`, onClick: () => engine.nudgeBeatgrid(deckId, 10) }, '+10ms'),
    ]),
  ]);

  let cueClearMode = false;
  const cueClearBtn = h('button', {
    type: 'button',
    class: 'btn btn-ghost btn-sm',
    'aria-pressed': 'false',
    'aria-label': `Clear cue Deck ${deckId}`,
    onClick: () => {
      cueClearMode = !cueClearMode;
      cueClearBtn.setAttribute('aria-pressed', cueClearMode ? 'true' : 'false');
      cueClearBtn.className = cueClearMode ? 'btn btn-danger btn-sm' : 'btn btn-ghost btn-sm';
    },
  }, 'Clear cue');

  const cuePads = [];
  const cueToolbar = h('div', {
    class: 'pad-toolbar',
    role: 'toolbar',
    'aria-label': `Deck ${deckId} hot cues`,
  });
  for (let i = 0; i < 8; i += 1) {
    const padBtn = h('button', {
      type: 'button',
      class: 'pad-btn',
      'aria-pressed': 'false',
      'aria-label': `Deck ${deckId} Cue ${i + 1}`,
      onClick: () => {
        if (cueClearMode) {
          engine.clearCue(deckId, i);
          cueClearMode = false;
          cueClearBtn.setAttribute('aria-pressed', 'false');
          cueClearBtn.className = 'btn btn-ghost btn-sm';
        } else {
          engine.jumpCue(deckId, i);
        }
      },
    }, `Cue ${i + 1}`);
    cuePads.push(padBtn);
    cueToolbar.appendChild(padBtn);
  }
  setupRovingDefaults(cueToolbar);

  const loopPads = [];
  const loopToolbar = h('div', {
    class: 'pad-toolbar',
    role: 'toolbar',
    'aria-label': `Deck ${deckId} beat loops`,
  });
  for (const lb of LOOP_BEATS) {
    const loopBtn = h('button', {
      type: 'button',
      class: 'pad-btn',
      'aria-pressed': 'false',
      'aria-label': `Deck ${deckId} loop ${lb.label} beats`,
      onClick: () => engine.toggleLoop(deckId, lb.value),
    }, lb.label);
    loopPads.push({ btn: loopBtn, beats: lb.value });
    loopToolbar.appendChild(loopBtn);
  }
  setupRovingDefaults(loopToolbar);

  const rollToolbar = h('div', {
    class: 'pad-toolbar',
    role: 'toolbar',
    'aria-label': `Deck ${deckId} momentary loop rolls`,
  });
  for (const rb of ROLL_BEATS) {
    const rollBtn = h('button', {
      type: 'button',
      class: 'pad-btn',
      'aria-label': `Deck ${deckId} momentary ${rb.label} beats`,
    }, rb.label);
    const detach = attachMomentaryPad(rollBtn, {
      onPress: () => engine.startLoopRoll(deckId, rb.value),
      onRelease: () => engine.endLoopRoll(deckId),
    });
    cleanupFns.push(detach);
    rollToolbar.appendChild(rollBtn);
  }

  const xyWidget = createXyPadWidget(() => deckId);

  const perfSection = h('div', { class: 'deck-section' }, [
    h('div', { class: 'panel-card-head' }, [
      h('span', { class: 'control-label' }, 'Hot Cues (1 to 8)'),
      cueClearBtn,
    ]),
    cueToolbar,
    h('div', { class: 'panel-card-head' }, [
      h('span', { class: 'control-label' }, 'Beat Loops & Momentary Loop Roll'),
      h('button', { type: 'button', class: 'btn btn-ghost btn-sm', 'aria-label': `Deck ${deckId} Exit loop`, onClick: () => engine.clearLoop(deckId) }, 'Exit loop'),
    ]),
    loopToolbar,
    rollToolbar,
    xyWidget,
  ]);

  mount(panel, header, emptyCtaRow, platterRow, tempoControls, perfSection);

  return {
    panel,
    titleEl,
    artistEl,
    provenanceBadge,
    reasonBadge,
    trimBadge,
    keyEl,
    bpmEl,
    timeEl,
    emptyCtaRow,
    jogCanvas,
    jogCtrl,
    playBtn,
    syncBtn,
    slipBtn,
    quantizeBtn,
    keyLockBtn,
    lockBtn,
    tempoSlider,
    tempoLabel,
    cuePads,
    loopPads,
  };
}

function createProMixerColumn() {
  const engine = appCtx.engine;
  const col = h('aside', { class: 'mixer-column', 'aria-label': 'Center Mixer' });

  const eqState = {
    A: { low: 1, mid: 1, high: 1 },
    B: { low: 1, mid: 1, high: 1 },
  };

  function makeEqChannel(id) {
    const mkEqRange = (band, label) => {
      const inp = h('input', {
        type: 'range',
        class: 'range-touch',
        min: '0',
        max: '2',
        step: '0.02',
        value: '1',
        'aria-label': `Deck ${id} ${label} EQ`,
        onInput: (ev) => {
          eqState[id][band] = Number(ev.target.value);
          engine.setEQ(id, eqState[id].low, eqState[id].mid, eqState[id].high);
        },
      });
      const killBtn = h('button', {
        type: 'button',
        class: 'btn btn-ghost btn-sm',
        'aria-pressed': 'false',
        'aria-label': `Deck ${id} ${label} EQ kill`,
        onClick: () => {
          const next = eqState[id][band] < 0.05 ? 1 : 0;
          eqState[id][band] = next;
          inp.value = String(next);
          killBtn.setAttribute('aria-pressed', next === 0 ? 'true' : 'false');
          engine.setEQ(id, eqState[id].low, eqState[id].mid, eqState[id].high);
        },
      }, label);
      return h('div', { class: 'control-pair' }, [
        h('div', { class: 'control-label' }, [killBtn]),
        inp,
      ]);
    };

    const filterId = `mixer-filter-${id.toLowerCase()}`;
    const filterInp = h('input', {
      id: filterId,
      type: 'range',
      class: 'range-touch',
      min: '-1',
      max: '1',
      step: '0.01',
      value: '0',
      'aria-label': `Deck ${id} filter`,
      'aria-valuetext': 'Clean tone',
      onInput: (ev) => {
        const v = Number(ev.target.value);
        filterInp.setAttribute('aria-valuetext', v < -0.1 ? 'Bass cut' : v > 0.1 ? 'Bright sweep' : 'Clean tone');
        engine.setFilter(id, v);
      },
    });

    const pflBtn = h('button', {
      type: 'button',
      class: 'btn btn-secondary btn-sm',
      'aria-pressed': 'false',
      'aria-label': `Headphone cue PFL ${id}`,
      onClick: () => engine.setPFL(id, !engine.getDeckState(id).pfl),
    }, `PFL ${id}`);

    const chanEl = h('div', { class: 'mixer-channel' }, [
      h('div', { class: 'mixer-channel-title' }, [`Deck ${id}`, pflBtn]),
      mkEqRange('high', 'High'),
      mkEqRange('mid', 'Mid'),
      mkEqRange('low', 'Low'),
      h('div', { class: 'control-pair' }, [
        h('label', { class: 'control-label', for: filterId }, 'Filter'),
        filterInp,
      ]),
    ]);
    return { chanEl, pflBtn };
  }

  const chA = makeEqChannel('A');
  const chB = makeEqChannel('B');
  const eqGrid = h('div', { class: 'mixer-eq-grid' }, [chA.chanEl, chB.chanEl]);

  const stemValues = {
    A: { vocals: 1, drums: 1, bass: 1, harmonics: 1 },
    B: { vocals: 1, drums: 1, bass: 1, harmonics: 1 },
  };
  const stemTabA = h('button', {
    type: 'button',
    class: 'chip active',
    'aria-pressed': 'true',
    'aria-label': 'Deck A stems',
    onClick: () => {
      selectedStemDeck = 'A';
      syncStemSliders();
    },
  }, 'A');
  const stemTabB = h('button', {
    type: 'button',
    class: 'chip',
    'aria-pressed': 'false',
    'aria-label': 'Deck B stems',
    onClick: () => {
      selectedStemDeck = 'B';
      syncStemSliders();
    },
  }, 'B');

  const stemSliders = {};
  const stemsGrid = h('div', { class: 'stems-grid' });
  for (const stem of [
    { key: 'vocals', label: 'Vocals' },
    { key: 'drums', label: 'Drums' },
    { key: 'bass', label: 'Bass' },
    { key: 'harmonics', label: 'Harmonics' },
  ]) {
    const valEl = h('span', { class: 'tabular' }, '100%');
    const inp = h('input', {
      type: 'range',
      class: 'range-touch',
      min: '0',
      max: '1.5',
      step: '0.02',
      value: '1',
      'aria-label': `Deck ${selectedStemDeck} stem ${stem.label}`,
      'aria-valuetext': '100 percent',
      onInput: (ev) => {
        const v = Number(ev.target.value);
        const pct = Math.round(v * 100);
        stemValues[selectedStemDeck][stem.key] = v;
        valEl.textContent = `${pct}%`;
        inp.setAttribute('aria-valuetext', `${pct} percent`);
        engine.setStem(selectedStemDeck, stem.key, v);
      },
    });
    stemSliders[stem.key] = { inp, valEl, label: stem.label };
    stemsGrid.appendChild(h('div', { class: 'stem-row' }, [
      h('div', { class: 'stem-label-row' }, [h('span', null, stem.label), valEl]),
      inp,
    ]));
  }

  function syncStemSliders() {
    stemTabA.className = selectedStemDeck === 'A' ? 'chip active' : 'chip';
    stemTabA.setAttribute('aria-pressed', selectedStemDeck === 'A' ? 'true' : 'false');
    stemTabB.className = selectedStemDeck === 'B' ? 'chip active' : 'chip';
    stemTabB.setAttribute('aria-pressed', selectedStemDeck === 'B' ? 'true' : 'false');
    for (const key of Object.keys(stemSliders)) {
      const v = stemValues[selectedStemDeck][key];
      const pct = Math.round(v * 100);
      stemSliders[key].inp.value = String(v);
      stemSliders[key].inp.setAttribute('aria-label', `Deck ${selectedStemDeck} stem ${stemSliders[key].label}`);
      stemSliders[key].inp.setAttribute('aria-valuetext', `${pct} percent`);
      stemSliders[key].valEl.textContent = `${pct}%`;
    }
  }

  const stemBox = h('div', { class: 'deck-section' }, [
    h('div', { class: 'panel-card-head' }, [
      h('span', { class: 'control-label' }, '4-Band Stem EQ (NM-DSP)'),
      h('div', { class: 'chip-group' }, [stemTabA, stemTabB]),
    ]),
    stemsGrid,
  ]);

  const faderA = createVerticalFader({
    min: 0,
    max: 1,
    step: 0.01,
    value: 1,
    label: 'Deck A channel volume',
    deckId: 'A',
    onChange: (v) => engine.setVolume('A', v),
  });
  const faderB = createVerticalFader({
    min: 0,
    max: 1,
    step: 0.01,
    value: 1,
    label: 'Deck B channel volume',
    deckId: 'B',
    onChange: (v) => engine.setVolume('B', v),
  });

  const vuFillA = h('div', { class: 'vu-fill scale-vertical scale-0' });
  const vuFillB = h('div', { class: 'vu-fill scale-vertical scale-0' });

  const fadersRow = h('div', { class: 'mixer-faders-row' }, [
    faderA.el,
    h('div', { class: 'vu-pair', 'aria-live': 'off', 'aria-label': 'Deck A and B level meters' }, [
      h('div', { class: 'vu-meter' }, vuFillA),
      h('div', { class: 'vu-meter' }, vuFillB),
    ]),
    faderB.el,
  ]);

  const initProXf = appCtx.store.getState().crossfader ?? 0.5;
  const crossfaderInput = h('input', {
    type: 'range',
    class: 'crossfader range-touch',
    dataset: { crossfader: 'true' },
    min: '0',
    max: '1',
    step: '0.005',
    value: String(initProXf),
    'aria-label': 'Crossfader A to B',
    'aria-valuetext': crossfaderValueText(initProXf),
    onInput: (ev) => {
      engine.cancelAutoFade();
      const v = Number(ev.target.value);
      crossfaderInput.setAttribute('aria-valuetext', crossfaderValueText(v));
      engine.setCrossfader(v);
      appCtx.actions.setCrossfader(v);
    },
  });
  const fusionSelect = h(
    'select',
    {
      class: 'select-ctrl',
      'aria-label': 'Crossfader Fusion mode',
      onChange: (ev) => {
        engine.setCrossfaderMode(ev.target.value);
        appCtx.actions.setCrossfaderMode(ev.target.value);
      },
    },
    FUSION_MODES.map((m) => h('option', { value: m.id }, `Fusion: ${m.label}`)),
  );

  const crossfaderBox = h('div', { class: 'crossfader-box' }, [
    h('div', { class: 'control-label' }, [h('span', null, 'A'), h('span', null, 'Crossfader'), h('span', null, 'B')]),
    crossfaderInput,
    fusionSelect,
  ]);

  const initProMaster = appCtx.store.getState().masterVolume ?? 0.85;
  const masterSlider = h('input', {
    type: 'range',
    class: 'range-touch',
    min: '0',
    max: '1.2',
    step: '0.01',
    value: String(initProMaster),
    'aria-label': 'Master output volume',
    'aria-valuetext': `${Math.round(initProMaster * 100)} percent`,
    onInput: (ev) => {
      const v = Number(ev.target.value);
      masterSlider.setAttribute('aria-valuetext', `${Math.round(v * 100)} percent`);
      engine.setMasterGain(v);
      appCtx.actions.setMasterVolume(v);
    },
  });
  const limiterFill = h('div', { class: 'bar-fill scale-0' });
  const limiterGrEl = h('span', { class: 'tabular' }, 'GR: 0.0 dB');

  const lufsTargetBtn = h('button', {
    type: 'button',
    class: 'btn btn-ghost btn-sm',
    'aria-pressed': appCtx.store.getState().autoGainTargetLufs === -9 ? 'true' : 'false',
    onClick: () => {
      const cur = appCtx.store.getState().autoGainTargetLufs;
      const next = cur === -14 ? -9 : -14;
      lufsTargetBtn.setAttribute('aria-pressed', next === -9 ? 'true' : 'false');
      engine.setAutoGainTargetLufs(next);
      appCtx.actions.setAutoGainTargetLufs(next);
    },
  }, 'Target: -14 LUFS');

  const masterBox = h('div', { class: 'control-pair' }, [
    h('div', { class: 'control-label' }, [h('span', null, 'Master Limiter (-0.3 dBFS)'), limiterGrEl]),
    masterSlider,
    h('div', { class: 'bar-track', 'aria-live': 'off', 'aria-label': 'Master limiter output level' }, limiterFill),
    lufsTargetBtn,
  ]);

  mount(col, eqGrid, stemBox, fadersRow, crossfaderBox, masterBox);

  return {
    col,
    pflA: chA.pflBtn,
    pflB: chB.pflBtn,
    vuFillA,
    vuFillB,
    crossfaderInput,
    fusionSelect,
    masterSlider,
    limiterFill,
    limiterGrEl,
    lufsTargetBtn,
  };
}

function buildWaveformLane(mode) {
  const engine = appCtx.engine;
  const waveCanvasA = h('canvas', { class: 'waveform-canvas', role: 'img', 'aria-label': 'Deck A scrolling waveform' });
  const overCanvasA = h('canvas', { class: 'waveform-overview', role: 'img', 'aria-label': 'Deck A full-track overview' });
  const waveCtrlA = new WaveformView(waveCanvasA, {
    deckId: 'A',
    windowSec: appCtx.store.getState().waveZoomSec || 8,
    getPlayheadSec: () => engine.getPlayheadSec('A'),
    getDurationSec: () => engine.getDeckState('A').durationSec,
    getPeaks: () => engine.getZoomedPeaks('A'),
    getCues: () => engine.getCues('A'),
    getLoop: () => engine.getLoop('A'),
    getTrackMeta: () => engine.getDeckState('A'),
    isPlaying: () => engine.isPlaying('A'),
    onSeek: (sec) => engine.seek('A', sec),
  });
  const overCtrlA = new OverviewStrip(overCanvasA, {
    deckId: 'A',
    getPlayheadSec: () => engine.getPlayheadSec('A'),
    getDurationSec: () => engine.getDeckState('A').durationSec,
    getPeaks: () => engine.getZoomedPeaks('A'),
    getCues: () => engine.getCues('A'),
    getLoop: () => engine.getLoop('A'),
    getTrackMeta: () => engine.getDeckState('A'),
    isPlaying: () => engine.isPlaying('A'),
    onSeek: (sec) => engine.seek('A', sec),
  });

  const waveCanvasB = h('canvas', { class: 'waveform-canvas', role: 'img', 'aria-label': 'Deck B scrolling waveform' });
  const overCanvasB = h('canvas', { class: 'waveform-overview', role: 'img', 'aria-label': 'Deck B full-track overview' });
  const waveCtrlB = new WaveformView(waveCanvasB, {
    deckId: 'B',
    windowSec: appCtx.store.getState().waveZoomSec || 8,
    getPlayheadSec: () => engine.getPlayheadSec('B'),
    getDurationSec: () => engine.getDeckState('B').durationSec,
    getPeaks: () => engine.getZoomedPeaks('B'),
    getCues: () => engine.getCues('B'),
    getLoop: () => engine.getLoop('B'),
    getTrackMeta: () => engine.getDeckState('B'),
    isPlaying: () => engine.isPlaying('B'),
    onSeek: (sec) => engine.seek('B', sec),
  });
  const overCtrlB = new OverviewStrip(overCanvasB, {
    deckId: 'B',
    getPlayheadSec: () => engine.getPlayheadSec('B'),
    getDurationSec: () => engine.getDeckState('B').durationSec,
    getPeaks: () => engine.getZoomedPeaks('B'),
    getCues: () => engine.getCues('B'),
    getLoop: () => engine.getLoop('B'),
    getTrackMeta: () => engine.getDeckState('B'),
    isPlaying: () => engine.isPlaying('B'),
    onSeek: (sec) => engine.seek('B', sec),
  });

  canvasControllers.push(waveCtrlA, overCtrlA, waveCtrlB, overCtrlB);

  const waveBpmA = h('span', { class: 'wave-bpm-pill' }, 'A 120');
  const waveBpmB = h('span', { class: 'wave-bpm-pill' }, 'B 120');
  const waveTimeA = h('span', { class: 'wave-bpm-pill' }, '-0:00');
  const waveTimeB = h('span', { class: 'wave-bpm-pill' }, '-0:00');
  const phaseFill = h('div', { class: 'phase-meter-fill scale-10' });
  const camelotMatchBadge = h('span', { class: 'badge' }, 'Harmonic link: load A & B');

  const zoomBtns = [4, 8, 16].map((sec) => {
    const active = (appCtx.store.getState().waveZoomSec || 8) === sec;
    return h('button', {
      type: 'button',
      class: active ? 'chip active' : 'chip',
      'aria-pressed': active ? 'true' : 'false',
      'aria-label': `Waveform zoom ${sec}s`,
      dataset: { zoomSec: String(sec) },
      onClick: () => {
        appCtx.actions.setWaveZoomSec(sec);
        waveCtrlA.setWindowSec(sec);
        waveCtrlB.setWindowSec(sec);
        for (const b of zoomBtns) {
          const isAct = Number(b.dataset.zoomSec) === sec;
          b.className = isAct ? 'chip active' : 'chip';
          b.setAttribute('aria-pressed', isAct ? 'true' : 'false');
        }
      },
    }, `${sec}s`);
  });

  const waveLane = h('div', { class: 'waveform-lane', 'aria-label': 'Dual RGB beatgrid waveforms' }, [
    h('div', { class: 'waveform-lane-head' }, [
      h('span', { class: 'control-label' }, mode === 'party' ? 'Live Beat Waveforms' : 'Dual RGB Beatgrid Waveforms'),
      h('div', { class: 'row-actions' }, [...zoomBtns, camelotMatchBadge]),
    ]),
    h('div', { class: 'waveform-track-row' }, [
      h('div', { class: 'wave-deck-meta' }, [h('span', { class: 'badge badge-deck-a' }, 'A'), waveBpmA]),
      h('div', { class: 'waveform-canvas-wrap' }, waveCanvasA),
      h('div', { class: 'row-actions' }, [
        waveTimeA,
        mode === 'pro' ? h('div', { class: 'waveform-nudge-group' }, [
          h('button', { type: 'button', class: 'btn btn-ghost btn-sm', 'aria-label': 'Deck A beatgrid -10ms', onClick: () => engine.nudgeBeatgrid('A', -10) }, '-10ms'),
          h('button', { type: 'button', class: 'btn btn-ghost btn-sm', 'aria-label': 'Deck A beatgrid +10ms', onClick: () => engine.nudgeBeatgrid('A', 10) }, '+10ms'),
        ]) : null,
      ]),
    ]),
    mode === 'pro' ? overCanvasA : null,
    h('div', { class: 'beat-phase-strip' }, [
      h('span', null, 'Phase'),
      h('div', { class: 'phase-meter-track', 'aria-hidden': 'true' }, phaseFill),
      h('span', { class: 'tabular' }, 'A / B'),
    ]),
    h('div', { class: 'waveform-track-row' }, [
      h('div', { class: 'wave-deck-meta' }, [h('span', { class: 'badge badge-deck-b' }, 'B'), waveBpmB]),
      h('div', { class: 'waveform-canvas-wrap' }, waveCanvasB),
      h('div', { class: 'row-actions' }, [
        waveTimeB,
        mode === 'pro' ? h('div', { class: 'waveform-nudge-group' }, [
          h('button', { type: 'button', class: 'btn btn-ghost btn-sm', 'aria-label': 'Deck B beatgrid -10ms', onClick: () => engine.nudgeBeatgrid('B', -10) }, '-10ms'),
          h('button', { type: 'button', class: 'btn btn-ghost btn-sm', 'aria-label': 'Deck B beatgrid +10ms', onClick: () => engine.nudgeBeatgrid('B', 10) }, '+10ms'),
        ]) : null,
      ]),
    ]),
    mode === 'pro' ? overCanvasB : null,
  ]);

  return {
    waveLane,
    waveBpmA,
    waveBpmB,
    waveTimeA,
    waveTimeB,
    phaseFill,
    camelotMatchBadge,
    zoomBtns,
    waveCtrlA,
    overCtrlA,
    waveCtrlB,
    overCtrlB,
  };
}

function buildBottomMixDock() {
  const engine = appCtx.engine;
  const dockFadeA = h('button', {
    type: 'button',
    class: 'btn btn-primary btn-sm',
    'aria-pressed': 'false',
    'aria-label': 'Fade A (4 seconds)',
    onClick: () => triggerAutoFade('A'),
  }, [icon('arrowLeft', 14), 'Fade A']);

  const dockFusionBtn = h('button', {
    type: 'button',
    class: 'btn btn-secondary btn-sm',
    'aria-label': 'Crossfader fusion mode Smooth',
    onClick: () => {
      const cur = appCtx.store.getState().crossfaderMode || 'smooth';
      const idx = FUSION_MODES.findIndex((m) => m.id === cur);
      const next = FUSION_MODES[(idx + 1) % FUSION_MODES.length];
      engine.setCrossfaderMode(next.id);
      appCtx.actions.setCrossfaderMode(next.id);
    },
  }, 'Smooth');

  const dockFadeB = h('button', {
    type: 'button',
    class: 'btn btn-primary btn-sm',
    'aria-pressed': 'false',
    'aria-label': 'Fade B (4 seconds)',
    onClick: () => triggerAutoFade('B'),
  }, ['Fade B', icon('arrowRight', 14)]);

  const initDockXf = appCtx.store.getState().crossfader ?? 0.5;
  const dockCrossfader = h('input', {
    type: 'range',
    class: 'crossfader range-touch',
    dataset: { crossfader: 'true' },
    min: '0',
    max: '1',
    step: '0.005',
    value: String(initDockXf),
    'aria-label': 'Mobile bottom crossfader',
    'aria-valuetext': crossfaderValueText(initDockXf),
    onInput: (ev) => {
      engine.cancelAutoFade();
      appCtx.actions.setAutoFadeActive(null);
      const v = Number(ev.target.value);
      dockCrossfader.setAttribute('aria-valuetext', crossfaderValueText(v));
      engine.setCrossfader(v);
      appCtx.actions.setCrossfader(v);
    },
  });

  const mobileMixDock = h('aside', { class: 'mobile-mix-dock bottom-mix-dock', 'aria-label': 'Bottom thumb-zone mix dock' }, [
    h('div', { class: 'mix-dock-transport' }, [dockFadeA, dockFusionBtn, dockFadeB]),
    h('div', { class: 'mix-dock-fader-row' }, [
      h('span', { class: 'badge badge-deck-a' }, 'A'),
      dockCrossfader,
      h('span', { class: 'badge badge-deck-b' }, 'B'),
    ]),
  ]);

  return { mobileMixDock, dockFadeA, dockFadeB, dockCrossfader, dockFusionBtn };
}

function buildPartyView(shellEl) {
  const st = appCtx.store.getState();
  const engine = appCtx.engine;
  const waves = buildWaveformLane('party');
  const deckA = createPartyDeckPanel('A');
  const mixer = createPartyMixerColumn();
  const deckB = createPartyDeckPanel('B');
  const grid = h('div', { class: 'console-grid' }, [deckA.panel, mixer.col, deckB.panel]);
  const dock = buildBottomMixDock();

  const autoGainBtn = h('button', {
    type: 'button',
    class: st.autoGainEnabled ? 'chip active' : 'chip',
    'aria-pressed': st.autoGainEnabled ? 'true' : 'false',
    onClick: () => {
      const next = !appCtx.store.getState().autoGainEnabled;
      engine.setAutoGain(next);
      appCtx.actions.setAutoGainEnabled(next);
    },
  }, 'Auto-Gain');

  const autoCueBtn = h('button', {
    type: 'button',
    class: st.autoCueEnabled ? 'chip active' : 'chip',
    'aria-pressed': st.autoCueEnabled ? 'true' : 'false',
    onClick: () => {
      const next = !appCtx.store.getState().autoCueEnabled;
      engine.setAutoCue(next);
      appCtx.actions.setAutoCueEnabled(next);
    },
  }, 'Auto-Cue');

  const autoSyncBtn = h('button', {
    type: 'button',
    class: st.autoSyncEnabled ? 'chip active' : 'chip',
    'aria-pressed': st.autoSyncEnabled ? 'true' : 'false',
    onClick: () => {
      const next = !appCtx.store.getState().autoSyncEnabled;
      engine.setAutoSync(next);
      appCtx.actions.setAutoSyncEnabled(next);
    },
  }, 'Auto-Sync');

  const partyAutoStrip = h('div', {
    class: 'party-auto-strip',
    dataset: { action: 'party-auto-strip' },
  }, [
    h('span', { class: 'control-label' }, 'Smart Mix Helpers'),
    h('div', { class: 'chip-group' }, [autoGainBtn, autoCueBtn, autoSyncBtn]),
    h('button', {
      type: 'button',
      class: 'btn btn-secondary btn-sm',
      dataset: { action: 'load-demo-mix' },
      onClick: () => appCtx.loadDemoMix(),
    }, [icon('music', 14), 'Demo Mix']),
  ]);

  const stageBody = h('div', { class: 'console-stage-body' }, [grid, partyAutoStrip]);
  mount(shellEl, waves.waveLane, stageBody, dock.mobileMixDock);

  return {
    mode: 'party',
    ...waves,
    deckA,
    deckB,
    mixer,
    autoGainBtn,
    autoCueBtn,
    autoSyncBtn,
    ...dock,
  };
}

function buildProView(shellEl) {
  const st = appCtx.store.getState();
  const engine = appCtx.engine;
  const waves = buildWaveformLane('pro');
  const deckA = createProDeckPanel('A');
  const mixer = createProMixerColumn();
  const deckB = createProDeckPanel('B');
  const grid = h('div', { class: 'console-grid' }, [deckA.panel, mixer.col, deckB.panel]);
  const dock = buildBottomMixDock();

  const autoGainBtn = h('button', {
    type: 'button',
    class: engine.autoGainEnabled ? 'btn btn-primary btn-sm' : 'btn btn-secondary btn-sm',
    'aria-pressed': engine.autoGainEnabled ? 'true' : 'false',
    onClick: () => {
      const next = !engine.autoGainEnabled;
      engine.setAutoGain(next);
      appCtx.actions.setAutoGainEnabled(next);
    },
  }, 'Auto-gain');

  const midiPill = h('button', {
    type: 'button',
    class: `btn btn-ghost btn-sm${st.capabilities.midiSupported ? '' : ' hidden'}`,
    onClick: () => appCtx.toggleMidiLearn?.(),
  }, [icon('midi', 14), st.midiConnected ? `MIDI: ${st.midiName || 'Connected'}` : 'MIDI: Ready']);

  const reconnectFolderBtn = h('button', {
    type: 'button',
    class: `btn btn-secondary btn-sm${st.savedLocalFolder && !st.localFiles?.length ? '' : ' hidden'}`,
    onClick: () => appCtx.reconnectSavedFolder?.(),
  }, [icon('refresh', 14), st.savedLocalFolder?.name ? `Reconnect ${st.savedLocalFolder.name}` : 'Reconnect Folder']);

  const toolbar = h('div', { class: 'console-toolbar' }, [
    h('div', { class: 'console-toolbar-group' }, [
      h('button', {
        type: 'button',
        class: 'btn btn-primary btn-sm',
        dataset: { action: 'load-demo-mix' },
        onClick: () => appCtx.loadDemoMix(),
      }, [icon('music', 14), 'Load Demo Mix (A + B)']),
      h('button', {
        type: 'button',
        class: 'btn btn-secondary btn-sm',
        onClick: () => appCtx.openCrate(),
      }, [icon('radio', 14), 'Open Crate']),
      h('button', {
        type: 'button',
        class: 'btn btn-secondary btn-sm',
        onClick: () => appCtx.openLocalFilePicker(),
      }, [icon('upload', 14), 'Local Files']),
      reconnectFolderBtn,
    ]),
    h('div', { class: 'console-toolbar-group' }, [
      autoGainBtn,
      midiPill,
      h('button', {
        type: 'button',
        class: 'btn btn-secondary btn-sm',
        onClick: () => appCtx.actions.setDensity('beatbox'),
      }, [icon('grid', 14), 'Beatbox Studio']),
    ]),
  ]);

  const samplerToolbar = h('div', {
    class: 'pad-toolbar',
    role: 'toolbar',
    'aria-label': '8-Pad Synthesized Sampler',
  });
  for (const pad of SAMPLER_PADS) {
    samplerToolbar.appendChild(h('button', {
      type: 'button',
      class: 'pad-btn',
      onClick: async () => {
        await engine.resume();
        engine.getSampler().trigger(pad.id, 0.85);
      },
    }, pad.label));
  }
  setupRovingDefaults(samplerToolbar);

  const samplerPanel = h('section', { class: 'panel-card desktop-sampler-panel', 'aria-label': '8-Pad Synthesized Sampler' }, [
    h('div', { class: 'panel-card-head' }, [
      h('h3', { class: 'panel-card-title' }, '8-Pad Quick Sampler'),
      h('button', {
        type: 'button',
        class: 'btn btn-ghost btn-sm',
        onClick: () => appCtx.actions.setDensity('beatbox'),
      }, 'Open Full Beatbox Studio'),
    ]),
    samplerToolbar,
  ]);

  const stageBody = h('div', { class: 'console-stage-body' }, [grid, samplerPanel]);
  mount(shellEl, toolbar, waves.waveLane, stageBody, dock.mobileMixDock);

  return {
    mode: 'pro',
    ...waves,
    deckA,
    deckB,
    mixer,
    autoGainBtn,
    midiPill,
    reconnectFolderBtn,
    ...dock,
  };
}

function buildConsoleScaffold() {
  if (!rootEl || !appCtx) return;
  const st = appCtx.store.getState();
  const mode = effectiveMode(st);
  if (activeModeBuilt === mode && consoleRefs) {
    updateFromStore();
    return;
  }

  stopCanvasControllers();
  stopMeterLoop();
  clear(rootEl);
  rootEl.dataset.density = mode;

  const shell = h('div', { class: 'console-shell', dataset: { mode } });
  let modeRefs = null;

  if (mode === 'beatbox') {
    const bbHost = h('div');
    shell.appendChild(bbHost);
    rootEl.appendChild(shell);
    beatboxCleanup = initBeatboxView(bbHost, appCtx);
    modeRefs = { mode: 'beatbox', bbHost, shell };
  } else if (mode === 'pro') {
    modeRefs = buildProView(shell);
    modeRefs.shell = shell;
    rootEl.appendChild(shell);
  } else {
    modeRefs = buildPartyView(shell);
    modeRefs.shell = shell;
    rootEl.appendChild(shell);
  }

  activeModeBuilt = mode;
  consoleRefs = modeRefs;
  updateFromStore();
  startMeterLoop();
}

function updatePartyDeckView(deckRefs, stateDeck, engDeck) {
  const deckId = deckRefs.panel?.classList.contains('deck-b') ? 'B' : 'A';
  deckRefs.titleEl.textContent = stateDeck.title || engDeck.track?.title || 'No track loaded';
  deckRefs.artistEl.textContent = stateDeck.artist || engDeck.track?.artist || 'Tap Load to pick streaming or local music';
  updateSourceBadge(deckRefs.reasonBadge, stateDeck, engDeck);

  const effBpm = engDeck.track ? engDeck.effectiveBpm : (stateDeck.bpm || 120);
  deckRefs.bpmEl.textContent = `${Math.round(effBpm || 120)} BPM`;
  deckRefs.emptyCtaRow.classList.toggle('hidden', Boolean(engDeck.track || stateDeck.track));

  deckRefs.playBtn.setAttribute('aria-pressed', engDeck.playing ? 'true' : 'false');
  deckRefs.playBtn.setAttribute('aria-label', `${engDeck.playing ? 'Pause' : 'Play'} Deck ${deckId}`);
  clear(deckRefs.playBtn);
  mount(deckRefs.playBtn, [icon(engDeck.playing ? 'pause' : 'play', 16), engDeck.playing ? 'Pause' : 'Play']);
  if (deckRefs.syncBtn) {
    deckRefs.syncBtn.setAttribute('aria-pressed', stateDeck.sync ? 'true' : 'false');
  }
}

function updateProDeckView(deckRefs, stateDeck, engDeck) {
  const deckId = deckRefs.panel?.classList.contains('deck-b') ? 'B' : 'A';
  deckRefs.titleEl.textContent = stateDeck.title || engDeck.track?.title || 'No track loaded';
  deckRefs.artistEl.textContent = stateDeck.artist || engDeck.track?.artist || 'Load Streaming, Media Server, or Local Crate';

  const isMeasured = stateDeck.track?.provenance === 'measured' || engDeck.track?.provenance === 'measured';
  deckRefs.provenanceBadge.textContent = isMeasured ? 'LOCKED' : 'EST';
  deckRefs.provenanceBadge.className = isMeasured ? 'badge badge-live' : 'badge';

  updateSourceBadge(deckRefs.reasonBadge, stateDeck, engDeck);
  deckRefs.emptyCtaRow.classList.toggle('hidden', Boolean(engDeck.track || stateDeck.track));

  const effBpm = engDeck.track ? engDeck.effectiveBpm : (stateDeck.bpm || 120);
  deckRefs.bpmEl.textContent = `${Number(effBpm || 120).toFixed(1)} BPM`;
  deckRefs.keyEl.textContent = `Key: ${engDeck.keyCamelot || stateDeck.keyCamelot || '--'}`;
  const trimSign = engDeck.effectiveTrimDb > 0 ? '+' : '';
  deckRefs.trimBadge.textContent = `Trim: ${trimSign}${(engDeck.effectiveTrimDb || 0).toFixed(1)} dB`;

  deckRefs.playBtn.setAttribute('aria-pressed', engDeck.playing ? 'true' : 'false');
  deckRefs.playBtn.setAttribute('aria-label', `${engDeck.playing ? 'Pause' : 'Play'} Deck ${deckId}`);
  clear(deckRefs.playBtn);
  mount(deckRefs.playBtn, [icon(engDeck.playing ? 'pause' : 'play', 16), engDeck.playing ? 'Pause' : 'Play']);
  if (deckRefs.syncBtn) {
    deckRefs.syncBtn.setAttribute('aria-pressed', stateDeck.sync ? 'true' : 'false');
  }

  deckRefs.slipBtn.setAttribute('aria-pressed', engDeck.slipActive ? 'true' : 'false');
  deckRefs.slipBtn.className = engDeck.slipActive ? 'btn btn-primary btn-sm' : 'btn btn-ghost btn-sm';

  deckRefs.quantizeBtn.setAttribute('aria-pressed', engDeck.quantize ? 'true' : 'false');
  deckRefs.quantizeBtn.className = engDeck.quantize ? 'btn btn-primary btn-sm' : 'btn btn-ghost btn-sm';

  deckRefs.keyLockBtn.setAttribute('aria-pressed', engDeck.keyLock ? 'true' : 'false');
  deckRefs.keyLockBtn.className = engDeck.keyLock ? 'btn btn-primary btn-sm' : 'btn btn-ghost btn-sm';

  const locked = Boolean(stateDeck.deckLock);
  deckRefs.lockBtn.setAttribute('aria-pressed', locked ? 'true' : 'false');
  deckRefs.lockBtn.setAttribute('aria-label', `${locked ? 'Locked' : 'Lock'} Deck ${deckId}`);
  deckRefs.lockBtn.className = locked ? 'btn btn-primary btn-sm' : 'btn btn-ghost btn-sm';
  clear(deckRefs.lockBtn);
  mount(deckRefs.lockBtn, [icon(locked ? 'lock' : 'unlock', 14), locked ? 'Locked' : 'Lock']);

  if (document.activeElement !== deckRefs.tempoSlider) {
    deckRefs.tempoSlider.value = String(engDeck.playbackRate || 1);
    const pct = ((engDeck.playbackRate || 1) - 1) * 100;
    deckRefs.tempoLabel.textContent = `${pct >= 0 ? '+' : ''}${pct.toFixed(1)}%`;
  }

  for (let i = 0; i < 8; i += 1) {
    const hasCue = engDeck.cues[i] !== null && engDeck.cues[i] !== undefined;
    const cueLabel = hasCue ? `${i + 1} (${formatTime(engDeck.cues[i])})` : `Cue ${i + 1}`;
    deckRefs.cuePads[i].classList.toggle('active', hasCue);
    deckRefs.cuePads[i].setAttribute('aria-pressed', hasCue ? 'true' : 'false');
    deckRefs.cuePads[i].setAttribute('aria-label', `Deck ${deckId} ${cueLabel}`);
    deckRefs.cuePads[i].textContent = cueLabel;
  }

  for (const lp of deckRefs.loopPads) {
    const active = Boolean(engDeck.loop.active && Math.abs(engDeck.loop.beats - lp.beats) < 0.001);
    lp.btn.classList.toggle('active', active);
    lp.btn.setAttribute('aria-pressed', active ? 'true' : 'false');
  }
}

function updateLiveReadouts() {
  if (!consoleRefs || !appCtx || consoleRefs.mode === 'beatbox') return;
  const engine = appCtx.engine;

  const stA = engine.getDeckState('A');
  const stB = engine.getDeckState('B');
  const posA = engine.getPlayheadSec('A');
  const posB = engine.getPlayheadSec('B');
  const remA = Math.max(0, (stA.durationSec || 0) - posA);
  const remB = Math.max(0, (stB.durationSec || 0) - posB);

  consoleRefs.deckA.timeEl.textContent = consoleRefs.mode === 'pro' ? `${formatTime(posA)} / -${formatTime(remA)}` : `-${formatTime(remA)}`;
  consoleRefs.deckB.timeEl.textContent = consoleRefs.mode === 'pro' ? `${formatTime(posB)} / -${formatTime(remB)}` : `-${formatTime(remB)}`;
  consoleRefs.waveBpmA.textContent = `${Number(stA.effectiveBpm || 120).toFixed(1)} ${stA.keyCamelot || '--'}`;
  consoleRefs.waveBpmB.textContent = `${Number(stB.effectiveBpm || 120).toFixed(1)} ${stB.keyCamelot || '--'}`;
  consoleRefs.waveTimeA.textContent = `-${formatTime(remA)}`;
  consoleRefs.waveTimeB.textContent = `-${formatTime(remB)}`;

  const beatSecA = 60 / Math.max(45, stA.effectiveBpm || 120);
  const beatSecB = 60 / Math.max(45, stB.effectiveBpm || 120);
  const phA = ((posA - (stA.beatOffsetMs || 0) / 1000) / beatSecA) % 1;
  const phB = ((posB - (stB.beatOffsetMs || 0) / 1000) / beatSecB) % 1;
  let diff = Math.abs(phA - phB);
  if (diff > 0.5) diff = 1 - diff;
  const aligned = stA.track && stB.track ? 1 - diff * 2 : 0.5;
  consoleRefs.phaseFill.className = `phase-meter-fill ${scaleClass(aligned)}`;

  if (consoleRefs.mode === 'pro' && consoleRefs.mixer.vuFillA) {
    const lvA = engine.getDeckMeterLevel('A');
    const lvB = engine.getDeckMeterLevel('B');
    const lvM = engine.getMasterMeterLevel();
    const grDb = engine.getLimiterReductionDb();
    consoleRefs.mixer.vuFillA.className = `vu-fill scale-vertical ${scaleClass(lvA)}`;
    consoleRefs.mixer.vuFillB.className = `vu-fill scale-vertical ${scaleClass(lvB)}`;
    consoleRefs.mixer.limiterFill.className = `bar-fill ${scaleClass(lvM)}`;
    consoleRefs.mixer.limiterGrEl.textContent = `GR: ${grDb.toFixed(1)} dB`;
  }
}

function updateFromStore() {
  if (!appCtx) return;
  const st = appCtx.store.getState();
  const mode = effectiveMode(st);
  if (mode !== activeModeBuilt) {
    buildConsoleScaffold();
    return;
  }
  if (!consoleRefs || consoleRefs.mode === 'beatbox') return;

  const engA = appCtx.engine.getDeckState('A');
  const engB = appCtx.engine.getDeckState('B');

  if (consoleRefs.mode === 'pro') {
    updateProDeckView(consoleRefs.deckA, st.decks.A, engA);
    updateProDeckView(consoleRefs.deckB, st.decks.B, engB);
    consoleRefs.deckA.jogCtrl.setPlaying(engA.playing);
    consoleRefs.deckB.jogCtrl.setPlaying(engB.playing);
    consoleRefs.deckA.jogCtrl.renderFrame();
    consoleRefs.deckB.jogCtrl.renderFrame();
    consoleRefs.overCtrlA.setPlaying(engA.playing);
    consoleRefs.overCtrlB.setPlaying(engB.playing);
    consoleRefs.overCtrlA.renderFrame();
    consoleRefs.overCtrlB.renderFrame();

    consoleRefs.mixer.pflA.setAttribute('aria-pressed', engA.pfl ? 'true' : 'false');
    consoleRefs.mixer.pflA.className = engA.pfl ? 'btn btn-primary btn-sm' : 'btn btn-secondary btn-sm';
    consoleRefs.mixer.pflB.setAttribute('aria-pressed', engB.pfl ? 'true' : 'false');
    consoleRefs.mixer.pflB.className = engB.pfl ? 'btn btn-primary btn-sm' : 'btn btn-secondary btn-sm';
    consoleRefs.mixer.lufsTargetBtn.textContent = `Target: ${st.autoGainTargetLufs || -14} LUFS`;

    if (consoleRefs.autoGainBtn) {
      consoleRefs.autoGainBtn.setAttribute('aria-pressed', appCtx.engine.autoGainEnabled ? 'true' : 'false');
      consoleRefs.autoGainBtn.className = appCtx.engine.autoGainEnabled ? 'btn btn-primary btn-sm' : 'btn btn-secondary btn-sm';
    }
    if (consoleRefs.reconnectFolderBtn) {
      const showReconnect = Boolean(st.savedLocalFolder && !st.localFiles?.length);
      consoleRefs.reconnectFolderBtn.classList.toggle('hidden', !showReconnect);
    }
    if (consoleRefs.midiPill) {
      consoleRefs.midiPill.classList.toggle('hidden', !st.capabilities.midiSupported);
      clear(consoleRefs.midiPill);
      const label = st.midiLearnTarget
        ? `MIDI Learn (${st.midiLearnTarget})...`
        : st.midiConnected
          ? `MIDI: ${st.midiName || 'Connected'}`
          : 'MIDI: Ready';
      mount(consoleRefs.midiPill, [icon('midi', 14), label]);
    }
  } else {
    updatePartyDeckView(consoleRefs.deckA, st.decks.A, engA);
    updatePartyDeckView(consoleRefs.deckB, st.decks.B, engB);
    if (consoleRefs.autoGainBtn) {
      consoleRefs.autoGainBtn.className = st.autoGainEnabled ? 'chip active' : 'chip';
      consoleRefs.autoGainBtn.setAttribute('aria-pressed', st.autoGainEnabled ? 'true' : 'false');
    }
    if (consoleRefs.autoCueBtn) {
      consoleRefs.autoCueBtn.className = st.autoCueEnabled ? 'chip active' : 'chip';
      consoleRefs.autoCueBtn.setAttribute('aria-pressed', st.autoCueEnabled ? 'true' : 'false');
    }
    if (consoleRefs.autoSyncBtn) {
      consoleRefs.autoSyncBtn.className = st.autoSyncEnabled ? 'chip active' : 'chip';
      consoleRefs.autoSyncBtn.setAttribute('aria-pressed', st.autoSyncEnabled ? 'true' : 'false');
    }
    if (consoleRefs.mixer.fadeToABtn) {
      consoleRefs.mixer.fadeToABtn.classList.toggle('btn-output-active', st.autoFadeActive === 'A');
      consoleRefs.mixer.fadeToABtn.setAttribute('aria-pressed', st.autoFadeActive === 'A' ? 'true' : 'false');
      consoleRefs.mixer.fadeToBBtn.classList.toggle('btn-output-active', st.autoFadeActive === 'B');
      consoleRefs.mixer.fadeToBBtn.setAttribute('aria-pressed', st.autoFadeActive === 'B' ? 'true' : 'false');
    }
  }

  const zoomSec = st.waveZoomSec || 8;
  consoleRefs.waveCtrlA.setWindowSec(zoomSec);
  consoleRefs.waveCtrlB.setWindowSec(zoomSec);
  if (Array.isArray(consoleRefs.zoomBtns)) {
    for (const b of consoleRefs.zoomBtns) {
      const isAct = Number(b.dataset.zoomSec) === zoomSec;
      b.className = isAct ? 'chip active' : 'chip';
      b.setAttribute('aria-pressed', isAct ? 'true' : 'false');
    }
  }

  consoleRefs.waveCtrlA.setPlaying(engA.playing);
  consoleRefs.waveCtrlB.setPlaying(engB.playing);
  consoleRefs.waveCtrlA.renderFrame();
  consoleRefs.waveCtrlB.renderFrame();

  const rel = camelotRelation(engA.keyCamelot || st.decks.A.keyCamelot, engB.keyCamelot || st.decks.B.keyCamelot);
  if (engA.track && engB.track && rel) {
    consoleRefs.camelotMatchBadge.textContent = `Key match: ${rel}`;
    consoleRefs.camelotMatchBadge.className = rel === 'CLASH' ? 'badge badge-alert' : 'badge badge-live';
  } else {
    consoleRefs.camelotMatchBadge.textContent = 'Harmonic link: load A & B';
    consoleRefs.camelotMatchBadge.className = 'badge';
  }

  const xfVal = st.crossfader ?? 0.5;
  const xfText = crossfaderValueText(xfVal);
  if (document.activeElement !== consoleRefs.mixer.crossfaderInput) {
    consoleRefs.mixer.crossfaderInput.value = String(xfVal);
    consoleRefs.mixer.crossfaderInput.setAttribute('aria-valuetext', xfText);
  }
  if (document.activeElement !== consoleRefs.dockCrossfader) {
    consoleRefs.dockCrossfader.value = String(xfVal);
    consoleRefs.dockCrossfader.setAttribute('aria-valuetext', xfText);
  }
  const mVal = st.masterVolume ?? 0.85;
  if (document.activeElement !== consoleRefs.mixer.masterSlider) {
    consoleRefs.mixer.masterSlider.value = String(mVal);
    consoleRefs.mixer.masterSlider.setAttribute('aria-valuetext', `${Math.round(mVal * 100)} percent`);
  }
  const fusionLabel = FUSION_MODES.find((m) => m.id === st.crossfaderMode)?.label || 'Smooth';
  consoleRefs.dockFusionBtn.textContent = fusionLabel;
  consoleRefs.dockFusionBtn.setAttribute('aria-label', `Crossfader fusion mode ${fusionLabel}`);
  consoleRefs.dockFadeA.classList.toggle('btn-output-active', st.autoFadeActive === 'A');
  consoleRefs.dockFadeA.setAttribute('aria-pressed', st.autoFadeActive === 'A' ? 'true' : 'false');
  consoleRefs.dockFadeB.classList.toggle('btn-output-active', st.autoFadeActive === 'B');
  consoleRefs.dockFadeB.setAttribute('aria-pressed', st.autoFadeActive === 'B' ? 'true' : 'false');
  if (consoleRefs.mixer.fusionSelect.value !== (st.crossfaderMode || 'smooth')) {
    consoleRefs.mixer.fusionSelect.value = st.crossfaderMode || 'smooth';
  }

  updateLiveReadouts();
  if (engA.playing || engB.playing) {
    startMeterLoop();
  } else {
    stopMeterLoop();
  }
}

export function initDjConsole(container, ctx) {
  rootEl = container;
  appCtx = ctx;
  buildConsoleScaffold();

  appCtx.store.subscribe(() => {
    updateFromStore();
  });

  window.addEventListener('resize', () => {
    updateFromStore();
  });

  document.addEventListener('visibilitychange', () => {
    if (document.hidden) {
      stopMeterLoop();
    } else {
      updateFromStore();
    }
  });
}

export function onActivate() {
  updateFromStore();
  startMeterLoop();
}
