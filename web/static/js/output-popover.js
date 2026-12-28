import { apiGet, apiPost } from './api.js';
import { clamp, h, clear, mount } from './dom.js';
import { icon } from './icons.js';
import { isLibrarySource } from './state.js';

let popoverRoot = null;
let appCtx = null;

let deviceListenerAttached = false;
const volumeTimers = new Map();

function getRoutingMode() {
  return appCtx?.store?.getState()?.routingMode || 'auto';
}

let layoutRefs = null;
const roomRows = new Map();
const castRows = new Map();

function activeServerTrackId() {
  const st = appCtx?.store?.getState();
  const deckA = st?.decks?.A;
  const deckB = st?.decks?.B;
  if (deckA?.playing && deckA?.track?.id != null && isLibrarySource(deckA.track.source)) return deckA.track.id;
  if (deckB?.playing && deckB?.track?.id != null && isLibrarySource(deckB.track.source)) return deckB.track.id;
  if (deckA?.track?.id != null && isLibrarySource(deckA.track.source)) return deckA.track.id;
  if (deckB?.track?.id != null && isLibrarySource(deckB.track.source)) return deckB.track.id;
  const q = st?.crate?.queue || [];
  const libItem = q.find((t) => t?.id != null && isLibrarySource(t?.source));
  return libItem ? libItem.id : null;
}

function hasAnyBrowserAudioSource() {
  const st = appCtx?.store?.getState();
  const deckA = st?.decks?.A;
  const deckB = st?.decks?.B;
  const aLocal = Boolean(deckA?.track && !isLibrarySource(deckA.track.source));
  const bLocal = Boolean(deckB?.track && !isLibrarySource(deckB.track.source));
  return { aLocal, bLocal, anyPlayingLocal: Boolean((deckA?.playing && aLocal) || (deckB?.playing && bLocal)) };
}

function canControlHardwareOutputs() {
  const auth = appCtx?.store?.getState()?.auth || {};
  if (auth.isAdmin || auth.lanPlayback) return true;
  if ((auth.mode === 'none' || !auth.mode) && !auth.allowPublicDemo) return true;
  return false;
}

function resolveEffectiveMode(requestedMode) {
  if (requestedMode === 'direct' || requestedMode === 'live_relay') {
    return requestedMode;
  }
  const st = appCtx?.store?.getState();
  const caps = st?.capabilities || {};
  const outputs = st?.outputs || {};
  const relayReady = Boolean(caps.relayAvailable ?? outputs.relay_available ?? true);
  const { anyPlayingLocal } = hasAnyBrowserAudioSource();
  const trackId = activeServerTrackId();
  const qIds = (st?.crate?.queue || []).filter((t) => isLibrarySource(t?.source) && t?.id != null);

  if (anyPlayingLocal && relayReady) {
    return 'live_relay';
  }
  if (trackId != null || qIds.length > 0) {
    return 'direct';
  }
  return relayReady ? 'live_relay' : 'direct';
}

function scheduleVolumePost(targetId, volumePct) {
  const prev = volumeTimers.get(targetId);
  if (prev) clearTimeout(prev);
  const timer = setTimeout(() => {
    volumeTimers.delete(targetId);
    apiPost('api/outputs/volume', { target_id: targetId, volume_pct: volumePct })
      .then((res) => {
        if (res && typeof res === 'object') appCtx?.actions?.setOutputs(res);
        updateOutputsInPlace();
      })
      .catch((err) => appCtx?.toast?.(`Volume update failed: ${err.message}`, 'alert'));
  }, 120);
  volumeTimers.set(targetId, timer);
}

export async function refreshBrowserAudioDevices(promptSelect = false) {
  const engine = appCtx?.engine;
  if (!engine) return [];

  if (promptSelect && typeof navigator !== 'undefined' && navigator.mediaDevices?.selectAudioOutput) {
    try {
      const selected = await navigator.mediaDevices.selectAudioOutput();
      if (selected?.deviceId) {
        await engine.setOutputDevice(selected.deviceId);
        appCtx?.toast?.(`Audio output set to ${selected.label || 'selected device'}`, 'live');
      }
    } catch (err) {
      if (err?.name !== 'AbortError' && err?.name !== 'NotAllowedError') {
        appCtx?.toast?.(`Audio output picker: ${err.message}`, 'info');
      }
    }
  }

  const devices = await engine.enumerateOutputDevices();
  appCtx?.actions?.setAudioSink(engine.getSinkId(), devices);
  updateOutputsInPlace();
  return devices;
}

async function selectBrowserSink(sinkId) {
  try {
    await appCtx?.engine?.setOutputDevice(sinkId);
    const devices = await appCtx?.engine?.enumerateOutputDevices();
    appCtx?.actions?.setAudioSink(appCtx?.engine?.getSinkId() || sinkId, devices);
    const picked = (devices || []).find((d) => d.deviceId === sinkId);
    appCtx?.toast?.(`Browser audio routed to ${picked?.label || 'System Default'}`, 'live');
    updateOutputsInPlace();
  } catch (err) {
    appCtx?.toast?.(`Could not switch browser output device: ${err.message}`, 'alert');
  }
}

async function selectOutput(family, targetId = null, requestedMode = getRoutingMode()) {
  const state = appCtx?.store?.getState();
  const qIds = (state?.crate?.queue || [])
    .filter((t) => isLibrarySource(t?.source) && t?.id != null)
    .map((t) => t.id);
  const trackId = activeServerTrackId();

  try {
    if (family === 'browser') {
      appCtx?.engine?.stopRelay();
      const res = await apiPost('api/outputs/select', { family: 'browser' }).catch(() => ({
        active_family: 'browser',
        active_mode: 'browser',
        active_target_id: '',
        monitor_muted: false,
      }));
      appCtx?.actions?.setOutputs(res);
      appCtx?.actions?.setMonitorOverride(false);
      appCtx?.engine?.setMonitorOverride(false);
      appCtx?.engine?.setMonitorMuted(false);
      appCtx?.announce?.('Output routed to browser monitors');
      updateOutputsInPlace();
      return;
    }

    if (!canControlHardwareOutputs()) {
      appCtx?.toast?.('Sign in as admin or enable LAN playback on the server to control network speakers', 'info');
      return;
    }

    let effectiveMode = resolveEffectiveMode(requestedMode);
    const body = {
      family,
      target_id: targetId,
      mode: effectiveMode,
    };

    if (effectiveMode === 'direct') {
      if (trackId == null && qIds.length === 0) {
        const relayReady = Boolean(state?.capabilities?.relayAvailable ?? state?.outputs?.relay_available ?? true);
        if (relayReady) {
          effectiveMode = 'live_relay';
          body.mode = 'live_relay';
        } else {
          appCtx?.toast?.('Load a server library track for Direct Auto-Queue, or enable ffmpeg Live Relay', 'info');
          return;
        }
      } else {
        if (trackId != null) body.track_id = trackId;
        if (qIds.length > 0) body.track_ids = qIds;
      }
    }

    if (effectiveMode === 'live_relay') {
      await appCtx?.engine?.resume();
      body.sample_rate = appCtx?.engine?.getContext()?.sampleRate || 48000;
    }

    const res = await apiPost('api/outputs/select', body);
    appCtx?.actions?.setOutputs(res);
    appCtx?.engine?.setMonitorMuted(Boolean(res.monitor_muted));

    if (effectiveMode === 'live_relay') {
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
      appCtx?.toast?.(`Live Relay active on ${family} (hit Play on Deck A/B to stream)`, 'live');
    } else {
      appCtx?.engine?.stopRelay();
      appCtx?.toast?.(`Direct playback started on ${family}`, 'live');
    }

    appCtx?.announce?.(`Output routed to ${family}`);
    updateOutputsInPlace();
  } catch (err) {
    appCtx?.toast?.(`Output switch failed: ${err.message}`, 'alert');
  }
}

async function stopHardwareOutputs() {
  try {
    appCtx?.engine?.stopRelay();
    const res = await apiPost('api/outputs/stop', { force: false });
    if (res && typeof res === 'object') appCtx?.actions?.setOutputs(res);
    appCtx?.actions?.setMonitorOverride(false);
    appCtx?.engine?.setMonitorOverride(false);
    appCtx?.engine?.setMonitorMuted(false);
    appCtx?.toast?.('Hardware playback stopped; browser monitor active', 'info');
    updateOutputsInPlace();
  } catch (err) {
    appCtx?.toast?.(`Stop failed: ${err.message}`, 'alert');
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

async function rescanCastDevices() {
  try {
    const res = await apiPost('api/outputs/cast/rescan', {});
    if (res && typeof res === 'object') appCtx?.actions?.setOutputs(res);
    appCtx?.toast?.('Cast devices rescanned', 'live');
    updateOutputsInPlace();
  } catch (err) {
    appCtx?.toast?.(`Cast rescan failed: ${err.message}`, 'alert');
  }
}

async function wakeCastDevice(device) {
  try {
    const res = await apiPost('api/outputs/cast/wake', { target_id: device.id });
    if (res && typeof res === 'object') appCtx?.actions?.setOutputs(res);
    appCtx?.toast?.(`Wake signal sent to ${device.name || device.id}`, 'live');
    updateOutputsInPlace();
  } catch (err) {
    appCtx?.toast?.(`Cast wake failed: ${err.message}`, 'alert');
  }
}

function createRoomRow(room) {
  const radioBtn = h('button', {
    type: 'button',
    role: 'radio',
    class: 'btn btn-secondary btn-sm',
    'aria-checked': 'false',
    onClick: () => selectOutput('sonos', room.coordinator_id || room.id, getRoutingMode()),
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
  refs.radioBtn.textContent = isActive ? 'Active' : 'Play';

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
    onClick: () => selectOutput('cast', dev.id, getRoutingMode()),
  });
  const titleEl = h('span', { class: 'deck-track-title' });
  const statusEl = h('span', { class: 'badge' });
  const wakeBtn = h('button', {
    type: 'button',
    class: 'btn btn-ghost btn-sm hidden',
    onClick: () => wakeCastDevice(dev),
  }, 'Wake');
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
  const muteBtn = h('button', {
    type: 'button',
    class: 'btn btn-ghost btn-sm',
    'aria-pressed': 'false',
    'aria-label': `Mute ${dev.name || 'Cast device'}`,
    onClick: () => {
      const nextMuted = muteBtn.getAttribute('aria-pressed') !== 'true';
      apiPost('api/outputs/volume', { target_id: dev.id, muted: nextMuted })
        .then((res) => {
          if (res) appCtx?.actions?.setOutputs(res);
          updateOutputsInPlace();
        })
        .catch((err) => appCtx?.toast?.(`Mute failed: ${err.message}`, 'alert'));
    },
  }, icon('mute', 15));

  const rowEl = h('div', { class: 'output-device-row' }, [
    h('div', { class: 'deck-meta' }, [
      h('div', { class: 'row-actions' }, [radioBtn, titleEl, statusEl, wakeBtn]),
      h('div', { class: 'row-actions' }, [volInput, volLabel, muteBtn]),
    ]),
  ]);

  return { rowEl, radioBtn, titleEl, statusEl, wakeBtn, volInput, volLabel, muteBtn };
}

function updateCastRow(refs, dev, outputs) {
  const isActive = outputs.active_family === 'cast' && outputs.active_target_id === dev.id;
  const allowBlocked = dev.allowlisted === false;
  refs.radioBtn.setAttribute('aria-checked', isActive ? 'true' : 'false');
  refs.radioBtn.className = isActive ? 'btn btn-primary btn-sm' : 'btn btn-secondary btn-sm';
  refs.radioBtn.textContent = isActive ? 'Active' : allowBlocked ? 'Blocked' : 'Play';
  refs.radioBtn.disabled = !dev.online || allowBlocked;
  refs.radioBtn.title = allowBlocked ? 'Device IP is not in DJAYJAY_CAST_ALLOWLIST_IPS' : '';

  refs.titleEl.textContent = dev.name || dev.id;
  refs.statusEl.textContent = allowBlocked
    ? 'Allowlist blocked'
    : dev.online
      ? (dev.state || 'Online')
      : (dev.state || 'Standby');
  refs.statusEl.className = allowBlocked ? 'badge badge-alert' : dev.online ? 'badge badge-live' : 'badge';

  const showWake = Boolean(dev.can_wake && !dev.online && !allowBlocked);
  refs.wakeBtn.classList.toggle('hidden', !showWake);

  if (document.activeElement !== refs.volInput && dev.volume_pct != null) {
    refs.volInput.value = String(clamp(Number(dev.volume_pct), 0, 100));
    refs.volLabel.textContent = `${Math.round(Number(dev.volume_pct))}%`;
  }
  const muted = Boolean(dev.muted);
  refs.muteBtn.setAttribute('aria-pressed', muted ? 'true' : 'false');
  refs.muteBtn.className = muted ? 'btn btn-danger btn-sm' : 'btn btn-ghost btn-sm';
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

  const stopHardwareBtn = h(
    'button',
    {
      type: 'button',
      class: 'btn btn-danger btn-sm hidden',
      onClick: () => stopHardwareOutputs(),
    },
    [icon('stop', 14), 'Stop'],
  );

  const header = h('div', { class: 'panel-card-head' }, [
    h('h2', { class: 'panel-card-title' }, 'Audio Output Router'),
    h('div', { class: 'row-actions' }, [
      stopHardwareBtn,
      h(
        'button',
        {
          type: 'button',
          class: 'btn btn-ghost btn-sm',
          onClick: () => {
            refreshOutputs();
            refreshBrowserAudioDevices(false);
          },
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

  const monitorBadge = h('span', { class: 'badge badge-live' }, 'Browser monitor active');
  const accessBadge = h('span', { class: 'badge' }, 'Local audio');
  const monitorOverrideBtn = h(
    'button',
    {
      type: 'button',
      class: 'btn btn-ghost btn-sm hidden',
      'aria-pressed': 'false',
      title: 'Keep local headphones or monitor active alongside hardware playback',
      onClick: () => {
        const cur = Boolean(appCtx?.store?.getState()?.monitorOverride);
        const next = !cur;
        appCtx?.actions?.setMonitorOverride(next);
        appCtx?.engine?.setMonitorOverride(next);
        updateOutputsInPlace();
      },
    },
    [icon('headphones', 14), 'Keep monitor'],
  );

  const statusBar = h('div', { class: 'output-status-bar' }, [
    monitorBadge,
    accessBadge,
    monitorOverrideBtn,
  ]);

  const warningBox = h('div', { class: 'output-warning-box hidden', role: 'status' });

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

  const sinkSelect = h('select', {
    class: 'select-ctrl output-sink-select',
    'aria-label': 'Browser audio output device',
    onChange: (ev) => selectBrowserSink(ev.target.value),
  });
  const pickSinkBtn = h(
    'button',
    {
      type: 'button',
      class: 'btn btn-ghost btn-sm',
      onClick: () => refreshBrowserAudioDevices(true),
    },
    [icon('headphones', 14), 'Devices'],
  );
  const sinkNote = h('p', { class: 'deck-track-artist' });
  const sinkRow = h('div', { class: 'output-sink-row' }, [
    h('div', { class: 'panel-card-head' }, [
      h('span', { class: 'deck-track-artist' }, 'Local hardware output (headphones, Bluetooth, USB DAC)'),
      pickSinkBtn,
    ]),
    sinkSelect,
    sinkNote,
  ]);

  const autoModeBtn = h(
    'button',
    {
      type: 'button',
      class: 'chip active',
      onClick: () => {
        appCtx?.actions?.setRoutingMode?.('auto');
        updateOutputsInPlace();
      },
    },
    'Smart Auto',
  );
  const directModeBtn = h(
    'button',
    {
      type: 'button',
      class: 'chip',
      onClick: () => {
        appCtx?.actions?.setRoutingMode?.('direct');
        updateOutputsInPlace();
      },
    },
    'Direct',
  );
  const relayModeBtn = h(
    'button',
    {
      type: 'button',
      class: 'chip',
      onClick: () => {
        appCtx?.actions?.setRoutingMode?.('live_relay');
        updateOutputsInPlace();
      },
    },
    'Live Relay',
  );
  const modeNote = h('p', { class: 'deck-track-artist' });

  const modeGroup = h('div', { class: 'output-group' }, [
    h('div', { class: 'panel-card-head' }, [
      h('strong', null, 'Network Streaming Mode'),
      h('div', { class: 'chip-group' }, [autoModeBtn, directModeBtn, relayModeBtn]),
    ]),
    modeNote,
  ]);

  const sonosSection = h('div', { class: 'output-group' });
  const sonosList = h('div', { class: 'output-group' });
  mount(sonosSection, [
    h('div', { class: 'panel-card-head' }, [
      h('strong', null, 'Sonos S1 Rooms'),
    ]),
    sonosList,
  ]);

  const castSection = h('div', { class: 'output-group' });
  const castList = h('div', { class: 'output-group' });
  mount(castSection, [
    h('div', { class: 'panel-card-head' }, [
      h('strong', null, 'Cast Speakers & Displays'),
      h(
        'button',
        {
          type: 'button',
          class: 'btn btn-ghost btn-sm',
          onClick: () => rescanCastDevices(),
        },
        [icon('refresh', 14), 'Rescan'],
      ),
    ]),
    castList,
  ]);

  const radioGroup = h('div', { role: 'radiogroup', 'aria-label': 'Output destination' }, [
    h('div', { class: 'output-device-row' }, [
      h('div', { class: 'deck-meta' }, [
        h('div', { class: 'deck-track-title' }, 'This Device (Web Audio Booth)'),
        h('div', { class: 'deck-track-artist' }, 'Zero-latency cues, stems, crossfader, and local DAC routing'),
      ]),
      browserRadio,
    ]),
    sinkRow,
    modeGroup,
    sonosSection,
    castSection,
  ]);

  const ossFooter = h('div', { class: 'popover-oss-footer', 'aria-label': 'Project and privacy links' }, [
    h(
      'a',
      {
        href: 'https://github.com/jpaquay/djayjay-soundhub',
        target: '_blank',
        rel: 'noopener noreferrer',
        class: 'footer-link',
      },
      [icon('github', 14), h('span', null, 'GitHub')],
    ),
    h('span', { class: 'footer-sep', 'aria-hidden': 'true' }, '\u00b7'),
    h(
      'a',
      {
        href: 'https://web3.netdev.be/',
        target: '_blank',
        rel: 'noopener noreferrer',
        class: 'footer-link',
      },
      [h('span', null, 'web3.netdev.be')],
    ),
    h('span', { class: 'footer-sep', 'aria-hidden': 'true' }, '\u00b7'),
    h(
      'button',
      {
        type: 'button',
        class: 'footer-link footer-action-btn',
        'data-open-privacy': '1',
      },
      [icon('lock', 14), h('span', null, 'Privacy')],
    ),
    h('span', { class: 'footer-sep', 'aria-hidden': 'true' }, '\u00b7'),
    h(
      'button',
      {
        type: 'button',
        class: 'footer-link footer-action-btn',
        'data-nd-consent': '',
      },
      [icon('shield', 14), h('span', null, 'Cookies')],
    ),
  ]);

  layoutRefs = {
    stopHardwareBtn,
    monitorBadge,
    accessBadge,
    monitorOverrideBtn,
    warningBox,
    browserRadio,
    sinkRow,
    sinkSelect,
    pickSinkBtn,
    sinkNote,
    modeGroup,
    autoModeBtn,
    directModeBtn,
    relayModeBtn,
    modeNote,
    sonosSection,
    sonosList,
    castSection,
    castList,
  };

  mount(popoverRoot, header, statusBar, warningBox, radioGroup, ossFooter);
}

function syncHeaderOutputButton(st) {
  const btn = document.getElementById('btn-output-router');
  if (!btn) return;
  const outputs = st.outputs || {};
  const activeFam = outputs.active_family || 'browser';
  const labelEl = btn.querySelector('.btn-label');

  let labelText = 'Outputs';
  let highlight = false;
  if (activeFam === 'sonos') {
    const room = (outputs.sonos_rooms || []).find(
      (r) => r.id === outputs.active_target_id || r.coordinator_id === outputs.active_target_id,
    );
    labelText = `Sonos: ${room?.name || 'Active'}`;
    highlight = true;
  } else if (activeFam === 'cast') {
    const dev = (outputs.cast_devices || []).find((d) => d.id === outputs.active_target_id);
    labelText = `Cast: ${dev?.name || 'Active'}`;
    highlight = true;
  } else if (st.audioSinkId) {
    const dev = (st.audioOutputDevices || []).find((d) => d.deviceId === st.audioSinkId);
    if (dev?.label) {
      labelText = dev.label.slice(0, 18);
      highlight = true;
    }
  }

  if (labelEl) labelEl.textContent = labelText;
  btn.classList.toggle('btn-output-active', highlight);
  btn.setAttribute('aria-label', `Audio Outputs (${labelText})`);
}

export function updateOutputsInPlace() {
  if (!appCtx) return;
  const st = appCtx.store.getState();
  syncHeaderOutputButton(st);
  if (!layoutRefs) return;

  const outputs = st.outputs || {};
  const caps = st.capabilities || {};
  const auth = st.auth || {};
  const activeFam = outputs.active_family || 'browser';
  const rooms = Array.isArray(outputs.sonos_rooms) ? outputs.sonos_rooms : [];
  const casts = Array.isArray(outputs.cast_devices) ? outputs.cast_devices : [];
  const hasNetworkOutputs = Boolean(caps.sonosAvailable || caps.castAvailable || rooms.length > 0 || casts.length > 0);

  const isBrowser = activeFam === 'browser';
  layoutRefs.browserRadio.setAttribute('aria-checked', isBrowser ? 'true' : 'false');
  layoutRefs.browserRadio.className = isBrowser ? 'btn btn-primary btn-sm' : 'btn btn-secondary btn-sm';
  layoutRefs.browserRadio.textContent = isBrowser ? 'Active' : 'Select';
  layoutRefs.stopHardwareBtn.classList.toggle('hidden', isBrowser);

  if (outputs.monitor_muted && !st.monitorOverride) {
    layoutRefs.monitorBadge.className = 'badge badge-alert';
    layoutRefs.monitorBadge.textContent = `Local monitor muted (${activeFam} active)`;
  } else if (outputs.monitor_muted && st.monitorOverride) {
    layoutRefs.monitorBadge.className = 'badge badge-info';
    layoutRefs.monitorBadge.textContent = `Dual cue active (local + ${activeFam})`;
  } else {
    layoutRefs.monitorBadge.className = 'badge badge-live';
    layoutRefs.monitorBadge.textContent = 'Local monitor active (Web Audio)';
  }

  layoutRefs.monitorOverrideBtn.classList.toggle('hidden', isBrowser);
  layoutRefs.monitorOverrideBtn.setAttribute('aria-pressed', st.monitorOverride ? 'true' : 'false');
  layoutRefs.monitorOverrideBtn.className = st.monitorOverride ? 'btn btn-primary btn-sm' : 'btn btn-ghost btn-sm';

  if (auth.isAdmin) {
    layoutRefs.accessBadge.className = 'badge badge-live';
    layoutRefs.accessBadge.textContent = 'Admin control';
  } else if (auth.lanPlayback) {
    layoutRefs.accessBadge.className = 'badge badge-live';
    layoutRefs.accessBadge.textContent = 'LAN booth control';
  } else if (!hasNetworkOutputs) {
    layoutRefs.accessBadge.className = 'badge badge-info';
    layoutRefs.accessBadge.textContent = 'Browser-local mode';
  } else {
    layoutRefs.accessBadge.className = 'badge';
    layoutRefs.accessBadge.textContent = 'Sign in for speaker control';
  }

  const allWarnings = [];
  if (outputs.ipDriftWarning) allWarnings.push(outputs.ipDriftWarning);
  if (Array.isArray(outputs.warnings)) {
    for (const w of outputs.warnings) {
      if (w && !allWarnings.includes(w)) allWarnings.push(w);
    }
  }
  clear(layoutRefs.warningBox);
  if (allWarnings.length > 0) {
    layoutRefs.warningBox.classList.remove('hidden');
    for (const msg of allWarnings.slice(0, 3)) {
      layoutRefs.warningBox.appendChild(h('p', { class: 'deck-track-artist' }, msg));
    }
  } else {
    layoutRefs.warningBox.classList.add('hidden');
  }

  // Browser local sink selector (AudioContext.setSinkId)
  const sinkSupported = Boolean(caps.sinkIdSupported);
  const sinkDevices = Array.isArray(st.audioOutputDevices) ? st.audioOutputDevices : [];
  if (sinkSupported) {
    layoutRefs.sinkSelect.disabled = false;
    layoutRefs.pickSinkBtn.disabled = false;
    clear(layoutRefs.sinkSelect);
    const defaultOpt = h('option', { value: '' }, 'System Default Audio Output');
    layoutRefs.sinkSelect.appendChild(defaultOpt);
    for (const dev of sinkDevices) {
      if (!dev.deviceId || dev.deviceId === 'default') continue;
      layoutRefs.sinkSelect.appendChild(h('option', { value: dev.deviceId }, dev.label));
    }
    layoutRefs.sinkSelect.value = st.audioSinkId || '';
    layoutRefs.sinkNote.textContent = sinkDevices.length <= 1
      ? 'Click Devices to grant browser speaker selection access and show Bluetooth / USB DAC labels.'
      : `${sinkDevices.length} audio output device(s) available cleanly with zero server upload.`;
  } else {
    layoutRefs.sinkSelect.disabled = true;
    layoutRefs.pickSinkBtn.disabled = true;
    clear(layoutRefs.sinkSelect);
    layoutRefs.sinkSelect.appendChild(h('option', { value: '' }, 'System Default (Managed by OS)'));
    layoutRefs.sinkNote.textContent = 'This browser routes Web Audio through your OS default sound output.';
  }

  // Network routing mode section
  const routingMode = getRoutingMode();
  layoutRefs.modeGroup.classList.toggle('hidden', !hasNetworkOutputs);
  layoutRefs.autoModeBtn.className = routingMode === 'auto' ? 'chip active' : 'chip';
  layoutRefs.directModeBtn.className = routingMode === 'direct' ? 'chip active' : 'chip';
  layoutRefs.relayModeBtn.className = routingMode === 'live_relay' ? 'chip active' : 'chip';

  const eff = resolveEffectiveMode(routingMode);
  if (routingMode === 'auto') {
    layoutRefs.modeNote.textContent = eff === 'live_relay'
      ? 'Smart Auto will use Live Relay Automix (works with Demo Mix, Local Files, and live crossfader).'
      : 'Smart Auto will use Direct Auto-Queue for server library tracks.';
  } else if (routingMode === 'direct') {
    layoutRefs.modeNote.textContent = 'Direct Auto-Queue: streams server library tracks bit-perfectly to hardware.';
  } else {
    layoutRefs.modeNote.textContent = 'Live Relay Automix: streams live Web Audio mix (decks, FX, stems, local files) via AudioWorklet.';
  }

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
    'No Cast speakers or displays configured.',
    outputs,
  );
}

export function initOutputPopover(popoverEl, ctx) {
  popoverRoot = popoverEl;
  appCtx = ctx;
  buildPopoverScaffold();
  updateOutputsInPlace();

  if (!deviceListenerAttached && typeof navigator !== 'undefined' && navigator.mediaDevices?.addEventListener) {
    deviceListenerAttached = true;
    navigator.mediaDevices.addEventListener('devicechange', () => {
      refreshBrowserAudioDevices(false);
    });
  }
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
