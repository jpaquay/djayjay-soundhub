import { h, clear, mount } from './dom.js';
import { icon } from './icons.js';

const STORAGE_TOUR_SEEN = 'djayjay_tour_seen_v2';

const TOUR_STEPS_PARTY = [
  {
    title: '1. Load Tracks into Deck A & B',
    body: 'Tap Load on Deck A or B (or Crate above) to pick instant online tracks, paste a Spotify link, connect your Media Server, or open Demo Mix.',
    targetSelector: '#btn-open-crate',
    offerDemoBtn: true,
  },
  {
    title: '2. Hit Play & Let Auto-Helpers Work',
    body: 'Auto-Cue jumps right to the first beat, Auto-Gain evens out track loudness, and Auto-Sync matches BPM cleanly.',
    targetSelector: '[data-action="party-auto-strip"]',
  },
  {
    title: '3. Smooth 1-Tap Fade Between Tracks',
    body: 'Tap Fade to B (or slide the big crossfader) for a clean 4-second transition. Try Filter or Echo fusion modes for club-style blends.',
    targetSelector: '[data-crossfader="true"]',
  },
  {
    title: '4. Drop Beats & Voice in Beatbox',
    body: 'Switch to Beatbox in the top bar to layer drums, hold-to-record mic beatboxing, or grab live 4-beat loops straight from Deck A or B.',
    targetSelector: '[data-mode-pick="beatbox"]',
  },
  {
    title: '5. Connect Speakers Anytime',
    body: 'Open Outputs to route your live mix to Sonos speakers, Chromecast, or your device headphones.',
    targetSelector: '#btn-output-router',
  },
];

const TOUR_STEPS_PRO = [
  {
    title: '1. Pick Your Mode: Party, Pro, or Beatbox',
    body: 'Use Party for quick two-deck mixing, Pro for full jog wheels, 3-band/Stem EQ, Hot Cues, and Loops, or Beatbox for live drum and mic sampling.',
    targetSelector: '.header-mode-switch',
    offerDemoBtn: true,
  },
  {
    title: '2. Load Any Source from Crate (Cmd+K)',
    body: 'Browse instant Audius streams, match Spotify playlist links, connect Navidrome/OpenSubsonic or LAN DLNA servers, or drop local files.',
    targetSelector: '#btn-open-crate',
  },
  {
    title: '3. Beatgrid, Cue & Loop Precision',
    body: 'Scratch or nudge with the jog wheel, lock BPM with Sync, trigger 8 Hot Cues, and hold Momentary Loop Rolls on the beat.',
    targetSelector: '.deck-a .jog-surface',
  },
  {
    title: '4. 3-Band EQ, Stem EQ & Fusion Crossfader',
    body: 'Carve Vocals, Drums, Bass, or Harmonics in the center mixer, then blend smoothly across A and B with the Fusion Crossfader.',
    targetSelector: '.mixer-column .crossfader',
  },
  {
    title: '5. Live Beatbox & Hardware Outputs',
    body: 'Hop into Beatbox to record mic/deck loops, or open Outputs to cast live over Sonos and Chromecast.',
    targetSelector: '#btn-output-router',
  },
];

let guideDialog = null;
let tourCard = null;
let appCtx = null;
let tourActive = false;
let tourStepIdx = 0;
let highlightedEl = null;

function clearHighlight() {
  if (highlightedEl) {
    highlightedEl.classList.remove('tour-highlight');
    highlightedEl = null;
  }
}

function getActiveSteps() {
  const st = appCtx?.store?.getState();
  const isSmall = typeof window !== 'undefined' && window.innerWidth < 1024;
  const effMode = isSmall && st?.density === 'pro' ? 'party' : (st?.density || 'party');
  return effMode === 'pro' ? TOUR_STEPS_PRO : TOUR_STEPS_PARTY;
}

function renderTourStep() {
  if (!tourCard || !tourActive) return;
  clearHighlight();
  const steps = getActiveSteps();
  const idx = Math.max(0, Math.min(steps.length - 1, tourStepIdx));
  tourStepIdx = idx;
  const step = steps[idx];

  if (step.targetSelector) {
    const el = document.querySelector(step.targetSelector);
    if (el) {
      highlightedEl = el;
      el.classList.add('tour-highlight');
      el.scrollIntoView?.({ block: 'nearest', inline: 'nearest' });
    }
  }

  clear(tourCard);
  tourCard.classList.remove('hidden');

  const demoBtn = step.offerDemoBtn
    ? h('button', {
      type: 'button',
      class: 'btn btn-secondary btn-sm',
      onClick: () => appCtx?.loadDemoMix?.(),
    }, [icon('music', 14), 'Load Demo Mix'])
    : null;

  const prevBtn = h('button', {
    type: 'button',
    class: 'btn btn-ghost btn-sm',
    disabled: idx === 0,
    onClick: () => {
      tourStepIdx = Math.max(0, tourStepIdx - 1);
      renderTourStep();
    },
  }, [icon('arrowLeft', 14), 'Back']);

  const nextBtn = h('button', {
    type: 'button',
    class: 'btn btn-primary btn-sm',
    onClick: () => {
      if (idx >= steps.length - 1) {
        stopQuickTour();
      } else {
        tourStepIdx += 1;
        renderTourStep();
      }
    },
  }, idx >= steps.length - 1 ? [icon('check', 14), 'Finish'] : ['Next', icon('arrowRight', 14)]);

  mount(tourCard, [
    h('div', { class: 'tour-card-head' }, [
      h('span', { class: 'badge badge-info' }, `Step ${idx + 1} of ${steps.length}`),
      h('button', {
        type: 'button',
        class: 'btn btn-ghost btn-sm',
        'aria-label': 'Close tour',
        onClick: stopQuickTour,
      }, icon('close', 14)),
    ]),
    h('h3', { class: 'panel-card-title' }, step.title),
    h('p', { class: 'tour-card-body' }, step.body),
    h('div', { class: 'tour-card-actions' }, [
      demoBtn,
      h('div', { class: 'row-actions' }, [prevBtn, nextBtn]),
    ]),
  ]);
}

export function startQuickTour() {
  if (guideDialog?.open) guideDialog.close();
  tourActive = true;
  tourStepIdx = 0;
  try {
    window.localStorage?.setItem(STORAGE_TOUR_SEEN, '1');
  } catch {
    // ignore
  }
  renderTourStep();
}

export function stopQuickTour() {
  tourActive = false;
  clearHighlight();
  if (tourCard) {
    tourCard.classList.add('hidden');
    clear(tourCard);
  }
}

function buildGuideDialog() {
  if (!guideDialog) return;
  clear(guideDialog);

  const startTourBtn = h('button', {
    type: 'button',
    class: 'btn btn-primary',
    onClick: startQuickTour,
  }, [icon('wand', 16), 'Start Interactive Quick Tour']);

  const loadDemoBtn = h('button', {
    type: 'button',
    class: 'btn btn-secondary',
    onClick: async () => {
      await appCtx?.loadDemoMix?.();
      guideDialog.close();
    },
  }, [icon('music', 16), 'Load 2-Track Demo Mix']);

  const quickCards = h('div', { class: 'guide-cards-grid' }, [
    h('div', { class: 'guide-card' }, [
      h('h3', { class: 'panel-card-title' }, 'Party Mode (Recommended Start)'),
      h('p', { class: 'deck-track-artist' }, 'Two clean decks with Auto-Cue, Auto-Gain, Auto-Sync, and one-tap Fade to A or B. Default on phones and quick sessions.'),
    ]),
    h('div', { class: 'guide-card' }, [
      h('h3', { class: 'panel-card-title' }, 'Stream, Spotify Link & LAN Media'),
      h('p', { class: 'deck-track-artist' }, 'Open Crate to play instant Audius sets, auto-match any Spotify playlist link, or discover Navidrome and DLNA media servers on your Wi-Fi.'),
    ]),
    h('div', { class: 'guide-card' }, [
      h('h3', { class: 'panel-card-title' }, 'Beatbox Studio'),
      h('p', { class: 'deck-track-artist' }, 'Tap 8 drum pads, hold Mic to record your own vocal beatbox, grab 4-beat loops from Deck A or B, and sequence 16 steps.'),
    ]),
    h('div', { class: 'guide-card' }, [
      h('h3', { class: 'panel-card-title' }, 'Pro Mode (Desktop & Large Tablets)'),
      h('p', { class: 'deck-track-artist' }, 'Full dual-deck booth with jog wheels, 3-band EQ, 4-band Stem EQ, 8 Hot Cues, Momentary Loop Rolls, and MIDI Learn.'),
    ]),
  ]);

  const videoNote = h('div', { class: 'guide-video-box' }, [
    h('div', { class: 'row-actions' }, [
      icon('video', 18),
      h('strong', null, 'Beginner Walkthrough Video'),
    ]),
    h('p', { class: 'deck-track-artist' }, 'A narrated 60-second MP4 walkthrough lives in the repository at docs/tutorials/djayjay-quickstart.mp4 covering Party Mode, Crate loading, Beatbox, and Pro Mode.'),
  ]);

  mount(guideDialog, h('div', { class: 'crate-dialog-inner' }, [
    h('div', { class: 'crate-dialog-head' }, [
      h('div', { class: 'row-actions' }, [
        icon('help', 18),
        h('h2', { class: 'panel-card-title' }, 'DJayJay Quick Guide'),
      ]),
      h('button', {
        type: 'button',
        class: 'btn btn-ghost btn-sm',
        'aria-label': 'Close guide',
        onClick: () => guideDialog.close(),
      }, icon('close', 16)),
    ]),
    h('div', { class: 'crate-dialog-body' }, [
      h('p', { class: 'privacy-lead' }, 'New to DJing? Start in Party Mode with Auto-Cue and Auto-Sync on, or run the 60-second spotlight tour below.'),
      h('div', { class: 'toolbar' }, [startTourBtn, loadDemoBtn]),
      quickCards,
      videoNote,
    ]),
  ]));
}

export function initQuickTour(dialogEl, cardEl, ctx) {
  guideDialog = dialogEl;
  tourCard = cardEl;
  appCtx = ctx;
  buildGuideDialog();
  guideDialog?.addEventListener('click', (ev) => {
    if (ev.target === guideDialog) guideDialog.close?.();
  });
}

export function openGuideDialog() {
  if (!guideDialog) return;
  buildGuideDialog();
  if (!guideDialog.open) {
    guideDialog.showModal();
  }
}

export function hasSeenTour() {
  try {
    return window.localStorage?.getItem(STORAGE_TOUR_SEEN) === '1';
  } catch {
    return true;
  }
}
