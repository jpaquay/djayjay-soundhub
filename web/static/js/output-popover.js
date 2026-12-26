import { apiGet, apiPost } from './api.js';
import { clamp, h, clear, mount } from './dom.js';
import { icon } from './icons.js';

let popoverRoot = null;
let appCtx = null;

let sonosMode = 'direct'; // 'direct' | 'live_relay'
const volumeTimers = new Map();

let layoutRefs = null;
const roomRows = new Map();
const castRows = new Map();

function activeTrackIdFromState() {
  const st = appCtx?.store?.getState();
  const deckA = st?.decks?.A;
  const deckB = st?.decks?.B;
  if (deckA?.playing && deckA?.track?.id != null && deckA.track.source === 'library') return deckA.track.id;
  if (deckB?.playing && deckB?.track?.id != null && deckB.track.source === 'library') return deckB.track.id;
  if (deckA?.track?.id != null && deckA.track.source === 'library') return deckA.track.id;
  if (deckB?.track?.id != null && deckB.track.source === 'library') return deckB.track.id;
  const q = st?.crate?.queue || [];
  const libItem = q.find((t) => t?.id != null && t?.source === 'library');
  return libItem ? libItem.id : null;
}

function scheduleVolumePost(targetId, volumePct) {
  const prev = volumeTimers.get(targetId);
  if (prev) clearTimeout(prev);
  const timer = setTimeout(() => {
    volumeTimers.delete(targetId);
    apiPost('api/outputs/volume', { target_id: targetId, volume_pct: volumePct })
      .then((res) => {
        if (res && typeof res === 'object') appCtx?.actions?.setOutputs(res);
      })
      .catch((err) => appCtx?.toast?.(`Volume update failed: ${err.message}`, 'alert'));
  }, 120);
  volumeTimers.set(targetId, timer);
}

async function selectOutput(family, targetId = null, requestedMode = 'direct') {
  const state = appCtx?.store?.getState();
  const qIds = (state?.crate?.queue || [])
    .filter((t) => t?.source === 'library' && t?.id != null)
    .map((t) => t.id);
  const trackId = activeTrackIdFromState();

  try {
    if (family === 'browser') {
      appCtx?.engine?.stopRelay();
      const res = await apiPost('api/outputs/select', { family: 'browser' }).catch(() => ({
        active_family: 'browser',
        monitor_muted: false,
      }));
      appCtx?.actions?.setOutputs(res);
      appCtx?.engine?.setMonitorMuted(false);
      appCtx?.announce?.('Output routed to browser monitors');
      updateOutputsInPlace();
      return;
    }

    const body = {
      family,
      target_id: targetId,
      mode: requestedMode,
    };

    if (requestedMode === 'direct') {
      if (trackId == null && qIds.length === 0) {
        appCtx?.toast?.('Load a server library track for Direct Auto-Queue, or switch mode to Live Relay', 'info');
        return;
      }
      if (trackId != null) body.track_id = trackId;
      if (qIds.length > 0) body.track_ids = qIds;
    } else {
      await appCtx?.engine?.resume();
      body.sample_rate = appCtx?.engine?.getContext()?.sampleRate || 48000;
    }

    const res = await apiPost('api/outputs/select', body);
    appCtx?.actions?.setOutputs(res);
    appCtx?.engine?.setMonitorMuted(Boolean(res.monitor_muted));

    if (requestedMode === 'live_relay') {
      const sid = res.relay_session_id || res.session_id || res.sid;
      if (sid) {
        await appCtx?.engine?.startRelay(sid);
      } else {
        const relayRes = await apiPost('api/relay/start', {
          sample_rate: body.sample_rate,
          channels: 2,
          format: 's16le',
          target_id: targetId,
        });
        if (relayRes?.session_id) {
          await appCtx?.engine?.startRelay(relayRes.session_id);
        }
      }
    } else {
      appCtx?.engine?.stopRelay();
    }

    appCtx?.announce?.(`Output routed to ${family}`);
    updateOutputsInPlace();
  } catch (err) {
    appCtx?.toast?.(`Output switch failed: ${err.message}`, 'alert');
  }
}

async function runSonosGroup(action, coordinatorId, memberId = null) {
  try {
    const res = await apiPost('api/outputs/sonos/group', {
      action,
      coordinator_id: coordinatorId,
      member_id: memberId,
    });
    appCtx?.actions?.setOutputs(res);
    updateOutputsInPlace();
  } catch (err) {
    appCtx?.toast?.(`Sonos group action failed: ${err.message}`, 'alert');
  }
}

function createRoomRow(room) {
  const radioBtn = h('button', {
    type: 'button',
    role: 'radio',
    class: 'btn btn-secondary btn-sm',
    'aria-checked': 'false',
    onClick: () => selectOutput('sonos', room.coordinator_id || room.id, sonosMode),
  });
  const titleEl = h('span', { class: 'deck-track-title' });
  const subEl = h('span', { class: 'deck-track-artist' });
  const groupBtn = h('button', { type: 'button', class: 'btn btn-ghost btn-sm' });
  const joinAllBtn = h('button', {
    type: 'button',
    class: 'btn btn-ghost btn-sm',
    onClick: () => runSonosGroup('join_all', room.coordinator_id || room.id),
  }, 'Join all');

  const volLabel = h('span', { class: 'tabular deck-track-artist' }, '0%');
  const volInput = h('input', {
    type: 'range',
    class: 'range-touch',
    min: '0',
    max: '100',
    step: '1',
    'aria-label': `${room.name || 'Sonos room'} volume`,
    onInput: (ev) => {
      const pct = clamp(Number(ev.target.value), 0, 100);
      volLabel.textContent = `${pct}%`;
      scheduleVolumePost(room.id, pct);
    },
  });
  const muteBtn = h('button', {
    type: 'button',
    class: 'btn btn-ghost btn-sm',
    'aria-pressed': 'false',
    'aria-label': `Mute ${room.name || 'Sonos room'}`,
    onClick: () => {
      const nextMuted = muteBtn.getAttribute('aria-pressed') !== 'true';
      apiPost('api/outputs/volume', { target_id: room.id, muted: nextMuted })
        .then((res) => {
          if (res) appCtx?.actions?.setOutputs(res);
          updateOutputsInPlace();
        })
        .catch((err) => appCtx?.toast?.(`Mute failed: ${err.message}`, 'alert'));
    },
  }, icon('mute', 15));

  const rowEl = h('div', { class: 'output-device-row' }, [
    h('div', { class: 'deck-meta' }, [
      h('div', { class: 'row-actions' }, [radioBtn, titleEl]),
      subEl,
      h('div', { class: 'row-actions' }, [volInput, volLabel, muteBtn]),
    ]),
    h('div', { class: 'row-actions' }, [groupBtn, joinAllBtn]),
  ]);

  return { rowEl, radioBtn, titleEl, subEl, groupBtn, joinAllBtn, volInput, volLabel, muteBtn };
}

function updateRoomRow(refs, room, outputs, allRooms) {
  const isActive = outputs.active_family === 'sonos'
    && (outputs.active_target_id === room.id || outputs.active_target_id === room.coordinator_id);
  const coordRoom = allRooms.find((r) => r.id === room.coordinator_id);
  const isStandalone = room.is_coordinator && allRooms.filter((r) => r.coordinator_id === room.id).length <= 1;

  refs.radioBtn.setAttribute('aria-checked', isActive ? 'true' : 'false');
  refs.radioBtn.className = isActive ? 'btn btn-primary btn-sm' : 'btn btn-secondary btn-sm';
  refs.radioBtn.textContent = isActive ? 'Active' : 'Select';

  refs.titleEl.textContent = room.name || room.id;
  const roleLabel = room.is_coordinator ? 'Coordinator' : `Grouped with ${coordRoom?.name || 'coordinator'}`;
  refs.subEl.textContent = `${roleLabel} | ${room.transport_state || 'READY'}`;

  if (room.is_coordinator) {
    refs.groupBtn.textContent = isStandalone ? 'Standalone' : 'Ungroup';
    refs.groupBtn.disabled = isStandalone;
    refs.groupBtn.onclick = () => runSonosGroup('leave', room.id, room.id);
    refs.joinAllBtn.classList.remove('hidden');
  } else {
    refs.groupBtn.textContent = 'Leave';
    refs.groupBtn.disabled = false;
    refs.groupBtn.onclick = () => runSonosGroup('leave', room.coordinator_id, room.id);
    refs.joinAllBtn.classList.add('hidden');
  }

  const primaryCoord = allRooms.find((r) => r.is_coordinator && r.id !== room.id);
  if (room.is_coordinator && isStandalone && primaryCoord) {
    refs.groupBtn.textContent = `Join ${primaryCoord.name}`;
    refs.groupBtn.disabled = false;
    refs.groupBtn.onclick = () => runSonosGroup('join', primaryCoord.id, room.id);
  }

  if (document.activeElement !== refs.volInput && room.volume_pct != null) {
    refs.volInput.value = String(clamp(Number(room.volume_pct), 0, 100));
    refs.volLabel.textContent = `${Math.round(Number(room.volume_pct))}%`;
  }
  const muted = Boolean(room.muted);
  refs.muteBtn.setAttribute('aria-pressed', muted ? 'true' : 'false');
  refs.muteBtn.className = muted ? 'btn btn-danger btn-sm' : 'btn btn-ghost btn-sm';
}

function createCastRow(dev) {
  const radioBtn = h('button', {
    type: 'button',
    role: 'radio',
    class: 'btn btn-secondary btn-sm',
    'aria-checked': 'false',
    onClick: () => selectOutput('cast', dev.id, sonosMode),
  });
  const titleEl = h('span', { class: 'deck-track-title' });
  const statusEl = h('span', { class: 'badge' });
  const volLabel = h('span', { class: 'tabular deck-track-artist' }, '50%');
  const volInput = h('input', {
    type: 'range',
    class: 'range-touch',
    min: '0',
    max: '100',
    step: '1',
    'aria-label': `${dev.name || 'Cast device'} volume`,
    onInput: (ev) => {
      const pct = clamp(Number(ev.target.value), 0, 100);
      volLabel.textContent = `${pct}%`;
      scheduleVolumePost(dev.id, pct);
    },
  });

  const rowEl = h('div', { class: 'output-device-row' }, [
    h('div', { class: 'deck-meta' }, [
      h('div', { class: 'row-actions' }, [radioBtn, titleEl, statusEl]),
      h('div', { class: 'row-actions' }, [volInput, volLabel]),
    ]),
  ]);

  return { rowEl, radioBtn, titleEl, statusEl, volInput, volLabel };
}

function updateCastRow(refs, dev, outputs) {
  const isActive = outputs.active_family === 'cast' && outputs.active_target_id === dev.id;
  refs.radioBtn.setAttribute('aria-checked', isActive ? 'true' : 'false');
  refs.radioBtn.className = isActive ? 'btn btn-primary btn-sm' : 'btn btn-secondary btn-sm';
  refs.radioBtn.textContent = isActive ? 'Active' : 'Select';
  refs.radioBtn.disabled = !dev.online || dev.allowlisted === false;

  refs.titleEl.textContent = dev.name || dev.id;
  refs.statusEl.textContent = dev.online ? (dev.state || 'Online') : (dev.state || 'Standby');
  refs.statusEl.className = dev.online ? 'badge badge-live' : 'badge';

  if (document.activeElement !== refs.volInput && dev.volume_pct != null) {
    refs.volInput.value = String(clamp(Number(dev.volume_pct), 0, 100));
    refs.volLabel.textContent = `${Math.round(Number(dev.volume_pct))}%`;
  }
}

function reconcileKeyedList(containerEl, items, rowMap, createFn, updateFn, emptyText, ...extraArgs) {
  const seen = new Set();
  if (!items.length) {
    for (const [id, refs] of rowMap.entries()) {
      refs.rowEl.remove();
      rowMap.delete(id);
    }
    if (!containerEl.querySelector('.output-empty')) {
      clear(containerEl);
      containerEl.appendChild(h('p', { class: 'deck-track-artist output-empty' }, emptyText));
    }
    return;
  }

  const emptyNode = containerEl.querySelector('.output-empty');
  if (emptyNode) emptyNode.remove();

  for (const item of items) {
    const id = String(item.id);
    seen.add(id);
    let refs = rowMap.get(id);
    if (!refs) {
      refs = createFn(item);
      rowMap.set(id, refs);
      containerEl.appendChild(refs.rowEl);
    }
    updateFn(refs, item, ...extraArgs);
  }

  for (const [id, refs] of rowMap.entries()) {
    if (!seen.has(id)) {
      refs.rowEl.remove();
      rowMap.delete(id);
    }
  }
}

function buildPopoverScaffold() {
  if (!popoverRoot) return;
  clear(popoverRoot);
  roomRows.clear();
  castRows.clear();

  const header = h('div', { class: 'panel-card-head' }, [
    h('h2', { class: 'panel-card-title' }, 'Audio Output Router'),
    h('div', { class: 'row-actions' }, [
      h(
        'button',
        {
          type: 'button',
          class: 'btn btn-ghost btn-sm',
          onClick: () => refreshOutputs(),
        },
        [icon('refresh', 15), 'Refresh'],
      ),
      h(
        'button',
        {
          type: 'button',
          class: 'btn btn-ghost btn-sm',
          'aria-label': 'Close output router',
          onClick: () => popoverRoot.hidePopover?.(),
        },
        icon('close', 16),
      ),
    ]),
  ]);

  const monitorBadge = h('div', { class: 'badge badge-live' }, 'Browser monitor active');

  const browserRadio = h(
    'button',
    {
      type: 'button',
      role: 'radio',
      class: 'btn btn-primary btn-sm',
      'aria-checked': 'true',
      onClick: () => selectOutput('browser'),
    },
    'Active',
  );

  const directModeBtn = h(
    'button',
    {
      type: 'button',
      class: 'chip active',
      onClick: () => {
        sonosMode = 'direct';
        updateOutputsInPlace();
      },
    },
    'Direct Auto-Queue',
  );
  const relayModeBtn = h(
    'button',
    {
      type: 'button',
      class: 'chip',
      onClick: () => {
        sonosMode = 'live_relay';
        updateOutputsInPlace();
      },
    },
    'Live Relay Automix',
  );
  const modeNote = h('p', { class: 'deck-track-artist' });

  const sonosSection = h('div', { class: 'output-group' });
  const sonosList = h('div', { class: 'output-group' });
  mount(sonosSection, [
    h('div', { class: 'panel-card-head' }, [
      h('strong', null, 'Sonos S1 Rooms'),
      h('div', { class: 'chip-group' }, [directModeBtn, relayModeBtn]),
    ]),
    modeNote,
    sonosList,
  ]);

  const castSection = h('div', { class: 'output-group' });
  const castList = h('div', { class: 'output-group' });
  mount(castSection, [
    h('div', { class: 'panel-card-head' }, [
      h('strong', null, 'Cast Targets'),
    ]),
    castList,
  ]);

  const radioGroup = h('div', { role: 'radiogroup', 'aria-label': 'Output destination' }, [
    h('div', { class: 'output-device-row' }, [
      h('div', { class: 'deck-meta' }, [
        h('div', { class: 'deck-track-title' }, 'Browser Monitors (Web Audio)'),
        h('div', { class: 'deck-track-artist' }, 'Zero-latency local cues, stems, and crossfader'),
      ]),
      browserRadio,
    ]),
    sonosSection,
    castSection,
  ]);

  layoutRefs = {
    monitorBadge,
    browserRadio,
    directModeBtn,
    relayModeBtn,
    modeNote,
    sonosSection,
    sonosList,
    castSection,
    castList,
  };

  mount(popoverRoot, header, monitorBadge, radioGroup);
}

export function updateOutputsInPlace() {
  if (!layoutRefs || !appCtx) return;
  const st = appCtx.store.getState();
  const outputs = st.outputs || {};
  const caps = st.capabilities || {};
  const activeFam = outputs.active_family || 'browser';
  const rooms = Array.isArray(outputs.sonos_rooms) ? outputs.sonos_rooms : [];
  const casts = Array.isArray(outputs.cast_devices) ? outputs.cast_devices : [];

  const isBrowser = activeFam === 'browser';
  layoutRefs.browserRadio.setAttribute('aria-checked', isBrowser ? 'true' : 'false');
  layoutRefs.browserRadio.className = isBrowser ? 'btn btn-primary btn-sm' : 'btn btn-secondary btn-sm';
  layoutRefs.browserRadio.textContent = isBrowser ? 'Active' : 'Select';

  if (outputs.monitor_muted) {
    layoutRefs.monitorBadge.className = 'badge badge-alert';
    layoutRefs.monitorBadge.textContent = `Local monitor muted (${activeFam} active)`;
  } else {
    layoutRefs.monitorBadge.className = 'badge badge-live';
    layoutRefs.monitorBadge.textContent = 'Local monitor active (Browser Web Audio)';
  }

  layoutRefs.directModeBtn.className = sonosMode === 'direct' ? 'chip active' : 'chip';
  layoutRefs.relayModeBtn.className = sonosMode === 'live_relay' ? 'chip active' : 'chip';
  layoutRefs.modeNote.textContent = sonosMode === 'direct'
    ? 'Direct Auto-Queue: streams server tracks directly to hardware.'
    : 'Live Relay Automix: streams live Web Audio mix via AudioWorklet.';

  layoutRefs.sonosSection.classList.toggle('hidden', !caps.sonosAvailable && rooms.length === 0);
  reconcileKeyedList(
    layoutRefs.sonosList,
    rooms,
    roomRows,
    createRoomRow,
    updateRoomRow,
    'No Sonos S1 rooms configured or discovered.',
    outputs,
    rooms,
  );

  layoutRefs.castSection.classList.toggle('hidden', !caps.castAvailable && casts.length === 0);
  reconcileKeyedList(
    layoutRefs.castList,
    casts,
    castRows,
    createCastRow,
    updateCastRow,
    'No Cast bridge targets configured.',
    outputs,
  );
}

export function initOutputPopover(popoverEl, ctx) {
  popoverRoot = popoverEl;
  appCtx = ctx;
  buildPopoverScaffold();
  updateOutputsInPlace();
}

export async function refreshOutputs() {
  try {
    const outRes = await apiGet('api/outputs');
    if (outRes) {
      appCtx?.actions?.setOutputs(outRes);
      appCtx?.engine?.setMonitorMuted(Boolean(outRes.monitor_muted));
    }
  } catch {
    // standalone browser mode
  }
  updateOutputsInPlace();
}
