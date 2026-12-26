import { apiGet, apiPost } from './api.js';
import { camelotCompatibility, camelotRelation } from './camelot.js';
import { clamp, formatTime, h, clear, mount } from './dom.js';
import { icon } from './icons.js';

const ARC_MODES = [
  { id: 'harmonic', label: 'Harmonic Blend' },
  { id: 'warm_up', label: 'Warm-up' },
  { id: 'peak', label: 'Peak Time' },
  { id: 'cooldown', label: 'Cool-down' },
];

let hostContainer = null;
let appCtx = null;

const viewState = {
  arcMode: 'harmonic',
  allowTranscode: false,
  targetSpec: 'browser',
  planning: false,
  plan: null,
  error: null,
  liveMix: {
    active: false,
    tracks: [],
    index: 0,
    activeDeck: 'A',
    prewarmedIndex: -1,
    timerId: null,
    crossfadeTimerId: null,
    transitioning: false,
    statusText: 'Idle',
  },
};

let domRefs = null;

function trackDisplayTitle(t) {
  const artist = String(t?.artist || '').trim();
  const title = String(t?.title || 'Untitled').trim();
  return artist ? `${artist} - ${title}` : title;
}

function formatBpm(t) {
  const v = Number(t?.bpm);
  return Number.isFinite(v) && v > 0 ? `${Math.round(v * 10) / 10} BPM` : 'Auto BPM';
}

function camelotBadgeClass(rel) {
  if (rel === '=' || rel === '+1' || rel === '-1' || rel === 'REL') return 'badge badge-live';
  if (rel === '+2' || rel === '-2') return 'badge badge-info';
  return 'badge badge-alert';
}

function pickDefaultHardwareTarget(outputs) {
  const activeFam = outputs?.active_family;
  const activeId = outputs?.active_target_id;
  if ((activeFam === 'sonos' || activeFam === 'cast') && activeId) {
    return `${activeFam}:${activeId}`;
  }
  const rooms = Array.isArray(outputs?.sonos_rooms) ? outputs.sonos_rooms : [];
  const coord = rooms.find((r) => r.is_coordinator) || rooms[0];
  if (coord) return `sonos:${coord.id}`;
  const casts = Array.isArray(outputs?.cast_devices) ? outputs.cast_devices : [];
  const onlineCast = casts.find((d) => d.online && d.allowlisted !== false) || casts[0];
  if (onlineCast) return `cast:${onlineCast.id}`;
  return 'browser';
}

function parseTargetSpec(spec) {
  if (!spec || spec === 'browser') {
    return { family: 'browser', targetId: null };
  }
  const idx = spec.indexOf(':');
  if (idx <= 0) return { family: 'browser', targetId: null };
  return { family: spec.slice(0, idx), targetId: spec.slice(idx + 1) };
}

function clearLiveTimers() {
  if (viewState.liveMix.timerId) {
    clearInterval(viewState.liveMix.timerId);
    viewState.liveMix.timerId = null;
  }
  if (viewState.liveMix.crossfadeTimerId) {
    clearInterval(viewState.liveMix.crossfadeTimerId);
    viewState.liveMix.crossfadeTimerId = null;
  }
}

export function stopLiveAutomix() {
  clearLiveTimers();
  const wasActive = viewState.liveMix.active;
  viewState.liveMix.active = false;
  viewState.liveMix.transitioning = false;
  viewState.liveMix.prewarmedIndex = -1;
  viewState.liveMix.statusText = 'Stopped';

  if (appCtx?.engine) {
    appCtx.engine.stopRelay();
    if (wasActive) {
      appCtx.engine.pause('A');
      appCtx.engine.pause('B');
    }
  }
  renderView();
}

function buildTargetSelectOptions(selectEl) {
  const state = appCtx?.store?.getState();
  const outputs = state?.outputs || {};
  const rooms = Array.isArray(outputs.sonos_rooms) ? outputs.sonos_rooms : [];
  const casts = Array.isArray(outputs.cast_devices) ? outputs.cast_devices : [];

  const opts = [h('option', { value: 'browser' }, 'Browser Monitors (Local Web Audio)')];
  for (const r of rooms) {
    if (!r.is_coordinator && rooms.some((other) => other.id === r.coordinator_id)) {
      continue;
    }
    opts.push(h('option', { value: `sonos:${r.id}` }, `Sonos: ${r.name || r.id}`));
  }
  for (const d of casts) {
    const suffix = d.online ? '' : ' (offline)';
    opts.push(h('option', { value: `cast:${d.id}` }, `Cast: ${d.name || d.id}${suffix}`));
  }

  clear(selectEl);
  mount(selectEl, opts);
  const hasVal = Array.from(selectEl.options).some((o) => o.value === viewState.targetSpec);
  selectEl.value = hasVal ? viewState.targetSpec : 'browser';
  viewState.targetSpec = selectEl.value;
}

async function runCrossfaderFusionSwap(fromDeck, toDeck, durationMs = 6000) {
  const engine = appCtx?.engine;
  if (!engine) return;

  viewState.liveMix.transitioning = true;
  viewState.liveMix.statusText = `Mixing ${fromDeck} to ${toDeck} via Crossfader Fusion`;
  renderLiveStatus();

  try {
    engine.syncDeck(toDeck);
    await engine.play(toDeck);
  } catch (err) {
    viewState.liveMix.transitioning = false;
    appCtx?.toast?.(`Automix transition error: ${err.message}`, 'alert');
    return;
  }

  const startX = fromDeck === 'A' ? 0 : 1;
  const endX = toDeck === 'B' ? 1 : 0;
  const audioCtx = engine.getContext();
  const startAudio = audioCtx ? audioCtx.currentTime : performance.now() / 1000;
  const durSec = Math.max(2, durationMs / 1000);

  if (viewState.liveMix.crossfadeTimerId) {
    clearInterval(viewState.liveMix.crossfadeTimerId);
  }

  viewState.liveMix.crossfadeTimerId = setInterval(() => {
    if (!viewState.liveMix.active) {
      clearInterval(viewState.liveMix.crossfadeTimerId);
      viewState.liveMix.crossfadeTimerId = null;
      return;
    }
    const nowAudio = audioCtx ? audioCtx.currentTime : performance.now() / 1000;
    const u = clamp((nowAudio - startAudio) / durSec, 0, 1);
    const nextX = startX + (endX - startX) * u;
    engine.setCrossfader(nextX);
    appCtx?.actions?.setCrossfader(nextX);

    if (u >= 1) {
      clearInterval(viewState.liveMix.crossfadeTimerId);
      viewState.liveMix.crossfadeTimerId = null;
      engine.pause(fromDeck);
      engine.startTempoRecovery(toDeck, 1.0);
      viewState.liveMix.activeDeck = toDeck;
      viewState.liveMix.index += 1;
      viewState.liveMix.transitioning = false;
      viewState.liveMix.statusText = `Playing track ${viewState.liveMix.index + 1} of ${viewState.liveMix.tracks.length} on Deck ${toDeck}`;
      renderView();
    }
  }, 50);
}

async function startLiveRelayAutomix() {
  const tracks = viewState.plan?.ordered_tracks || [];
  if (!tracks.length) {
    appCtx?.toast?.('No tracks in set plan to mix', 'alert');
    return;
  }

  const engine = appCtx?.engine;
  if (!engine) return;

  stopLiveAutomix();

  try {
    await engine.resume();
    const { family, targetId } = parseTargetSpec(viewState.targetSpec);

    if (family === 'sonos' || family === 'cast') {
      const sampleRate = engine.getContext()?.sampleRate || 48000;
      const res = await apiPost('api/outputs/select', {
        family,
        target_id: targetId,
        mode: 'live_relay',
        sample_rate: sampleRate,
      });
      appCtx?.actions?.setOutputs(res);
      appCtx?.engine?.setMonitorMuted(Boolean(res.monitor_muted));
      const sid = res.relay_session_id || res.session_id || res.sid;
      if (sid) {
        await engine.startRelay(sid);
      }
    } else {
      await apiPost('api/outputs/select', { family: 'browser' }).catch(() => null);
      engine.setMonitorMuted(false);
    }

    engine.setCrossfader(0);
    appCtx?.actions?.setCrossfader(0);
    engine.setCrossfaderMode('filter');

    viewState.liveMix.active = true;
    viewState.liveMix.tracks = tracks.slice();
    viewState.liveMix.index = 0;
    viewState.liveMix.activeDeck = 'A';
    viewState.liveMix.prewarmedIndex = -1;
    viewState.liveMix.transitioning = false;
    viewState.liveMix.statusText = `Loading opener on Deck A: ${trackDisplayTitle(tracks[0])}`;
    renderView();

    await appCtx.loadDeck('A', tracks[0]);
    await engine.play('A');

    viewState.liveMix.statusText = `Playing track 1 of ${tracks.length} on Deck A`;
    renderLiveStatus();

    viewState.liveMix.timerId = setInterval(async () => {
      if (!viewState.liveMix.active) return;

      const idx = viewState.liveMix.index;
      const curDeck = viewState.liveMix.activeDeck;
      const nextDeck = curDeck === 'A' ? 'B' : 'A';
      const nextIdx = idx + 1;

      if (nextIdx >= viewState.liveMix.tracks.length) {
        const st = engine.getDeckState(curDeck);
        if (!st.playing && st.durationSec > 0 && st.playheadSec >= st.durationSec - 1) {
          stopLiveAutomix();
          appCtx?.toast?.('Live Automix set complete', 'live');
        }
        return;
      }

      const st = engine.getDeckState(curDeck);
      const pos = engine.getPlayheadSec(curDeck);
      const dur = st.durationSec || 0;
      if (dur <= 0) return;

      const mixOutSec = st.mixOutMs > 0 && st.mixOutMs / 1000 < dur - 4
        ? st.mixOutMs / 1000
        : Math.max(dur * 0.7, dur - 10);
      const remainingToMixOut = mixOutSec - pos;

      if (remainingToMixOut <= 22 && viewState.liveMix.prewarmedIndex !== nextIdx) {
        viewState.liveMix.prewarmedIndex = nextIdx;
        const nextTrack = viewState.liveMix.tracks[nextIdx];
        viewState.liveMix.statusText = `Pre-warming track ${nextIdx + 1} onto Deck ${nextDeck}`;
        renderLiveStatus();
        appCtx.loadDeck(nextDeck, nextTrack).catch(() => {});
      }

      if (remainingToMixOut <= 0.25 && !viewState.liveMix.transitioning) {
        const nextSt = engine.getDeckState(nextDeck);
        if (nextSt.track) {
          runCrossfaderFusionSwap(curDeck, nextDeck, 6000);
        }
      }
    }, 400);
  } catch (err) {
    stopLiveAutomix();
    appCtx?.toast?.(`Live Automix failed: ${err.message}`, 'alert');
  }
}

function sequenceLocally(tracks, arcMode) {
  const pool = tracks.filter((t) => t.playable_reason !== 'drm_m4p' && t.playable_reason !== 'unsupported');
  if (!pool.length) return { ordered_tracks: [], transitions: [], skipped: [] };

  const sortedByEnergy = pool.slice().sort((a, b) => (a.energy ?? 0.5) - (b.energy ?? 0.5));
  let startIdx = 0;
  if (arcMode === 'peak') startIdx = sortedByEnergy.length - 1;
  else if (arcMode === 'cooldown') startIdx = Math.floor(sortedByEnergy.length / 2);

  const remaining = sortedByEnergy.slice();
  const ordered = [remaining.splice(startIdx, 1)[0]];
  const transitions = [];

  while (remaining.length) {
    const prev = ordered[ordered.length - 1];
    let bestIdx = 0;
    let bestScore = -1;
    for (let i = 0; i < remaining.length; i += 1) {
      const cand = remaining[i];
      const compat = camelotCompatibility(prev.key_camelot || '8A', cand.key_camelot || '8A');
      const bpmA = Number(prev.bpm || 120);
      const bpmB = Number(cand.bpm || 120);
      const bpmPenalty = Math.abs(bpmB - bpmA) / Math.max(60, bpmA);
      const score = compat * 1.5 - bpmPenalty;
      if (score > bestScore) {
        bestScore = score;
        bestIdx = i;
      }
    }
    const next = remaining.splice(bestIdx, 1)[0];
    const rel = camelotRelation(prev.key_camelot || '8A', next.key_camelot || '8A') || '=';
    const bpmDeltaPct = prev.bpm && next.bpm
      ? Math.round(((next.bpm - prev.bpm) / prev.bpm) * 1000) / 10
      : 0;
    transitions.push({ camelot: rel, bpm_delta_pct: bpmDeltaPct, score: Math.round(bestScore * 100) / 100 });
    ordered.push(next);
  }

  return { ordered_tracks: ordered, transitions, resolved_arc: arcMode, skipped: [] };
}

export function seedDemoSet() {
  const demo = appCtx?.store?.getState()?.demoTracks || [];
  if (!demo.length) return;
  viewState.plan = sequenceLocally(demo, viewState.arcMode);
  viewState.error = null;
  renderView();
}

async function seedFromLibraryOrDemo() {
  try {
    const res = await apiGet('api/tracks?limit=16');
    const tracks = Array.isArray(res?.tracks) ? res.tracks : [];
    if (tracks.length > 0) {
      await loadSetPlan(tracks.map((t) => t.id));
      return;
    }
  } catch {
    // Fallback to local/demo
  }
  const st = appCtx?.store?.getState();
  const local = Array.isArray(st?.localFiles) ? st.localFiles : [];
  const demo = Array.isArray(st?.demoTracks) ? st.demoTracks : [];
  const source = local.length ? local : demo;
  viewState.plan = sequenceLocally(source, viewState.arcMode);
  renderView();
}

function seedFromQueue() {
  const st = appCtx?.store?.getState();
  const q = st?.crate?.queue || [];
  if (q.length) {
    const allLib = q.every((t) => t.source === 'library' && t.id != null);
    if (allLib) {
      loadSetPlan(q.map((t) => t.id));
    } else {
      viewState.plan = sequenceLocally(q, viewState.arcMode);
      renderView();
    }
  } else {
    seedFromLibraryOrDemo();
  }
}

function renderLiveStatus() {
  if (!domRefs?.liveStatusEl) return;
  domRefs.liveStatusEl.textContent = viewState.liveMix.statusText;
  if (domRefs.stopBtn) {
    domRefs.stopBtn.disabled = !viewState.liveMix.active;
  }
}

function renderView() {
  if (!hostContainer) return;
  clear(hostContainer);

  const root = h('div', { class: 'automix-view' });

  const leftCard = h('div', { class: 'automix-panel' });
  const leftHead = h('div', { class: 'panel-card-head' }, [
    h('h3', { class: 'panel-card-title' }, 'Harmonic Set Sequence'),
    h(
      'span',
      { class: 'badge badge-info' },
      viewState.plan ? `${viewState.plan.ordered_tracks?.length || 0} tracks (${viewState.plan.resolved_arc || viewState.arcMode})` : 'Ready',
    ),
  ]);
  leftCard.appendChild(leftHead);

  if (viewState.planning) {
    leftCard.appendChild(h('p', { class: 'deck-track-artist' }, 'Sequencing Camelot keys, BPM bridge, and energy curve...'));
  } else if (viewState.error) {
    leftCard.appendChild(h('div', { class: 'badge badge-alert' }, viewState.error));
  } else if (!viewState.plan || !(viewState.plan.ordered_tracks || []).length) {
    leftCard.appendChild(
      h('p', { class: 'deck-track-artist' }, 'Click Demo Set or Plan from Queue to sequence a Camelot harmonic mix.'),
    );
  } else {
    const list = h('div', { class: 'automix-arc-list' });
    const ordered = viewState.plan.ordered_tracks || [];
    const transitions = viewState.plan.transitions || [];

    ordered.forEach((track, idx) => {
      const isPlayingCurrent = viewState.liveMix.active && viewState.liveMix.index === idx;
      const trNext = transitions[idx];
      const stepRow = h('div', { class: `automix-step${isPlayingCurrent ? ' active' : ''}` });

      const durSec = Number(track.duration_sec ?? (track.duration_ms ? track.duration_ms / 1000 : 0));
      const info = h('div', { class: 'deck-meta' }, [
        h('div', { class: 'deck-track-title' }, `${idx + 1}. ${trackDisplayTitle(track)}`),
        h('div', { class: 'deck-track-artist tabular' }, [
          `${formatBpm(track)} | Key: ${track.key_camelot || 'Est'} | ${formatTime(durSec)}`,
          isPlayingCurrent ? ' | Playing live' : '',
        ]),
      ]);

      const rightWrap = h('div', { class: 'row-actions' });
      if (trNext) {
        const deltaStr = trNext.bpm_delta_pct != null ? ` ${trNext.bpm_delta_pct}%` : '';
        rightWrap.appendChild(
          h('span', { class: camelotBadgeClass(trNext.camelot) }, `${trNext.camelot}${deltaStr}`),
        );
      }
      rightWrap.appendChild(
        h('button', { type: 'button', class: 'btn btn-secondary btn-sm', onClick: () => appCtx?.loadDeck?.('A', track) }, 'Deck A'),
      );
      rightWrap.appendChild(
        h('button', { type: 'button', class: 'btn btn-secondary btn-sm', onClick: () => appCtx?.loadDeck?.('B', track) }, 'Deck B'),
      );

      stepRow.appendChild(info);
      stepRow.appendChild(rightWrap);
      list.appendChild(stepRow);
    });
    leftCard.appendChild(list);
  }

  const rightCard = h('div', { class: 'automix-panel' });
  rightCard.appendChild(h('h3', { class: 'panel-card-title' }, 'Automix Set Planner'));

  const arcSelect = h(
    'select',
    {
      class: 'select-ctrl',
      'aria-label': 'Energy arc mode',
      onChange: (ev) => {
        viewState.arcMode = ev.target.value;
        const tracks = viewState.plan?.ordered_tracks || [];
        if (tracks.length) {
          viewState.plan = sequenceLocally(tracks, viewState.arcMode);
          renderView();
        }
      },
    },
    ARC_MODES.map((m) => h('option', { value: m.id, selected: m.id === viewState.arcMode }, m.label)),
  );

  const targetSelect = h('select', {
    class: 'select-ctrl',
    'aria-label': 'Automix output target',
    onChange: (ev) => {
      viewState.targetSpec = ev.target.value;
    },
  });
  buildTargetSelectOptions(targetSelect);

  const seedBtns = h('div', { class: 'toolbar' }, [
    h(
      'button',
      {
        type: 'button',
        class: 'btn btn-primary btn-sm',
        onClick: seedDemoSet,
      },
      [icon('music', 15), 'Demo Set (6 tracks)'],
    ),
    h(
      'button',
      {
        type: 'button',
        class: 'btn btn-secondary btn-sm',
        onClick: seedFromQueue,
      },
      [icon('queue', 15), 'Plan from queue'],
    ),
  ]);

  const liveStatusEl = h('div', { class: 'badge badge-info', 'aria-live': 'polite' }, viewState.liveMix.statusText);
  const stopBtn = h(
    'button',
    {
      type: 'button',
      class: 'btn btn-danger',
      disabled: !viewState.liveMix.active,
      onClick: stopLiveAutomix,
    },
    [icon('stop', 16), 'Stop automix'],
  );

  domRefs = { targetSelect, liveStatusEl, stopBtn };

  rightCard.appendChild(seedBtns);
  rightCard.appendChild(
    h('div', { class: 'control-pair' }, [
      h('label', { class: 'control-label' }, 'Energy arc mode'),
      arcSelect,
    ]),
  );
  rightCard.appendChild(
    h('div', { class: 'control-pair' }, [
      h('label', { class: 'control-label' }, 'Output target'),
      targetSelect,
    ]),
  );
  rightCard.appendChild(
    h('div', { class: 'deck-section' }, [
      h(
        'button',
        {
          type: 'button',
          class: 'btn btn-primary',
          onClick: startLiveRelayAutomix,
        },
        [icon('play', 16), 'Start Live Automix'],
      ),
      h('div', { class: 'row-actions' }, [liveStatusEl, stopBtn]),
    ]),
  );

  root.appendChild(leftCard);
  root.appendChild(rightCard);
  hostContainer.appendChild(root);
}

export function initAutomixView(container, ctx) {
  hostContainer = container;
  appCtx = ctx;
  renderView();
}

export async function loadSetPlan(trackIds, opts = {}) {
  const list = Array.isArray(trackIds) ? trackIds : [];
  if (opts.arcMode) viewState.arcMode = opts.arcMode;

  viewState.planning = true;
  viewState.error = null;
  renderView();

  try {
    const plan = await apiPost('api/dj/set-plan', {
      arc: viewState.arcMode,
      track_ids: list,
      allow_transcode: viewState.allowTranscode,
    });
    viewState.plan = plan;
    viewState.planning = false;
    renderView();
    return plan;
  } catch (err) {
    viewState.planning = false;
    viewState.error = err.message || 'Failed to compute set plan';
    renderView();
    return null;
  }
}

export function refreshAutomixTargets() {
  if (domRefs?.targetSelect) {
    buildTargetSelectOptions(domRefs.targetSelect);
  }
}
