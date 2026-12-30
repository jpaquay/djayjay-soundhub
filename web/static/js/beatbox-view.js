import { h, clear, mount } from './dom.js';
import { icon } from './icons.js';

const PRESETS = [
  { id: 'house', label: 'House 4/4' },
  { id: 'hiphop', label: 'Hip-Hop' },
  { id: 'electro', label: 'Electro Break' },
  { id: 'clear', label: 'Clear Grid' },
];

function renderPeakBars(peaks) {
  const wrap = h('div', { class: 'beatbox-pad-peaks', 'aria-hidden': 'true' });
  const list = Array.isArray(peaks) && peaks.length ? peaks : [0.2, 0.5, 0.8, 0.45, 0.7, 0.3, 0.6, 0.25];
  for (let i = 0; i < Math.min(12, list.length); i += 1) {
    const v = Math.max(0.05, Math.min(1, Number(list[i]) || 0.05));
    const step = Math.max(1, Math.min(20, Math.round(v * 20)));
    wrap.appendChild(h('span', { class: `beatbox-peak-bar scale-vertical scale-${step}` }));
  }
  return wrap;
}

export function initBeatboxView(container, appCtx) {
  const bb = appCtx?.beatbox;
  if (!container || !bb) return () => {};

  clear(container);
  bb.hydrateFromIndexedDB().catch(() => {});

  const root = h('div', { class: 'beatbox-shell', role: 'region', 'aria-label': 'Beatbox Studio' });

  // Transport & Bank Header
  const playBtn = h('button', {
    type: 'button',
    class: 'btn btn-primary btn-sm',
    'aria-pressed': bb.isPlaying ? 'true' : 'false',
    onClick: () => bb.toggleSequencer(),
  }, [icon(bb.isPlaying ? 'stop' : 'play', 16), bb.isPlaying ? 'Stop Loop' : 'Play Loop']);

  const bpmReadout = h('span', { class: 'badge tabular' }, `${Math.round(bb.bpm)} BPM`);
  const bpmDownBtn = h('button', {
    type: 'button',
    class: 'btn btn-ghost btn-sm',
    'aria-label': 'Decrease Beatbox BPM',
    onClick: () => bb.setBpm(bb.bpm - 2),
  }, '-2');
  const bpmUpBtn = h('button', {
    type: 'button',
    class: 'btn btn-ghost btn-sm',
    'aria-label': 'Increase Beatbox BPM',
    onClick: () => bb.setBpm(bb.bpm + 2),
  }, '+2');

  const syncDeckBtn = h('button', {
    type: 'button',
    class: bb.syncToDeck ? 'chip active' : 'chip',
    'aria-pressed': bb.syncToDeck ? 'true' : 'false',
    onClick: () => bb.setSyncToDeck(!bb.syncToDeck),
  }, [icon('sync', 14), 'Sync Decks']);

  const presetSelect = h('select', {
    class: 'select-ctrl',
    'aria-label': 'Beatbox groove preset',
    onChange: (ev) => bb.applyPreset(ev.target.value),
  }, PRESETS.map((p) => h('option', { value: p.id, selected: p.id === bb.presetName }, p.label)));

  const bankABtn = h('button', {
    type: 'button',
    class: bb.bank === 0 ? 'chip active' : 'chip',
    'aria-pressed': bb.bank === 0 ? 'true' : 'false',
    onClick: () => bb.setBank(0),
  }, 'Bank A (Kit)');
  const bankBBtn = h('button', {
    type: 'button',
    class: bb.bank === 1 ? 'chip active' : 'chip',
    'aria-pressed': bb.bank === 1 ? 'true' : 'false',
    onClick: () => bb.setBank(1),
  }, 'Bank B (Custom)');

  const topBar = h('div', { class: 'beatbox-topbar panel-card' }, [
    h('div', { class: 'row-actions' }, [playBtn, bpmDownBtn, bpmReadout, bpmUpBtn, syncDeckBtn]),
    h('div', { class: 'row-actions' }, [
      presetSelect,
      h('div', { class: 'chip-group', role: 'group', 'aria-label': 'Sample bank' }, [bankABtn, bankBBtn]),
    ]),
  ]);

  // 8-Pad Performance Grid
  const padGrid = h('div', { class: 'beatbox-pad-grid', role: 'group', 'aria-label': 'Beatbox trigger pads' });
  const padButtons = [];

  function buildPadGrid() {
    clear(padGrid);
    padButtons.length = 0;
    const bankPads = bb.getBankPads();
    bankPads.forEach((pad, localIdx) => {
      const slot = pad.slot;
      const isSelected = slot === bb.selectedSlot;
      const isRec = bb.micRecordingSlot === slot;
      const srcLabel = pad.sourceType === 'mic'
        ? 'Mic'
        : pad.sourceType === 'deck'
          ? 'Deck'
          : pad.sourceType === 'crate'
            ? 'Crate'
            : 'Synth';

      const triggerPad = () => {
        bb.selectPad(slot);
        bb.trigger(slot, 0.92);
        btn.classList.add('hit');
        setTimeout(() => btn.classList.remove('hit'), 130);
      };
      const btn = h('button', {
        type: 'button',
        class: `beatbox-pad${isSelected ? ' selected' : ''}${isRec ? ' recording' : ''}${pad.activeSource ? ' looping' : ''}`,
        dataset: { slot: String(slot), lane: String(localIdx) },
        'aria-label': `${pad.name} (${srcLabel} pad)`,
        'aria-pressed': isSelected ? 'true' : 'false',
        onPointerdown: (ev) => {
          ev.preventDefault();
          triggerPad();
        },
        onClick: (ev) => {
          // Handle keyboard Enter/Space activations without double-firing on pointer clicks.
          if (ev.detail === 0) triggerPad();
        },
      }, [
        h('div', { class: 'beatbox-pad-head' }, [
          h('span', { class: 'beatbox-pad-name' }, pad.name),
          h('span', { class: 'badge' }, srcLabel),
        ]),
        renderPeakBars(pad.peaks),
      ]);
      padButtons.push({ slot, btn });
      padGrid.appendChild(btn);
    });
  }

  // Selected Pad Studio Strip (Mic Record, Grab Deck A/B, From Crate, Pitch, Volume)
  const selectedTitle = h('h3', { class: 'panel-card-title' }, 'Pad Studio');
  const micStatusEl = h('span', { class: 'deck-track-artist' }, 'Hold Mic to record up to 6s cleanly in browser (use headphones near speakers).');

  let recHolding = false;
  const micBtn = h('button', {
    type: 'button',
    class: 'btn btn-danger btn-sm',
    'aria-pressed': 'false',
    'aria-label': 'Hold to Record Mic into selected pad',
    onPointerdown: async (ev) => {
      ev.preventDefault();
      if (recHolding) return;
      recHolding = true;
      micBtn.setAttribute('aria-pressed', 'true');
      micStatusEl.textContent = 'Recording microphone... release to trim and save.';
      try {
        await bb.startMicRecord(bb.selectedSlot);
      } catch (err) {
        recHolding = false;
        micBtn.setAttribute('aria-pressed', 'false');
        micStatusEl.textContent = err.message || 'Microphone access declined.';
        appCtx.toast(err.message || 'Microphone access unavailable', 'alert');
      }
    },
    onPointerup: async () => {
      if (!recHolding) return;
      recHolding = false;
      micBtn.setAttribute('aria-pressed', 'false');
      const saved = await bb.stopMicRecord();
      micStatusEl.textContent = saved
        ? `Saved recording to ${saved.name}. Tap pad to play!`
        : 'Recording too short. Hold Mic while beatboxing or speaking.';
    },
    onPointercancel: async () => {
      if (!recHolding) return;
      recHolding = false;
      micBtn.setAttribute('aria-pressed', 'false');
      await bb.stopMicRecord();
    },
  }, [icon('mic', 14), 'Hold to Record Mic']);

  const grabABtn = h('button', {
    type: 'button',
    class: 'btn btn-secondary btn-sm',
    onClick: async () => {
      try {
        const pad = await bb.grabFromDeck(bb.selectedSlot, 'A', 4);
        appCtx.toast(`Grabbed 4-beat slice from Deck A into ${pad?.name || 'pad'}`, 'live');
      } catch (err) {
        appCtx.toast(err.message, 'alert');
      }
    },
  }, 'Grab Deck A');

  const grabBBtn = h('button', {
    type: 'button',
    class: 'btn btn-secondary btn-sm',
    onClick: async () => {
      try {
        const pad = await bb.grabFromDeck(bb.selectedSlot, 'B', 4);
        appCtx.toast(`Grabbed 4-beat slice from Deck B into ${pad?.name || 'pad'}`, 'live');
      } catch (err) {
        appCtx.toast(err.message, 'alert');
      }
    },
  }, 'Grab Deck B');

  const fromCrateBtn = h('button', {
    type: 'button',
    class: 'btn btn-secondary btn-sm',
    onClick: () => {
      const targetSlot = bb.selectedSlot;
      appCtx.openCrate({
        onPickForBeatbox: async (track) => {
          try {
            appCtx.toast(`Sampling ${track.title || 'track'} into pad...`, 'info');
            const pad = await bb.loadAudioTrackToPad(targetSlot, track);
            appCtx.toast(`Loaded sample into ${pad?.name || 'pad'}`, 'live');
          } catch (err) {
            appCtx.toast(`Sample load failed: ${err.message}`, 'alert');
          }
        },
      });
    },
  }, [icon('search', 14), 'From Crate']);

  const loopToggleBtn = h('button', {
    type: 'button',
    class: 'btn btn-ghost btn-sm',
    'aria-pressed': 'false',
    onClick: () => {
      const pad = bb.getSelectedPad();
      bb.setPadParams(pad.slot, { loop: !pad.loop });
    },
  }, [icon('loop', 14), 'Loop Pad']);

  const resetPadBtn = h('button', {
    type: 'button',
    class: 'btn btn-ghost btn-sm',
    onClick: () => bb.resetPad(bb.selectedSlot),
  }, 'Reset');

  const pitchLabel = h('span', { class: 'tabular' }, '0 st');
  const pitchSlider = h('input', {
    type: 'range',
    class: 'range-touch',
    min: '-12',
    max: '12',
    step: '1',
    value: '0',
    'aria-label': 'Selected pad pitch shift',
    'aria-valuetext': '0 semitones',
    onInput: (ev) => {
      const st = Number(ev.target.value);
      pitchLabel.textContent = `${st > 0 ? '+' : ''}${st} st`;
      pitchSlider.setAttribute('aria-valuetext', `${st} semitones`);
      bb.setPadParams(bb.selectedSlot, { pitchSemitones: st });
    },
  });

  const gainLabel = h('span', { class: 'tabular' }, '90%');
  const gainSlider = h('input', {
    type: 'range',
    class: 'range-touch',
    min: '0.1',
    max: '1.5',
    step: '0.05',
    value: '0.9',
    'aria-label': 'Selected pad volume',
    'aria-valuetext': '90 percent',
    onInput: (ev) => {
      const g = Number(ev.target.value);
      const pct = Math.round(g * 100);
      gainLabel.textContent = `${pct}%`;
      gainSlider.setAttribute('aria-valuetext', `${pct} percent`);
      bb.setPadParams(bb.selectedSlot, { gain: g });
    },
  });

  const studioCard = h('section', { class: 'panel-card beatbox-studio-card', 'aria-label': 'Selected Pad Controls' }, [
    h('div', { class: 'panel-card-head' }, [
      selectedTitle,
      h('div', { class: 'row-actions' }, [loopToggleBtn, resetPadBtn]),
    ]),
    h('div', { class: 'toolbar' }, [micBtn, grabABtn, grabBBtn, fromCrateBtn]),
    micStatusEl,
    h('div', { class: 'beatbox-sliders-row' }, [
      h('div', { class: 'control-pair' }, [
        h('div', { class: 'control-label' }, [h('span', null, 'Pitch'), pitchLabel]),
        pitchSlider,
      ]),
      h('div', { class: 'control-pair' }, [
        h('div', { class: 'control-label' }, [h('span', null, 'Level'), gainLabel]),
        gainSlider,
      ]),
    ]),
  ]);

  // 16-Step Sequencer Grid
  const seqTitle = h('h3', { class: 'panel-card-title' }, '16-Step Sequencer');
  const seqRowsWrap = h('div', { class: 'beatbox-seq-rows', role: 'group', 'aria-label': '16-step beat sequencer' });
  const stepCells = [];

  function buildSequencerGrid() {
    clear(seqRowsWrap);
    stepCells.length = 0;
    const bankPads = bb.getBankPads();
    const selectedLane = bb.selectedSlot % 8;

    bankPads.forEach((pad, laneIdx) => {
      const isSelectedLane = laneIdx === selectedLane;
      const laneRow = h('div', { class: `beatbox-seq-row${isSelectedLane ? ' lane-selected' : ''}` });
      const laneBtn = h('button', {
        type: 'button',
        class: `beatbox-seq-label${isSelectedLane ? ' active' : ''}`,
        onClick: () => bb.selectPad(pad.slot),
      }, pad.name);
      laneRow.appendChild(laneBtn);

      const cellsRow = h('div', { class: 'beatbox-seq-cells' });
      const rowCells = [];
      for (let s = 0; s < 16; s += 1) {
        const active = Boolean(bb.pattern[laneIdx][s]);
        const cell = h('button', {
          type: 'button',
          class: `beatbox-step${active ? ' on' : ''}${s % 4 === 0 ? ' downbeat' : ''}`,
          'aria-label': `${pad.name} step ${s + 1}`,
          'aria-pressed': active ? 'true' : 'false',
          onClick: () => bb.toggleStep(laneIdx, s),
        });
        rowCells.push(cell);
        cellsRow.appendChild(cell);
      }
      stepCells.push(rowCells);
      laneRow.appendChild(cellsRow);
      seqRowsWrap.appendChild(laneRow);
    });
  }

  const seqCard = h('section', { class: 'panel-card beatbox-seq-card', 'aria-label': '16-Step Loop Sequencer' }, [
    h('div', { class: 'panel-card-head' }, [
      seqTitle,
      h('span', { class: 'deck-track-artist' }, 'Tap steps to build a groove alongside Deck A and B'),
    ]),
    seqRowsWrap,
  ]);

  function syncUI(ev = {}) {
    if (ev.type === 'step') {
      for (const row of stepCells) {
        for (let s = 0; s < row.length; s += 1) {
          row[s].classList.toggle('step-now', s === ev.step);
        }
      }
      return;
    }

    playBtn.setAttribute('aria-pressed', bb.isPlaying ? 'true' : 'false');
    clear(playBtn);
    mount(playBtn, [icon(bb.isPlaying ? 'stop' : 'play', 16), bb.isPlaying ? 'Stop Loop' : 'Play Loop']);

    const deckA = appCtx.engine.getDeckState('A');
    const deckB = appCtx.engine.getDeckState('B');
    const liveBpm = bb.syncToDeck
      ? (deckA.playing ? deckA.effectiveBpm : deckB.playing ? deckB.effectiveBpm : bb.bpm)
      : bb.bpm;
    bpmReadout.textContent = `${Math.round(liveBpm)} BPM`;
    syncDeckBtn.className = bb.syncToDeck ? 'chip active' : 'chip';
    syncDeckBtn.setAttribute('aria-pressed', bb.syncToDeck ? 'true' : 'false');

    bankABtn.className = bb.bank === 0 ? 'chip active' : 'chip';
    bankABtn.setAttribute('aria-pressed', bb.bank === 0 ? 'true' : 'false');
    bankBBtn.className = bb.bank === 1 ? 'chip active' : 'chip';
    bankBBtn.setAttribute('aria-pressed', bb.bank === 1 ? 'true' : 'false');
    if (presetSelect.value !== bb.presetName && PRESETS.some((p) => p.id === bb.presetName)) {
      presetSelect.value = bb.presetName;
    }

    const pad = bb.getSelectedPad();
    selectedTitle.textContent = `Pad Studio: ${pad.name}`;
    loopToggleBtn.setAttribute('aria-pressed', pad.loop ? 'true' : 'false');
    loopToggleBtn.className = pad.loop ? 'btn btn-primary btn-sm' : 'btn btn-ghost btn-sm';
    const pitchVal = pad.pitchSemitones || 0;
    pitchSlider.value = String(pitchVal);
    pitchLabel.textContent = `${pitchVal > 0 ? '+' : ''}${pitchVal} st`;
    pitchSlider.setAttribute('aria-valuetext', `${pitchVal} semitones`);
    const gainVal = pad.gain || 0.9;
    const gainPct = Math.round(gainVal * 100);
    gainSlider.value = String(gainVal);
    gainLabel.textContent = `${gainPct}%`;
    gainSlider.setAttribute('aria-valuetext', `${gainPct} percent`);

    buildPadGrid();
    buildSequencerGrid();
  }

  buildPadGrid();
  buildSequencerGrid();
  syncUI();

  const unsub = bb.subscribe((ev) => syncUI(ev));
  mount(root, topBar, padGrid, studioCard, seqCard);
  container.appendChild(root);

  return () => {
    unsub();
  };
}
