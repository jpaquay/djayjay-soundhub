import { apiPost } from './api.js';
import { camelotRelation } from './camelot.js';
import { clamp, formatTime, h, clear, mount, scaleClass } from './dom.js';
import { icon } from './icons.js';
import { attachMomentaryPad, attachPointerDrag, createVerticalFader } from './pointer-capture.js';
import { WaveformView, OverviewStrip, JogWheelView } from './viz-canvas.js';
import { initAutomixView, loadSetPlan, refreshAutomixTargets, seedDemoSet } from './automix-view.js';
import { searchCrateItems } from './crate-dialog.js';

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

const FUSION_MODES = [
  { id: 'smooth', label: 'Smooth' },
  { id: 'filter', label: 'Filter' },
  { id: 'echo', label: 'Echo' },
  { id: 'cut', label: 'Cut' },
];

const MOBILE_STAGES = [
  { id: 'deckA', label: 'Deck A' },
  { id: 'mixer', label: 'Mixer' },
  { id: 'deckB', label: 'Deck B' },
  { id: 'pads', label: 'Pads' },
  { id: 'crate', label: 'Crate' },
  { id: 'auto', label: 'Auto' },
];

let rootEl = null;
let appCtx = null;

let consoleRefs = null;
let canvasControllers = [];
let cleanupFns = [];
let meterRafId = 0;
const lastTempoAriaMs = { A: 0, B: 0 };
let selectedStemDeck = 'A';
let selectedMobilePadDeck = 'A';
let activeModeBuilt = null;
let mobileCrateSource = 'all';
let mobileCrateQuery = '';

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
}

function stopMeterLoop() {
  if (meterRafId) {
    cancelAnimationFrame(meterRafId);
    meterRafId = 0;
  }
}

function startMeterLoop() {
  if (meterRafId || !consoleRefs || document.hidden) return;
  const st = appCtx?.store?.getState();
  if (!st || st.density === 'automix') return;

  const tick = () => {
    meterRafId = 0;
    const cur = appCtx?.store?.getState();
    if (!cur || cur.density === 'automix' || document.hidden) return;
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
  ctx.arc(px, py, 7, 0, Math.PI * 2);
  ctx.fill();
  ctx.restore();
}

function createXyPadWidget(deckIdGetter) {
  const engine = appCtx.engine;
  let fxState = { x: 0.35, y: 0.5, wet: 0 };

  const xyCanvas = h('canvas', {
    class: 'xy-pad-surface',
    width: '260',
    height: '88',
    'aria-label': 'FX XY pad',
  });
  const fxXSlider = h('input', {
    type: 'range',
    class: 'range-touch',
    min: '0',
    max: '1',
    step: '0.01',
    value: '0.35',
    'aria-label': 'FX delay time',
  });
  const fxYSlider = h('input', {
    type: 'range',
    class: 'range-touch',
    min: '0',
    max: '1',
    step: '0.01',
    value: '0.5',
    'aria-label': 'FX tone',
  });
  const fxWetSlider = h('input', {
    type: 'range',
    class: 'range-touch',
    min: '0',
    max: '1',
    step: '0.01',
    value: '0',
    'aria-label': 'FX wet mix',
  });

  const applyFx = (nx, ny, nwet) => {
    const id = deckIdGetter();
    fxState = { x: clamp(nx, 0, 1), y: clamp(ny, 0, 1), wet: clamp(nwet, 0, 1) };
    engine.setFX(id, fxState.x, fxState.y, fxState.wet);
    if (document.activeElement !== fxXSlider) fxXSlider.value = String(fxState.x);
    if (document.activeElement !== fxYSlider) fxYSlider.value = String(fxState.y);
    if (document.activeElement !== fxWetSlider) fxWetSlider.value = String(fxState.wet);
    drawXyPad(xyCanvas, fxState.x, fxState.y);
  };

  const updateFromPointer = (ev) => {
    const rect = xyCanvas.getBoundingClientRect();
    const nx = clamp((ev.clientX - rect.left) / Math.max(1, rect.width), 0, 1);
    const ny = clamp(1 - (ev.clientY - rect.top) / Math.max(1, rect.height), 0, 1);
    applyFx(nx, ny, fxState.wet > 0 ? fxState.wet : 0.45);
  };

  const detach = attachPointerDrag(xyCanvas, {
    onStart: (ev) => {
      updateFromPointer(ev);
      return true;
    },
    onMove: (ev) => {
      updateFromPointer(ev);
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
      h('div', { class: 'control-pair' }, [h('label', { class: 'control-label' }, 'X Delay'), fxXSlider]),
      h('div', { class: 'control-pair' }, [h('label', { class: 'control-label' }, 'Y Tone'), fxYSlider]),
    ]),
    h('div', { class: 'control-pair' }, [h('label', { class: 'control-label' }, 'FX Wet'), fxWetSlider]),
  ]);
}

function createDeckPanel(deckId) {
  const isB = deckId === 'B';
  const engine = appCtx.engine;
  const panel = h('section', { class: `deck-panel ${isB ? 'deck-b' : 'deck-a'}`, 'aria-label': `Deck ${deckId}` });

  const glyphEl = h('span', { class: 'deck-glyph' }, deckId);
  const titleEl = h('h3', { class: 'deck-track-title' }, 'No track loaded');
  const artistEl = h('p', { class: 'deck-track-artist' }, 'Load Demo Mix, Local Folder, or Crate');
  const provenanceBadge = h('span', { class: 'badge' }, 'EST');
  const reasonBadge = h('span', { class: 'badge' }, 'Empty');
  const trimBadge = h('span', { class: 'badge tabular' }, 'Trim: 0.0 dB');
  const bpmEl = h('div', { class: 'deck-bpm tabular' }, '120.0 BPM');
  const timeEl = h('div', { class: 'deck-submeta tabular' }, '0:00 / -0:00');
  const keyEl = h('span', { class: 'badge' }, 'Key: --');

  const quickDemoBtn = h(
    'button',
    {
      type: 'button',
      class: 'btn btn-primary btn-sm',
      dataset: { action: `load-demo-${deckId.toLowerCase()}` },
      onClick: () => appCtx.loadDemoTrackToDeck(deckId),
    },
    [icon('music', 14), `Load Demo ${deckId}`],
  );

  const quickCrateBtn = h(
    'button',
    {
      type: 'button',
      class: 'btn btn-secondary btn-sm',
      onClick: () => appCtx.openCrate(),
    },
    [icon('search', 14), 'Crate'],
  );

  const emptyCtaRow = h('div', { class: 'row-actions' }, [quickDemoBtn, quickCrateBtn]);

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

  // Jog Wheel + Transport
  const jogCanvas = h('canvas', {
    class: 'jog-surface',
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

  const playBtn = h(
    'button',
    {
      type: 'button',
      class: 'btn btn-primary',
      'aria-pressed': 'false',
      onClick: () => engine.togglePlay(deckId),
    },
    [icon('play', 16), 'Play'],
  );

  const cueBtn = h(
    'button',
    {
      type: 'button',
      class: 'btn btn-secondary',
      onClick: () => engine.jumpCue(deckId, 0),
    },
    [icon('cue', 16), 'Cue'],
  );

  const syncBtn = h(
    'button',
    {
      type: 'button',
      class: 'btn btn-secondary',
      onClick: () => {
        engine.syncDeck(deckId);
        const st = engine.getDeckState(deckId);
        appCtx.actions.updateDeck(deckId, { sync: true, tempoPct: (st.playbackRate - 1) * 100 });
        appCtx.announce(`Deck ${deckId} synced`);
      },
    },
    [icon('sync', 16), 'Sync'],
  );

  const slipBtn = h(
    'button',
    {
      type: 'button',
      class: 'btn btn-ghost btn-sm',
      'aria-pressed': 'false',
      onClick: () => {
        const cur = engine.getDeckState(deckId).slipActive;
        engine.setSlip(deckId, !cur);
      },
    },
    [icon('slip', 14), 'Slip'],
  );

  const quantizeBtn = h(
    'button',
    {
      type: 'button',
      class: 'btn btn-primary btn-sm',
      'aria-pressed': 'true',
      onClick: () => {
        const cur = engine.getDeckState(deckId).quantize;
        engine.setQuantize(deckId, !cur);
      },
    },
    [icon('quantize', 14), 'Quantize'],
  );

  const keyLockBtn = h(
    'button',
    {
      type: 'button',
      class: 'btn btn-ghost btn-sm',
      'aria-pressed': 'false',
      onClick: () => {
        const cur = engine.getDeckState(deckId).keyLock;
        engine.setKeyLock(deckId, !cur);
      },
    },
    [icon('music', 14), 'Key lock'],
  );

  const lockBtn = h(
    'button',
    {
      type: 'button',
      class: 'btn btn-ghost btn-sm',
      'aria-pressed': 'false',
      title: 'Prevent accidental track overwrite on this deck',
      onClick: () => {
        const cur = Boolean(appCtx.store.getState().decks[deckId]?.deckLock);
        appCtx.actions.updateDeck(deckId, { deckLock: !cur });
      },
    },
    [icon('unlock', 14), 'Lock'],
  );

  const ejectBtn = h(
    'button',
    {
      type: 'button',
      class: 'btn btn-ghost btn-sm',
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
          artist: 'Load Demo Mix, Local Folder, or Crate',
          playing: false,
          error: null,
          playableReason: 'native',
        });
      },
    },
    'Eject',
  );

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

  // Beat Jump & Tempo Controls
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
      h('button', { type: 'button', class: 'btn btn-ghost btn-sm', onClick: () => engine.beatJump(deckId, -engine.getDeckState(deckId).beatJumpBeats) }, 'Jump -'),
      jumpSizeSelect,
      h('button', { type: 'button', class: 'btn btn-ghost btn-sm', onClick: () => engine.beatJump(deckId, engine.getDeckState(deckId).beatJumpBeats) }, 'Jump +'),
    ]),
    h('div', { class: 'row-actions' }, [
      h(
        'button',
        {
          type: 'button',
          class: 'btn btn-secondary btn-sm',
          onClick: () => {
            const bpm = engine.tapTempo(deckId);
            appCtx.actions.updateDeck(deckId, { bpm, effectiveBpm: bpm });
          },
        },
        'Tap BPM',
      ),
      h('button', { type: 'button', class: 'btn btn-ghost btn-sm', onClick: () => engine.flipBpmOctave(deckId, 0.5) }, '/2'),
      h('button', { type: 'button', class: 'btn btn-ghost btn-sm', onClick: () => engine.flipBpmOctave(deckId, 2) }, 'x2'),
      h('button', { type: 'button', class: 'btn btn-ghost btn-sm', onClick: () => engine.nudgeBeatgrid(deckId, -10) }, '-10ms'),
      h('button', { type: 'button', class: 'btn btn-ghost btn-sm', onClick: () => engine.nudgeBeatgrid(deckId, 10) }, '+10ms'),
    ]),
  ]);

  // Performance Section (Hot Cues, Beat Loops, Momentary Loop Roll, FX XY Pad)
  let cueClearMode = false;
  const cueClearBtn = h(
    'button',
    {
      type: 'button',
      class: 'btn btn-ghost btn-sm',
      'aria-pressed': 'false',
      onClick: () => {
        cueClearMode = !cueClearMode;
        cueClearBtn.setAttribute('aria-pressed', cueClearMode ? 'true' : 'false');
        cueClearBtn.className = cueClearMode ? 'btn btn-danger btn-sm' : 'btn btn-ghost btn-sm';
      },
    },
    'Clear cue',
  );

  const cuePads = [];
  const cueToolbar = h('div', {
    class: 'pad-toolbar',
    role: 'toolbar',
    'aria-label': `Deck ${deckId} hot cues`,
  });
  for (let i = 0; i < 8; i += 1) {
    const padBtn = h(
      'button',
      {
        type: 'button',
        class: 'pad-btn',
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
      },
      `Cue ${i + 1}`,
    );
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
    const loopBtn = h(
      'button',
      {
        type: 'button',
        class: 'pad-btn',
        onClick: () => engine.toggleLoop(deckId, lb.value),
      },
      lb.label,
    );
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
    const rollBtn = h('button', { type: 'button', class: 'pad-btn' }, rb.label);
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
      h('button', { type: 'button', class: 'btn btn-ghost btn-sm', onClick: () => engine.clearLoop(deckId) }, 'Exit loop'),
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

function createMixerColumn() {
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
      const killBtn = h(
        'button',
        {
          type: 'button',
          class: 'btn btn-ghost btn-sm',
          onClick: () => {
            const next = eqState[id][band] < 0.05 ? 1 : 0;
            eqState[id][band] = next;
            inp.value = String(next);
            engine.setEQ(id, eqState[id].low, eqState[id].mid, eqState[id].high);
          },
        },
        label,
      );
      return h('div', { class: 'control-pair' }, [
        h('div', { class: 'control-label' }, [killBtn]),
        inp,
      ]);
    };

    const filterInp = h('input', {
      type: 'range',
      class: 'range-touch',
      min: '-1',
      max: '1',
      step: '0.01',
      value: '0',
      'aria-label': `Deck ${id} filter`,
      onInput: (ev) => engine.setFilter(id, Number(ev.target.value)),
    });

    const pflBtn = h(
      'button',
      {
        type: 'button',
        class: 'btn btn-secondary btn-sm',
        'aria-pressed': 'false',
        onClick: () => {
          const cur = engine.getDeckState(id).pfl;
          engine.setPFL(id, !cur);
        },
      },
      `PFL ${id}`,
    );

    const chanEl = h('div', { class: 'mixer-channel' }, [
      h('div', { class: 'mixer-channel-title' }, [`Deck ${id}`, pflBtn]),
      mkEqRange('high', 'High'),
      mkEqRange('mid', 'Mid'),
      mkEqRange('low', 'Low'),
      h('div', { class: 'control-pair' }, [
        h('label', { class: 'control-label' }, 'Filter'),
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
    onClick: () => {
      selectedStemDeck = 'A';
      syncStemSliders();
    },
  }, 'A');
  const stemTabB = h('button', {
    type: 'button',
    class: 'chip',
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
      'aria-label': `Stem ${stem.label}`,
      onInput: (ev) => {
        const v = Number(ev.target.value);
        stemValues[selectedStemDeck][stem.key] = v;
        valEl.textContent = `${Math.round(v * 100)}%`;
        engine.setStem(selectedStemDeck, stem.key, v);
      },
    });
    stemSliders[stem.key] = { inp, valEl };
    stemsGrid.appendChild(
      h('div', { class: 'stem-row' }, [
        h('div', { class: 'stem-label-row' }, [h('span', null, stem.label), valEl]),
        inp,
      ]),
    );
  }

  function syncStemSliders() {
    stemTabA.className = selectedStemDeck === 'A' ? 'chip active' : 'chip';
    stemTabB.className = selectedStemDeck === 'B' ? 'chip active' : 'chip';
    for (const key of Object.keys(stemSliders)) {
      const v = stemValues[selectedStemDeck][key];
      stemSliders[key].inp.value = String(v);
      stemSliders[key].valEl.textContent = `${Math.round(v * 100)}%`;
    }
  }

  const stemBox = h('div', { class: 'deck-section' }, [
    h('div', { class: 'panel-card-head' }, [
      h('span', { class: 'control-label' }, '4-Band Stem EQ (NM-DSP)'),
      h('div', { class: 'chip-group' }, [stemTabA, stemTabB]),
    ]),
    stemsGrid,
  ]);

  // Touch-safe vertical channel faders (no rotated range inputs!)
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

  const crossfaderInput = h('input', {
    type: 'range',
    class: 'crossfader range-touch',
    min: '0',
    max: '1',
    step: '0.005',
    value: String(appCtx.store.getState().crossfader ?? 0.5),
    'aria-label': 'Crossfader A to B',
    onInput: (ev) => {
      const v = Number(ev.target.value);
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

  const masterSlider = h('input', {
    type: 'range',
    class: 'range-touch',
    min: '0',
    max: '1.2',
    step: '0.01',
    value: String(appCtx.store.getState().masterVolume ?? 0.85),
    'aria-label': 'Master output volume',
    onInput: (ev) => {
      const v = Number(ev.target.value);
      engine.setMasterGain(v);
      appCtx.actions.setMasterVolume(v);
    },
  });
  const limiterFill = h('div', { class: 'bar-fill scale-0' });
  const limiterGrEl = h('span', { class: 'tabular' }, 'GR: 0.0 dB');

  const lufsTargetBtn = h(
    'button',
    {
      type: 'button',
      class: 'btn btn-ghost btn-sm',
      onClick: () => {
        const cur = appCtx.store.getState().autoGainTargetLufs;
        const next = cur === -14 ? -9 : -14;
        engine.setAutoGainTargetLufs(next);
        appCtx.actions.setAutoGainTargetLufs(next);
      },
    },
    'Target: -14 LUFS',
  );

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

function createMobileStages() {
  const engine = appCtx.engine;

  // 1. Mobile Pads Stage
  const padDeckA = h('button', {
    type: 'button',
    class: 'chip active',
    onClick: () => {
      selectedMobilePadDeck = 'A';
      syncPadStage();
    },
  }, 'Deck A Pads');
  const padDeckB = h('button', {
    type: 'button',
    class: 'chip',
    onClick: () => {
      selectedMobilePadDeck = 'B';
      syncPadStage();
    },
  }, 'Deck B Pads');

  const mCueGrid = h('div', { class: 'pad-toolbar' });
  const mCueBtns = [];
  for (let i = 0; i < 8; i += 1) {
    const b = h('button', {
      type: 'button',
      class: 'pad-btn',
      onClick: () => engine.jumpCue(selectedMobilePadDeck, i),
    }, `Cue ${i + 1}`);
    mCueBtns.push(b);
    mCueGrid.appendChild(b);
  }

  const mRollGrid = h('div', { class: 'pad-toolbar' });
  for (const rb of ROLL_BEATS) {
    const b = h('button', { type: 'button', class: 'pad-btn' }, rb.label);
    const detach = attachMomentaryPad(b, {
      onPress: () => engine.startLoopRoll(selectedMobilePadDeck, rb.value),
      onRelease: () => engine.endLoopRoll(selectedMobilePadDeck),
    });
    cleanupFns.push(detach);
    mRollGrid.appendChild(b);
  }

  const mSamplerGrid = h('div', { class: 'pad-toolbar' });
  for (const pad of SAMPLER_PADS) {
    mSamplerGrid.appendChild(
      h('button', {
        type: 'button',
        class: 'pad-btn',
        onClick: async () => {
          await engine.resume();
          engine.getSampler().trigger(pad.id, 0.85);
        },
      }, pad.label),
    );
  }

  const mXyWidget = createXyPadWidget(() => selectedMobilePadDeck);

  function syncPadStage() {
    padDeckA.className = selectedMobilePadDeck === 'A' ? 'chip active' : 'chip';
    padDeckB.className = selectedMobilePadDeck === 'B' ? 'chip active' : 'chip';
    const dSt = engine.getDeckState(selectedMobilePadDeck);
    for (let i = 0; i < 8; i += 1) {
      const has = dSt.cues[i] !== null && dSt.cues[i] !== undefined;
      mCueBtns[i].classList.toggle('active', has);
      mCueBtns[i].textContent = has ? `${i + 1} (${formatTime(dSt.cues[i])})` : `Cue ${i + 1}`;
    }
  }

  const padsPanel = h('section', { class: 'panel-card mobile-stage-panel mobile-stage-pads', 'aria-label': 'Performance Pads' }, [
    h('div', { class: 'panel-card-head' }, [
      h('h3', { class: 'panel-card-title' }, 'Performance Pads & FX'),
      h('div', { class: 'chip-group' }, [padDeckA, padDeckB]),
    ]),
    h('span', { class: 'control-label' }, 'Hot Cues'),
    mCueGrid,
    h('span', { class: 'control-label' }, 'Momentary Loop Roll'),
    mRollGrid,
    h('span', { class: 'control-label' }, '8-Pad Sampler'),
    mSamplerGrid,
    mXyWidget,
  ]);

  // 2. Mobile Inline Crate Stage
  const mCrateList = h('div', { class: 'crate-list' });
  const mCrateSearch = h('input', {
    type: 'search',
    class: 'search-input',
    placeholder: 'Filter Demo, Local, or Server tracks...',
    'aria-label': 'Filter inline crate',
    onInput: (ev) => {
      mobileCrateQuery = ev.target.value;
      renderMobileCrate();
    },
  });

  const mSourceChips = ['all', 'demo', 'local_file', 'library'].map((id) => {
    const labels = { all: 'All', demo: 'Demo', local_file: 'Local', library: 'Library' };
    return h('button', {
      type: 'button',
      class: id === mobileCrateSource ? 'chip active' : 'chip',
      dataset: { mSource: id },
      onClick: () => {
        mobileCrateSource = id;
        for (const btn of cratePanel.querySelectorAll('button[data-m-source]')) {
          btn.className = btn.dataset.mSource === mobileCrateSource ? 'chip active' : 'chip';
        }
        renderMobileCrate();
      },
    }, labels[id]);
  });

  async function renderMobileCrate() {
    const items = await searchCrateItems({ source: mobileCrateSource, query: mobileCrateQuery });
    clear(mCrateList);
    if (!items.length) {
      mCrateList.appendChild(h('p', { class: 'deck-track-artist' }, 'No tracks found. Tap Load Demo Mix or Pick Files.'));
      return;
    }
    for (const track of items.slice(0, 30)) {
      const bpmTxt = track.bpm ? `${Math.round(track.bpm)} BPM` : 'Auto';
      mCrateList.appendChild(
        h('div', { class: 'crate-row' }, [
          h('div', { class: 'deck-meta' }, [
            h('div', { class: 'deck-track-title' }, `${track.artist || 'Unknown'} - ${track.title || 'Untitled'}`),
            h('div', { class: 'deck-track-artist tabular' }, `${bpmTxt}${track.key_camelot ? ` | ${track.key_camelot}` : ''}`),
          ]),
          h('div', { class: 'row-actions' }, [
            h('button', { type: 'button', class: 'btn btn-primary btn-sm', onClick: () => appCtx.loadDeck('A', track) }, 'Deck A'),
            h('button', { type: 'button', class: 'btn btn-secondary btn-sm', onClick: () => appCtx.loadDeck('B', track) }, 'Deck B'),
          ]),
        ]),
      );
    }
  }

  const mReconnectBtn = h(
    'button',
    {
      type: 'button',
      class: 'btn btn-secondary btn-sm hidden',
      onClick: () => appCtx.reconnectSavedFolder?.().then(renderMobileCrate),
    },
    [icon('refresh', 14), 'Reconnect'],
  );

  const cratePanel = h('section', { class: 'panel-card mobile-stage-panel mobile-stage-crate', 'aria-label': 'Crate Loader' }, [
    h('div', { class: 'toolbar' }, [
      h('button', { type: 'button', class: 'btn btn-primary btn-sm', onClick: () => appCtx.loadDemoMix() }, [icon('music', 14), 'Load Demo Mix (A+B)']),
      h('button', { type: 'button', class: 'btn btn-secondary btn-sm', onClick: () => appCtx.openLocalFolderPicker().then(renderMobileCrate) }, [icon('folder', 14), 'Folder']),
      mReconnectBtn,
      h('button', { type: 'button', class: 'btn btn-secondary btn-sm', onClick: () => appCtx.openLocalFilePicker().then(renderMobileCrate) }, [icon('upload', 14), 'Files']),
    ]),
    mCrateSearch,
    h('div', { class: 'chip-group' }, mSourceChips),
    mCrateList,
  ]);

  // 3. Mobile Automix Stage
  const autoPanel = h('section', { class: 'mobile-stage-panel mobile-stage-auto', 'aria-label': 'Automix Stage' });

  return {
    padsPanel,
    cratePanel,
    autoPanel,
    mReconnectBtn,
    syncPadStage,
    renderMobileCrate,
  };
}

function buildProOrPartyView(shellEl, density) {
  const engine = appCtx.engine;

  const waveCanvasA = h('canvas', { class: 'waveform-canvas', 'aria-label': 'Deck A scrolling waveform' });
  const overCanvasA = h('canvas', { class: 'waveform-overview', 'aria-label': 'Deck A full-track overview' });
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

  const waveCanvasB = h('canvas', { class: 'waveform-canvas', 'aria-label': 'Deck B scrolling waveform' });
  const overCanvasB = h('canvas', { class: 'waveform-overview', 'aria-label': 'Deck B full-track overview' });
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

  const zoomBtns = [4, 8, 16].map((sec) =>
    h(
      'button',
      {
        type: 'button',
        class: (appCtx.store.getState().waveZoomSec || 8) === sec ? 'chip active' : 'chip',
        dataset: { zoomSec: String(sec) },
        onClick: () => {
          appCtx.actions.setWaveZoomSec(sec);
          waveCtrlA.setWindowSec(sec);
          waveCtrlB.setWindowSec(sec);
          for (const b of zoomBtns) {
            b.className = Number(b.dataset.zoomSec) === sec ? 'chip active' : 'chip';
          }
        },
      },
      `${sec}s`,
    ),
  );

  const waveLane = h('div', { class: 'waveform-lane', 'aria-label': 'Dual RGB beatgrid waveforms' }, [
    h('div', { class: 'waveform-lane-head' }, [
      h('span', { class: 'control-label' }, 'Dual RGB Beatgrid Waveforms'),
      h('div', { class: 'row-actions' }, [...zoomBtns, camelotMatchBadge]),
    ]),
    h('div', { class: 'waveform-track-row' }, [
      h('div', { class: 'wave-deck-meta' }, [h('span', { class: 'badge badge-deck-a' }, 'A'), waveBpmA]),
      h('div', { class: 'waveform-canvas-wrap' }, waveCanvasA),
      h('div', { class: 'row-actions' }, [
        waveTimeA,
        h('div', { class: 'waveform-nudge-group' }, [
          h('button', { type: 'button', class: 'btn btn-ghost btn-sm', onClick: () => engine.nudgeBeatgrid('A', -10) }, '-10ms'),
          h('button', { type: 'button', class: 'btn btn-ghost btn-sm', onClick: () => engine.nudgeBeatgrid('A', 10) }, '+10ms'),
        ]),
      ]),
    ]),
    overCanvasA,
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
        h('div', { class: 'waveform-nudge-group' }, [
          h('button', { type: 'button', class: 'btn btn-ghost btn-sm', onClick: () => engine.nudgeBeatgrid('B', -10) }, '-10ms'),
          h('button', { type: 'button', class: 'btn btn-ghost btn-sm', onClick: () => engine.nudgeBeatgrid('B', 10) }, '+10ms'),
        ]),
      ]),
    ]),
    overCanvasB,
  ]);

  // Mobile 6-way Segmented Stage Selector
  const mobileStageTabs = h(
    'div',
    { class: 'mobile-stage-tabs', role: 'tablist', 'aria-label': 'Mobile booth stage' },
    MOBILE_STAGES.map((stg) =>
      h(
        'button',
        {
          type: 'button',
          role: 'tab',
          class: `stage-tab-btn${appCtx.store.getState().mobileStage === stg.id ? ' active' : ''}`,
          'aria-selected': appCtx.store.getState().mobileStage === stg.id ? 'true' : 'false',
          dataset: { stageId: stg.id },
          onClick: () => {
            appCtx.actions.setMobileStage(stg.id);
            if (stg.id === 'crate') mobileStages.renderMobileCrate();
            if (stg.id === 'auto') initAutomixView(mobileStages.autoPanel, appCtx);
          },
        },
        stg.label,
      ),
    ),
  );

  const deckA = createDeckPanel('A');
  const mixer = createMixerColumn();
  const deckB = createDeckPanel('B');
  const grid = h('div', { class: 'console-grid' }, [deckA.panel, mixer.col, deckB.panel]);
  const mobileStages = createMobileStages();

  // Desktop 8-Pad Synthesized Sampler Panel
  const samplerToolbar = h('div', {
    class: 'pad-toolbar',
    role: 'toolbar',
    'aria-label': '8-Pad Synthesized Sampler',
  });
  for (const pad of SAMPLER_PADS) {
    samplerToolbar.appendChild(
      h(
        'button',
        {
          type: 'button',
          class: 'pad-btn',
          onClick: async () => {
            await engine.resume();
            engine.getSampler().trigger(pad.id, 0.85);
          },
        },
        pad.label,
      ),
    );
  }
  setupRovingDefaults(samplerToolbar);

  const samplerPanel = h('section', { class: 'panel-card desktop-sampler-panel', 'aria-label': '8-Pad Synthesized Sampler' }, [
    h('div', { class: 'panel-card-head' }, [
      h('h3', { class: 'panel-card-title' }, '8-Pad Synthesized Sampler'),
      h('span', { class: 'deck-track-artist' }, 'Web Audio one-shots routed to Master'),
    ]),
    samplerToolbar,
  ]);

  const stageBody = h('div', { class: 'console-stage-body' }, [
    grid,
    mobileStages.padsPanel,
    mobileStages.cratePanel,
    mobileStages.autoPanel,
    density === 'pro' ? samplerPanel : null,
  ]);

  // Persistent Thumb-Zone Bottom Mix Dock (Mobile Portrait)
  const dockPlayA = h('button', {
    type: 'button',
    class: 'btn btn-primary btn-sm',
    'aria-label': 'Play or pause Deck A',
    onClick: () => engine.togglePlay('A'),
  }, [icon('play', 16), 'A']);

  const dockCueBtn = h('button', {
    type: 'button',
    class: 'btn btn-secondary btn-sm',
    onClick: () => {
      const stage = appCtx.store.getState().mobileStage;
      engine.jumpCue(stage === 'deckB' ? 'B' : 'A', 0);
    },
  }, 'Cue');

  const dockSyncBtn = h('button', {
    type: 'button',
    class: 'btn btn-secondary btn-sm',
    onClick: () => {
      const stage = appCtx.store.getState().mobileStage;
      engine.syncDeck(stage === 'deckB' ? 'B' : 'A');
    },
  }, 'Sync');

  const dockPlayB = h('button', {
    type: 'button',
    class: 'btn btn-primary btn-sm',
    'aria-label': 'Play or pause Deck B',
    onClick: () => engine.togglePlay('B'),
  }, [icon('play', 16), 'B']);

  const dockCrossfader = h('input', {
    type: 'range',
    class: 'crossfader range-touch',
    dataset: { crossfader: 'true' },
    min: '0',
    max: '1',
    step: '0.005',
    value: String(appCtx.store.getState().crossfader ?? 0.5),
    'aria-label': 'Mobile bottom crossfader',
    onInput: (ev) => {
      const v = Number(ev.target.value);
      engine.setCrossfader(v);
      appCtx.actions.setCrossfader(v);
    },
  });

  const dockFusionBtn = h('button', {
    type: 'button',
    class: 'btn btn-secondary btn-sm',
    onClick: () => {
      const cur = appCtx.store.getState().crossfaderMode || 'smooth';
      const idx = FUSION_MODES.findIndex((m) => m.id === cur);
      const next = FUSION_MODES[(idx + 1) % FUSION_MODES.length];
      engine.setCrossfaderMode(next.id);
      appCtx.actions.setCrossfaderMode(next.id);
    },
  }, 'Smooth');

  const mobileMixDock = h('aside', { class: 'mobile-mix-dock bottom-mix-dock', 'aria-label': 'Bottom thumb-zone mix dock' }, [
    h('div', { class: 'mix-dock-transport' }, [dockPlayA, dockCueBtn, dockSyncBtn, dockPlayB]),
    h('div', { class: 'mix-dock-fader-row' }, [
      h('span', { class: 'badge badge-deck-a' }, 'A'),
      dockCrossfader,
      h('span', { class: 'badge badge-deck-b' }, 'B'),
      dockFusionBtn,
    ]),
  ]);

  mount(shellEl, waveLane, mobileStageTabs, stageBody, mobileMixDock);

  return {
    mode: density,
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
    deckA,
    deckB,
    mixer,
    mobileStageTabs,
    mobileStages,
    dockPlayA,
    dockPlayB,
    dockCrossfader,
    dockFusionBtn,
  };
}

function buildConsoleScaffold() {
  if (!rootEl || !appCtx) return;
  const st = appCtx.store.getState();
  const density = st.density || 'pro';
  if (activeModeBuilt === density && consoleRefs) {
    updateFromStore();
    return;
  }

  stopCanvasControllers();
  stopMeterLoop();
  clear(rootEl);
  rootEl.dataset.density = density;

  const shell = h('div', {
    class: 'console-shell',
    dataset: { mobileStage: st.mobileStage || 'deckA' },
  });

  const densityRadios = ['pro', 'party', 'automix'].map((mode) => {
    const label = mode === 'pro' ? 'Pro' : mode === 'party' ? 'Party' : 'Automix';
    return h(
      'button',
      {
        type: 'button',
        role: 'radio',
        class: `density-btn${density === mode ? ' active' : ''}`,
        'aria-checked': density === mode ? 'true' : 'false',
        onClick: () => appCtx.actions.setDensity(mode),
      },
      label,
    );
  });

  const autoGainBtn = h(
    'button',
    {
      type: 'button',
      class: appCtx.engine.autoGainEnabled ? 'btn btn-primary btn-sm' : 'btn btn-secondary btn-sm',
      'aria-pressed': appCtx.engine.autoGainEnabled ? 'true' : 'false',
      onClick: () => {
        const next = !appCtx.engine.autoGainEnabled;
        appCtx.engine.setAutoGain(next);
        autoGainBtn.setAttribute('aria-pressed', next ? 'true' : 'false');
        autoGainBtn.className = next ? 'btn btn-primary btn-sm' : 'btn btn-secondary btn-sm';
      },
    },
    'Auto-gain',
  );

  const midiPill = h(
    'button',
    {
      type: 'button',
      class: `btn btn-ghost btn-sm${st.capabilities.midiSupported ? '' : ' hidden'}`,
      onClick: () => appCtx.toggleMidiLearn?.(),
    },
    [icon('midi', 14), st.midiConnected ? `MIDI: ${st.midiName || 'Connected'}` : 'MIDI: Ready'],
  );

  const reconnectFolderBtn = h(
    'button',
    {
      type: 'button',
      class: `btn btn-secondary btn-sm${st.savedLocalFolder && !st.localFiles?.length ? '' : ' hidden'}`,
      onClick: () => appCtx.reconnectSavedFolder?.(),
    },
    [icon('refresh', 14), st.savedLocalFolder?.name ? `Reconnect ${st.savedLocalFolder.name}` : 'Reconnect Folder'],
  );

  const toolbar = h('div', { class: 'console-toolbar' }, [
    h('div', { class: 'console-toolbar-group' }, [
      h('div', { class: 'density-switch', role: 'radiogroup', 'aria-label': 'Console density' }, densityRadios),
      h(
        'button',
        {
          type: 'button',
          class: 'btn btn-primary btn-sm',
          dataset: { action: 'load-demo-mix' },
          onClick: () => appCtx.loadDemoMix(),
        },
        [icon('music', 14), 'Load Demo Mix (A + B)'],
      ),
      h(
        'button',
        {
          type: 'button',
          class: 'btn btn-secondary btn-sm',
          onClick: () => appCtx.openLocalFolderPicker(),
        },
        [icon('folder', 14), 'Open Folder'],
      ),
      reconnectFolderBtn,
      h(
        'button',
        {
          type: 'button',
          class: 'btn btn-secondary btn-sm',
          onClick: () => appCtx.openLocalFilePicker(),
        },
        [icon('upload', 14), 'Pick Files'],
      ),
    ]),
    h('div', { class: 'console-toolbar-group' }, [
      autoGainBtn,
      midiPill,
      h(
        'button',
        {
          type: 'button',
          class: 'btn btn-secondary btn-sm',
          onClick: () => {
            appCtx.actions.setDensity('automix');
            seedDemoSet();
          },
        },
        [icon('sparkles', 14), 'Demo Automix'],
      ),
    ]),
  ]);

  shell.appendChild(toolbar);

  let modeRefs = null;
  if (density === 'automix') {
    const automixHost = h('div');
    shell.appendChild(automixHost);
    rootEl.appendChild(shell);
    initAutomixView(automixHost, appCtx);
    modeRefs = { mode: 'automix', automixHost, shell };
  } else {
    modeRefs = buildProOrPartyView(shell, density);
    modeRefs.shell = shell;
    rootEl.appendChild(shell);
  }

  activeModeBuilt = density;
  consoleRefs = { ...modeRefs, midiPill, autoGainBtn, reconnectFolderBtn };
  updateFromStore();
  startMeterLoop();
}

function updateDeckView(deckRefs, deckId, stateDeck, engDeck) {
  deckRefs.titleEl.textContent = stateDeck.title || engDeck.track?.title || 'No track loaded';
  deckRefs.artistEl.textContent = stateDeck.artist || engDeck.track?.artist || 'Load Demo Mix, Local Folder, or Crate';

  const isMeasured = stateDeck.track?.provenance === 'measured' || engDeck.track?.provenance === 'measured';
  deckRefs.provenanceBadge.textContent = isMeasured ? 'LOCKED' : 'EST';
  deckRefs.provenanceBadge.className = isMeasured ? 'badge badge-live' : 'badge';

  const reason = stateDeck.playableReason || stateDeck.track?.playable_reason || '';
  if (stateDeck.error === 'drm_m4p' || reason === 'drm_m4p') {
    deckRefs.reasonBadge.textContent = 'M4P DRM blocked';
    deckRefs.reasonBadge.className = 'badge badge-alert';
  } else if (stateDeck.track?.source === 'demo' || reason === 'demo_synth') {
    deckRefs.reasonBadge.textContent = 'Demo Synth';
    deckRefs.reasonBadge.className = 'badge badge-info';
  } else if (stateDeck.track?.source === 'local_file') {
    deckRefs.reasonBadge.textContent = 'Local File';
    deckRefs.reasonBadge.className = 'badge badge-live';
  } else if (reason === 'transcode') {
    deckRefs.reasonBadge.textContent = stateDeck.loading ? 'Transcoding...' : 'Transcode';
    deckRefs.reasonBadge.className = 'badge badge-info';
  } else if (engDeck.track) {
    deckRefs.reasonBadge.textContent = 'Native';
    deckRefs.reasonBadge.className = 'badge badge-live';
  } else {
    deckRefs.reasonBadge.textContent = 'Empty';
    deckRefs.reasonBadge.className = 'badge';
  }

  const effBpm = engDeck.track ? engDeck.effectiveBpm : (stateDeck.bpm || 120);
  deckRefs.bpmEl.textContent = `${Number(effBpm || 120).toFixed(1)} BPM`;
  deckRefs.keyEl.textContent = `Key: ${engDeck.keyCamelot || stateDeck.keyCamelot || '--'}`;
  const trimSign = engDeck.effectiveTrimDb > 0 ? '+' : '';
  deckRefs.trimBadge.textContent = `Trim: ${trimSign}${(engDeck.effectiveTrimDb || 0).toFixed(1)} dB`;

  deckRefs.playBtn.setAttribute('aria-pressed', engDeck.playing ? 'true' : 'false');
  clear(deckRefs.playBtn);
  mount(deckRefs.playBtn, [icon(engDeck.playing ? 'pause' : 'play', 16), engDeck.playing ? 'Pause' : 'Play']);

  deckRefs.slipBtn.setAttribute('aria-pressed', engDeck.slipActive ? 'true' : 'false');
  deckRefs.slipBtn.className = engDeck.slipActive ? 'btn btn-primary btn-sm' : 'btn btn-ghost btn-sm';

  deckRefs.quantizeBtn.setAttribute('aria-pressed', engDeck.quantize ? 'true' : 'false');
  deckRefs.quantizeBtn.className = engDeck.quantize ? 'btn btn-primary btn-sm' : 'btn btn-ghost btn-sm';

  deckRefs.keyLockBtn.setAttribute('aria-pressed', engDeck.keyLock ? 'true' : 'false');
  deckRefs.keyLockBtn.className = engDeck.keyLock ? 'btn btn-primary btn-sm' : 'btn btn-ghost btn-sm';

  const locked = Boolean(stateDeck.deckLock);
  deckRefs.lockBtn.setAttribute('aria-pressed', locked ? 'true' : 'false');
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
    deckRefs.cuePads[i].classList.toggle('active', hasCue);
    deckRefs.cuePads[i].textContent = hasCue ? `${i + 1} (${formatTime(engDeck.cues[i])})` : `Cue ${i + 1}`;
  }

  for (const lp of deckRefs.loopPads) {
    const active = Boolean(engDeck.loop.active && Math.abs(engDeck.loop.beats - lp.beats) < 0.001);
    lp.btn.classList.toggle('active', active);
  }
}

function updateLiveReadouts() {
  if (!consoleRefs || !appCtx || consoleRefs.mode === 'automix') return;
  const engine = appCtx.engine;

  const stA = engine.getDeckState('A');
  const stB = engine.getDeckState('B');
  const posA = engine.getPlayheadSec('A');
  const posB = engine.getPlayheadSec('B');
  const remA = Math.max(0, (stA.durationSec || 0) - posA);
  const remB = Math.max(0, (stB.durationSec || 0) - posB);

  consoleRefs.deckA.timeEl.textContent = `${formatTime(posA)} / -${formatTime(remA)}`;
  consoleRefs.deckB.timeEl.textContent = `${formatTime(posB)} / -${formatTime(remB)}`;
  consoleRefs.waveBpmA.textContent = `${Number(stA.effectiveBpm || 120).toFixed(1)} ${stA.keyCamelot || '--'}`;
  consoleRefs.waveBpmB.textContent = `${Number(stB.effectiveBpm || 120).toFixed(1)} ${stB.keyCamelot || '--'}`;
  consoleRefs.waveTimeA.textContent = `-${formatTime(remA)}`;
  consoleRefs.waveTimeB.textContent = `-${formatTime(remB)}`;

  // Beat-phase alignment ratio between Deck A & Deck B
  const beatSecA = 60 / Math.max(45, stA.effectiveBpm || 120);
  const beatSecB = 60 / Math.max(45, stB.effectiveBpm || 120);
  const phA = ((posA - (stA.beatOffsetMs || 0) / 1000) / beatSecA) % 1;
  const phB = ((posB - (stB.beatOffsetMs || 0) / 1000) / beatSecB) % 1;
  let diff = Math.abs(phA - phB);
  if (diff > 0.5) diff = 1 - diff;
  const aligned = stA.track && stB.track ? 1 - diff * 2 : 0.5;
  consoleRefs.phaseFill.className = `phase-meter-fill ${scaleClass(aligned)}`;

  const lvA = engine.getDeckMeterLevel('A');
  const lvB = engine.getDeckMeterLevel('B');
  const lvM = engine.getMasterMeterLevel();
  const grDb = engine.getLimiterReductionDb();
  consoleRefs.mixer.vuFillA.className = `vu-fill scale-vertical ${scaleClass(lvA)}`;
  consoleRefs.mixer.vuFillB.className = `vu-fill scale-vertical ${scaleClass(lvB)}`;
  consoleRefs.mixer.limiterFill.className = `bar-fill ${scaleClass(lvM)}`;
  consoleRefs.mixer.limiterGrEl.textContent = `GR: ${grDb.toFixed(1)} dB`;
}

function updateFromStore() {
  if (!appCtx) return;
  const st = appCtx.store.getState();
  if (st.density !== activeModeBuilt) {
    buildConsoleScaffold();
    return;
  }
  if (!consoleRefs) return;

  if (consoleRefs.shell) {
    consoleRefs.shell.dataset.mobileStage = st.mobileStage || 'deckA';
  }

  if (consoleRefs.reconnectFolderBtn) {
    const showReconnect = Boolean(st.savedLocalFolder && !st.localFiles?.length);
    consoleRefs.reconnectFolderBtn.classList.toggle('hidden', !showReconnect);
    if (showReconnect && st.savedLocalFolder?.name) {
      clear(consoleRefs.reconnectFolderBtn);
      mount(consoleRefs.reconnectFolderBtn, [icon('refresh', 14), `Reconnect ${st.savedLocalFolder.name}`]);
    }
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

  if (consoleRefs.mode === 'automix') {
    refreshAutomixTargets();
    return;
  }

  if (consoleRefs.mobileStageTabs) {
    for (const btn of consoleRefs.mobileStageTabs.querySelectorAll('button[data-stage-id]')) {
      const act = btn.dataset.stageId === st.mobileStage;
      btn.classList.toggle('active', act);
      btn.setAttribute('aria-selected', act ? 'true' : 'false');
    }
  }

  const engA = appCtx.engine.getDeckState('A');
  const engB = appCtx.engine.getDeckState('B');

  updateDeckView(consoleRefs.deckA, 'A', st.decks.A, engA);
  updateDeckView(consoleRefs.deckB, 'B', st.decks.B, engB);

  const zoomSec = st.waveZoomSec || 8;
  consoleRefs.waveCtrlA.setWindowSec(zoomSec);
  consoleRefs.waveCtrlB.setWindowSec(zoomSec);
  if (Array.isArray(consoleRefs.zoomBtns)) {
    for (const b of consoleRefs.zoomBtns) {
      b.className = Number(b.dataset.zoomSec) === zoomSec ? 'chip active' : 'chip';
    }
  }

  consoleRefs.waveCtrlA.setPlaying(engA.playing);
  consoleRefs.overCtrlA.setPlaying(engA.playing);
  consoleRefs.deckA.jogCtrl.setPlaying(engA.playing);
  consoleRefs.waveCtrlB.setPlaying(engB.playing);
  consoleRefs.overCtrlB.setPlaying(engB.playing);
  consoleRefs.deckB.jogCtrl.setPlaying(engB.playing);
  consoleRefs.waveCtrlA.renderFrame();
  consoleRefs.overCtrlA.renderFrame();
  consoleRefs.waveCtrlB.renderFrame();
  consoleRefs.overCtrlB.renderFrame();
  consoleRefs.deckA.jogCtrl.renderFrame();
  consoleRefs.deckB.jogCtrl.renderFrame();

  const rel = camelotRelation(engA.keyCamelot || st.decks.A.keyCamelot, engB.keyCamelot || st.decks.B.keyCamelot);
  if (engA.track && engB.track && rel) {
    consoleRefs.camelotMatchBadge.textContent = `Key match: ${rel}`;
    consoleRefs.camelotMatchBadge.className = rel === 'CLASH' ? 'badge badge-alert' : 'badge badge-live';
  } else {
    consoleRefs.camelotMatchBadge.textContent = 'Harmonic link: load A & B';
    consoleRefs.camelotMatchBadge.className = 'badge';
  }

  consoleRefs.mixer.pflA.setAttribute('aria-pressed', engA.pfl ? 'true' : 'false');
  consoleRefs.mixer.pflA.className = engA.pfl ? 'btn btn-primary btn-sm' : 'btn btn-secondary btn-sm';
  consoleRefs.mixer.pflB.setAttribute('aria-pressed', engB.pfl ? 'true' : 'false');
  consoleRefs.mixer.pflB.className = engB.pfl ? 'btn btn-primary btn-sm' : 'btn btn-secondary btn-sm';
  consoleRefs.mixer.lufsTargetBtn.textContent = `Target: ${st.autoGainTargetLufs || -14} LUFS`;

  if (document.activeElement !== consoleRefs.mixer.crossfaderInput) {
    consoleRefs.mixer.crossfaderInput.value = String(st.crossfader ?? 0.5);
  }
  if (document.activeElement !== consoleRefs.dockCrossfader) {
    consoleRefs.dockCrossfader.value = String(st.crossfader ?? 0.5);
  }
  if (document.activeElement !== consoleRefs.mixer.masterSlider) {
    consoleRefs.mixer.masterSlider.value = String(st.masterVolume ?? 0.85);
  }
  const fusionLabel = FUSION_MODES.find((m) => m.id === st.crossfaderMode)?.label || 'Smooth';
  consoleRefs.dockFusionBtn.textContent = fusionLabel;
  if (consoleRefs.mixer.fusionSelect.value !== (st.crossfaderMode || 'smooth')) {
    consoleRefs.mixer.fusionSelect.value = st.crossfaderMode || 'smooth';
  }

  clear(consoleRefs.dockPlayA);
  mount(consoleRefs.dockPlayA, [icon(engA.playing ? 'pause' : 'play', 16), engA.playing ? 'Pause A' : 'Play A']);
  clear(consoleRefs.dockPlayB);
  mount(consoleRefs.dockPlayB, [icon(engB.playing ? 'pause' : 'play', 16), engB.playing ? 'Pause B' : 'Play B']);

  consoleRefs.mobileStages.syncPadStage();
  if (consoleRefs.mobileStages.mReconnectBtn) {
    const showReconnect = Boolean(st.savedLocalFolder && !st.localFiles?.length);
    consoleRefs.mobileStages.mReconnectBtn.classList.toggle('hidden', !showReconnect);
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
