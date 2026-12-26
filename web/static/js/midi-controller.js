/**
 * Web MIDI controller wrapper with MIDI Learn persistence (localStorage),
 * relative jog-wheel CC support, and outbound MIDIOutput LED feedback.
 */

const MIDI_MAP_STORAGE_KEY = 'djayjay_midi_map_v1';

function normUnit(ccVal) {
  return Math.min(1, Math.max(0, ccVal / 127));
}

function normBipolar(ccVal) {
  if (ccVal === 64) return 0;
  return ccVal < 64 ? (ccVal - 64) / 64 : (ccVal - 64) / 63;
}

function normEq(ccVal) {
  if (ccVal === 64) return 1.0;
  return ccVal < 64 ? ccVal / 64 : 1 + (ccVal - 64) / 63;
}

function normTempo(ccVal) {
  return 1 + normBipolar(ccVal) * 0.16;
}

function decodeRelativeJog(ccVal) {
  if (ccVal === 64 || ccVal === 0) return 0;
  if (ccVal >= 61 && ccVal <= 67) return ccVal - 64;
  if (ccVal >= 1 && ccVal <= 15) return ccVal;
  if (ccVal >= 113 && ccVal <= 127) return ccVal - 128;
  return 0;
}

function loadLearnedMap() {
  try {
    const raw = window.localStorage.getItem(MIDI_MAP_STORAGE_KEY);
    const parsed = raw ? JSON.parse(raw) : null;
    return parsed && typeof parsed === 'object' ? parsed : {};
  } catch {
    return {};
  }
}

function saveLearnedMap(map) {
  try {
    window.localStorage.setItem(MIDI_MAP_STORAGE_KEY, JSON.stringify(map));
  } catch {
    // ignore
  }
}

export async function initMidi(engine, handlers = {}) {
  const noopResult = {
    supported: false,
    connected: false,
    inputs: [],
    startLearn() {},
    cancelLearn() {},
    clearLearned() {},
    getLearnedMap() { return {}; },
    setLearnedMap() {},
    sendLed() {},
    disconnect() {},
  };

  if (typeof navigator === 'undefined' || typeof navigator.requestMIDIAccess !== 'function') {
    return noopResult;
  }

  let midiAccess = null;
  try {
    midiAccess = await navigator.requestMIDIAccess({ sysex: false });
  } catch {
    return noopResult;
  }

  if (!midiAccess) return noopResult;

  const attachedInputs = new Set();
  const attachedOutputs = new Set();
  let learnedMap = loadLearnedMap();
  let learnTargetAction = null;

  const eqState = {
    A: { low: 1, mid: 1, high: 1 },
    B: { low: 1, mid: 1, high: 1 },
  };
  const pflState = { A: false, B: false };

  const invoke = (handlerName, fallbackFn, ...args) => {
    if (typeof handlers[handlerName] === 'function') {
      handlers[handlerName](...args);
    } else if (fallbackFn) {
      fallbackFn(...args);
    }
  };

  const dispatchAction = (action, val, isNote) => {
    switch (action) {
      case 'crossfader':
        invoke('onCrossfader', (v) => engine?.setCrossfader(v), normUnit(val));
        break;
      case 'master_gain':
        invoke('onMasterGain', (v) => engine?.setMasterGain(v), normUnit(val));
        break;
      case 'A:volume':
      case 'B:volume': {
        const id = action[0];
        invoke('onVolume', (d, v) => engine?.setVolume(d, v), id, normUnit(val));
        break;
      }
      case 'A:filter':
      case 'B:filter': {
        const id = action[0];
        invoke('onFilter', (d, v) => engine?.setFilter(d, v), id, normBipolar(val));
        break;
      }
      case 'A:tempo':
      case 'B:tempo': {
        const id = action[0];
        invoke('onTempo', (d, r) => engine?.setTempo(d, r), id, normTempo(val));
        break;
      }
      case 'A:play':
      case 'B:play': {
        if (!isNote || val > 0) {
          invoke('onPlayPause', (d) => engine?.togglePlay(d), action[0]);
        }
        break;
      }
      case 'A:cue':
      case 'B:cue': {
        if (!isNote || val > 0) {
          invoke('onCue', (d) => engine?.jumpCue(d, 0), action[0]);
        }
        break;
      }
      case 'A:sync':
      case 'B:sync': {
        if (!isNote || val > 0) {
          invoke('onSync', (d) => engine?.syncDeck(d), action[0]);
        }
        break;
      }
      default:
        break;
    }
  };

  const onMidiMessage = (event) => {
    if (typeof handlers.onMidiMessage === 'function') {
      handlers.onMidiMessage(event);
    }
    const data = event?.data;
    if (!data || data.length < 2) return;

    const status = data[0] & 0xf0;
    const channel = data[0] & 0x0f;
    const d1 = data[1];
    const d2 = data.length > 2 ? data[2] : 0;
    const deckId = channel === 1 ? 'B' : 'A';
    const sig = `${status}:${channel}:${d1}`;

    if (learnTargetAction && (status === 0xb0 || (status === 0x90 && d2 > 0))) {
      learnedMap[sig] = learnTargetAction;
      saveLearnedMap(learnedMap);
      const capturedAction = learnTargetAction;
      learnTargetAction = null;
      if (typeof handlers.onLearnComplete === 'function') {
        handlers.onLearnComplete(capturedAction, sig);
      }
      return;
    }

    if (learnedMap[sig]) {
      dispatchAction(learnedMap[sig], d2, status === 0x90);
      return;
    }

    if (status === 0xb0) {
      switch (d1) {
        case 8:
        case 15:
          invoke('onCrossfader', (v) => engine?.setCrossfader(v), normUnit(d2));
          break;
        case 7:
        case 19:
          invoke('onVolume', (id, v) => engine?.setVolume(id, v), deckId, normUnit(d2));
          break;
        case 10:
          invoke('onMasterGain', (v) => engine?.setMasterGain(v), normUnit(d2));
          break;
        case 16:
        case 17: {
          // Relative jog wheel CC
          const step = decodeRelativeJog(d2);
          if (step !== 0 && engine) {
            const cur = engine.getPlayheadSec(deckId);
            engine.seek(deckId, Math.max(0, cur + step * 0.03));
          }
          break;
        }
        case 20:
          eqState[deckId].low = normEq(d2);
          invoke('onEQ', (id, l, m, h) => engine?.setEQ(id, l, m, h), deckId, eqState[deckId].low, eqState[deckId].mid, eqState[deckId].high);
          break;
        case 21:
          eqState[deckId].mid = normEq(d2);
          invoke('onEQ', (id, l, m, h) => engine?.setEQ(id, l, m, h), deckId, eqState[deckId].low, eqState[deckId].mid, eqState[deckId].high);
          break;
        case 22:
          eqState[deckId].high = normEq(d2);
          invoke('onEQ', (id, l, m, h) => engine?.setEQ(id, l, m, h), deckId, eqState[deckId].low, eqState[deckId].mid, eqState[deckId].high);
          break;
        case 23:
          invoke('onFilter', (id, v) => engine?.setFilter(id, v), deckId, normBipolar(d2));
          break;
        case 9:
          invoke('onTempo', (id, r) => engine?.setTempo(id, r), deckId, normTempo(d2));
          break;
        default:
          break;
      }
      return;
    }

    if (status === 0x90 && d2 > 0) {
      if (d1 === 11 || d1 === 36) {
        invoke('onPlayPause', (id) => engine?.togglePlay(id), deckId);
      } else if (d1 === 12 || d1 === 37) {
        invoke('onCue', (id) => engine?.jumpCue(id, 0), deckId);
      } else if (d1 === 13 || d1 === 38) {
        invoke('onSync', (id) => engine?.syncDeck(id), deckId);
      } else if (d1 === 14 || d1 === 39) {
        pflState[deckId] = !pflState[deckId];
        invoke('onPFL', (id, on) => engine?.setPFL(id, on), deckId, pflState[deckId]);
      } else if (d1 >= 48 && d1 <= 55) {
        const slot = d1 - 48;
        invoke('onHotCue', (id, s) => engine?.jumpCue(id, s), deckId, slot);
      }
    }
  };

  const attachPorts = () => {
    for (const input of attachedInputs) {
      input.onmidimessage = null;
    }
    attachedInputs.clear();
    attachedOutputs.clear();

    if (midiAccess && midiAccess.inputs) {
      for (const input of midiAccess.inputs.values()) {
        input.onmidimessage = onMidiMessage;
        attachedInputs.add(input);
      }
    }
    if (midiAccess && midiAccess.outputs) {
      for (const output of midiAccess.outputs.values()) {
        attachedOutputs.add(output);
      }
    }
  };

  const sendLed = (deckId, noteNumber, lit) => {
    const ch = deckId === 'B' ? 1 : 0;
    const statusByte = 0x90 | ch;
    const vel = lit ? 127 : 0;
    for (const output of attachedOutputs) {
      try {
        output.send([statusByte, noteNumber & 0x7f, vel]);
      } catch {
        // ignore disconnected output
      }
    }
  };

  attachPorts();
  midiAccess.onstatechange = () => {
    attachPorts();
    if (typeof handlers.onDeviceChange === 'function') {
      handlers.onDeviceChange(
        Array.from(attachedInputs).map((inp) => ({ id: inp.id, name: inp.name || 'MIDI Input' })),
      );
    }
  };

  return {
    supported: true,
    connected: attachedInputs.size > 0,
    get inputs() {
      return Array.from(attachedInputs).map((inp) => ({
        id: inp.id,
        name: inp.name || 'MIDI Input',
        manufacturer: inp.manufacturer || '',
      }));
    },
    startLearn(actionKey) {
      learnTargetAction = String(actionKey || '');
    },
    cancelLearn() {
      learnTargetAction = null;
    },
    clearLearned() {
      learnedMap = {};
      saveLearnedMap(learnedMap);
    },
    getLearnedMap() {
      return { ...learnedMap };
    },
    setLearnedMap(nextMap) {
      if (!nextMap || typeof nextMap !== 'object') return;
      learnedMap = { ...learnedMap, ...nextMap };
      saveLearnedMap(learnedMap);
    },
    sendLed,
    disconnect() {
      for (const input of attachedInputs) {
        input.onmidimessage = null;
      }
      attachedInputs.clear();
      attachedOutputs.clear();
      if (midiAccess) {
        midiAccess.onstatechange = null;
      }
    },
  };
}
