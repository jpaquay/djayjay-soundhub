/**
 * Media Session API bridge reflecting live master deck metadata and lock-screen transport.
 */

import { isLibrarySource } from './state.js';

export function initMediaSession(engine, store) {
  if (typeof navigator === 'undefined' || !('mediaSession' in navigator)) {
    return { update() {}, destroy() {} };
  }

  const ms = navigator.mediaSession;
  let lastTrackKey = '';

  function activeMasterDeck() {
    const st = store.getState();
    const deckA = st.decks.A;
    const deckB = st.decks.B;
    const xf = st.crossfader ?? 0.5;
    if (deckA.playing && deckB.playing) {
      return xf <= 0.5 ? deckA : deckB;
    }
    if (deckA.playing) return deckA;
    if (deckB.playing) return deckB;
    return deckA.track ? deckA : deckB;
  }

  function update() {
    const st = store.getState();
    const active = activeMasterDeck();
    const anyPlaying = Boolean(st.decks.A.playing || st.decks.B.playing);

    try {
      ms.playbackState = anyPlaying ? 'playing' : active?.track ? 'paused' : 'none';
    } catch {
      // ignore
    }

    if (!active || !active.track) {
      lastTrackKey = '';
      return;
    }

    const key = `${active.id}:${active.trackId || active.title}`;
    if (key !== lastTrackKey && typeof window.MediaMetadata === 'function') {
      lastTrackKey = key;
      const artwork = active.track.art_hash && active.track.id && isLibrarySource(active.track.source)
        ? [{ src: `./api/art/${encodeURIComponent(active.track.id)}`, sizes: '512x512', type: 'image/jpeg' }]
        : [{ src: './icons/app-icon.svg', sizes: '512x512', type: 'image/svg+xml' }];

      try {
        ms.metadata = new window.MediaMetadata({
          title: active.title || 'DJayJay SoundHub',
          artist: active.artist || 'Live Mix',
          album: active.album || `Deck ${active.id} (${Math.round(active.effectiveBpm || 120)} BPM)`,
          artwork,
        });
      } catch {
        // ignore
      }
    }

    if (typeof ms.setPositionState === 'function' && active.durationSec > 0) {
      try {
        const pos = Math.min(active.durationSec, Math.max(0, engine.getPlayheadSec(active.id)));
        ms.setPositionState({
          duration: active.durationSec,
          playbackRate: engine.getDeckState(active.id).playbackRate || 1,
          position: pos,
        });
      } catch {
        // ignore
      }
    }
  }

  const handlers = [
    ['play', () => {
      const active = activeMasterDeck();
      engine.play(active?.id || 'A');
    }],
    ['pause', () => {
      engine.pause('A');
      engine.pause('B');
    }],
    ['seekbackward', (details) => {
      const active = activeMasterDeck();
      const id = active?.id || 'A';
      const offset = details?.seekOffset || 10;
      engine.seek(id, Math.max(0, engine.getPlayheadSec(id) - offset));
    }],
    ['seekforward', (details) => {
      const active = activeMasterDeck();
      const id = active?.id || 'A';
      const offset = details?.seekOffset || 10;
      engine.seek(id, engine.getPlayheadSec(id) + offset);
    }],
    ['seekto', (details) => {
      const active = activeMasterDeck();
      const id = active?.id || 'A';
      if (Number.isFinite(details?.seekTime)) {
        engine.seek(id, details.seekTime);
      }
    }],
  ];

  for (const [action, fn] of handlers) {
    try {
      ms.setActionHandler(action, fn);
    } catch {
      // unsupported action on this platform
    }
  }

  return {
    update,
    destroy() {
      for (const [action] of handlers) {
        try {
          ms.setActionHandler(action, null);
        } catch {
          // ignore
        }
      }
    },
  };
}
