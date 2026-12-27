import { apiDelete, apiGet, apiPost, apiPut } from './api.js';

const STORAGE_LAST_UID = 'djayjay_last_uid';

let syncTimer = null;
let hydrating = false;
let lastSyncedSnapshot = '';

export function trackKeyFor(track) {
  if (!track || typeof track !== 'object') return '';
  const src = String(track.source || (track.file ? 'local_file' : 'library')).toLowerCase();
  let raw = '';
  if (src === 'demo' || track.playable_reason === 'demo_synth') {
    raw = `demo-${track.id ?? track.title ?? 'synth'}`;
  } else if (src === 'local_file') {
    raw = `local-${track.localKey || track.id || track.title || 'file'}`;
  } else if (src === 'audius' || src === 'subsonic' || src === 'preview' || src === 'dlna') {
    raw = `${src}-${track.external_id || track.id || track.title || 'stream'}`;
  } else if (track.id != null) {
    raw = `lib-${track.id}`;
  }
  const clean = raw.replace(/[^A-Za-z0-9._:-]/g, '_').slice(0, 120);
  if (!clean || clean === '.' || clean === '..') return '';
  return clean;
}

function buildPrefsPayload(appCtx) {
  const st = appCtx.store.getState();
  const sinkDev = (st.audioOutputDevices || []).find((d) => d.deviceId === st.audioSinkId);
  return {
    theme: st.theme || 'glass',
    density: st.density || 'pro',
    wave_zoom_sec: Number(st.waveZoomSec || 8),
    auto_gain_target_lufs: Number(st.autoGainTargetLufs || -14),
    crossfader_mode: st.crossfaderMode || 'smooth',
    routing_mode: st.routingMode || 'auto',
    preferred_sink_label: sinkDev?.label || st.profile?.preferences?.preferred_sink_label || '',
    key_lock_default: Boolean(st.decks?.A?.keyLock),
    quantize_default: Boolean(st.decks?.A?.quantize ?? true),
  };
}

function snapshotProfilePayload(appCtx) {
  const preferences = buildPrefsPayload(appCtx);
  const midiMappings = appCtx.getMidiMappings ? appCtx.getMidiMappings() : {};
  return JSON.stringify({ preferences, midi_mappings: midiMappings });
}

export async function hydrateAuthenticatedProfile(appCtx) {
  const st = appCtx?.store?.getState();
  if (!st?.auth?.authenticated) {
    return null;
  }

  const uid = st.auth.user?.subject || st.auth.user?.email || '';
  try {
    const prev = window.localStorage?.getItem(STORAGE_LAST_UID) || '';
    if (uid && prev && prev !== uid) {
      appCtx.actions.resetCloudProfileState();
    }
    if (uid) {
      window.localStorage?.setItem(STORAGE_LAST_UID, uid);
    }
  } catch {
    // ignore storage limits
  }

  appCtx.actions.setProfileSyncing(true);
  hydrating = true;
  try {
    const [profRes, cratesRes, cuesRes] = await Promise.all([
      apiGet('api/profile'),
      apiGet('api/profile/crates'),
      apiGet('api/profile/cues'),
    ]);

    const profile = profRes?.profile || null;
    const backend = profRes?.backend || st.profileBackend || 'sqlite';
    appCtx.actions.setProfile(profile, backend);

    if (Array.isArray(cratesRes?.crates)) {
      appCtx.actions.setCloudCrates(cratesRes.crates);
    }

    const cuesMap = {};
    if (Array.isArray(cuesRes?.track_cues)) {
      for (const tc of cuesRes.track_cues) {
        if (tc?.track_key) {
          cuesMap[tc.track_key] = tc;
        }
      }
    }
    appCtx.actions.setCloudCues(cuesMap);

    if (profile?.preferences) {
      const prefs = profile.preferences;
      if (prefs.theme && prefs.theme !== appCtx.store.getState().theme) {
        appCtx.actions.setTheme(prefs.theme);
      }
      if (prefs.density) {
        const mapped = prefs.density === 'automix' ? 'party' : prefs.density;
        const isSmallScreen = typeof window !== 'undefined' && window.innerWidth < 1024;
        if (!(isSmallScreen && mapped === 'pro') && mapped !== appCtx.store.getState().density) {
          appCtx.actions.setDensity(mapped);
        }
      }
      if (prefs.wave_zoom_sec) {
        appCtx.actions.setWaveZoomSec(prefs.wave_zoom_sec);
      }
      if (prefs.auto_gain_target_lufs) {
        appCtx.actions.setAutoGainTargetLufs(prefs.auto_gain_target_lufs);
        appCtx.engine?.setAutoGainTargetLufs?.(prefs.auto_gain_target_lufs);
      }
      if (prefs.crossfader_mode) {
        appCtx.actions.setCrossfaderMode(prefs.crossfader_mode);
        appCtx.engine?.setCrossfaderMode?.(prefs.crossfader_mode);
      }
      if (prefs.routing_mode) {
        appCtx.actions.setRoutingMode(prefs.routing_mode);
      }
      if (prefs.preferred_sink_label && appCtx.engine?.supportsSinkId?.()) {
        const curSt = appCtx.store.getState();
        if (!curSt.audioSinkId) {
          const match = (curSt.audioOutputDevices || []).find((d) => d.label === prefs.preferred_sink_label);
          if (match?.deviceId) {
            appCtx.engine.setOutputDevice(match.deviceId).then(() => {
              appCtx.actions.setAudioSink(match.deviceId);
            }).catch(() => {});
          }
        }
      }
    }

    if (profile?.midi_mappings && typeof profile.midi_mappings === 'object' && appCtx.setMidiMappings) {
      appCtx.setMidiMappings(profile.midi_mappings);
    }

    lastSyncedSnapshot = snapshotProfilePayload(appCtx);
    return profile;
  } catch {
    return null;
  } finally {
    hydrating = false;
    appCtx.actions.setProfileSyncing(false);
  }
}

export function schedulePreferenceSync(appCtx) {
  const st = appCtx?.store?.getState();
  if (hydrating || !st?.auth?.authenticated || !st?.profile) {
    return;
  }
  const snap = snapshotProfilePayload(appCtx);
  if (snap === lastSyncedSnapshot) {
    return;
  }
  if (syncTimer) clearTimeout(syncTimer);
  syncTimer = setTimeout(async () => {
    syncTimer = null;
    const cur = appCtx.store.getState();
    if (!cur.auth?.authenticated) return;
    const payload = {
      preferences: buildPrefsPayload(appCtx),
      midi_mappings: appCtx.getMidiMappings ? appCtx.getMidiMappings() : undefined,
    };
    const nextSnap = JSON.stringify({
      preferences: payload.preferences,
      midi_mappings: payload.midi_mappings || {},
    });
    if (nextSnap === lastSyncedSnapshot) return;
    appCtx.actions.setProfileSyncing(true);
    try {
      const res = await apiPut('api/profile', payload);
      if (res?.profile) {
        lastSyncedSnapshot = nextSnap;
        appCtx.actions.setProfile(res.profile, res.backend);
      }
    } catch {
      // ignore transient offline/save failures
    } finally {
      appCtx.actions.setProfileSyncing(false);
    }
  }, 450);
}

export async function updateDisplayName(appCtx, displayName) {
  const clean = String(displayName || '').trim();
  if (!clean) {
    throw new Error('Display name cannot be empty');
  }
  const res = await apiPut('api/profile', { display_name: clean });
  if (res?.profile) {
    appCtx.actions.setProfile(res.profile, res.backend);
  }
  return res?.profile || null;
}

export async function saveCloudCrate(appCtx, name, tracks) {
  const cleanName = String(name || '').trim();
  if (!cleanName) {
    throw new Error('Crate name is required');
  }
  const mappedTracks = (Array.isArray(tracks) ? tracks : []).slice(0, 250).map((t) => ({
    id: t?.id != null ? String(t.id) : '',
    source: t?.source === 'demo' || t?.playable_reason === 'demo_synth'
      ? 'demo'
      : t?.source === 'local_file'
        ? 'local_file'
        : 'library',
    local_key: String(t?.localKey || t?.local_key || ''),
    title: String(t?.title || 'Untitled'),
    artist: String(t?.artist || 'Unknown'),
    bpm: Number(t?.bpm) || 0,
    key_camelot: String(t?.key_camelot || ''),
    duration_sec: Number(t?.duration_sec ?? (t?.duration_ms ? t.duration_ms / 1000 : 0)) || 0,
  }));

  const res = await apiPost('api/profile/crates', {
    name: cleanName,
    tracks: mappedTracks,
  });
  const saved = res?.crate;
  if (saved) {
    const existing = appCtx.store.getState().cloudCrates || [];
    const next = [saved, ...existing.filter((c) => c.id !== saved.id)];
    appCtx.actions.setCloudCrates(next);
  }
  return saved;
}

export async function deleteCloudCrate(appCtx, crateID) {
  if (!crateID) return;
  await apiDelete(`api/profile/crates/${encodeURIComponent(crateID)}`);
  const existing = appCtx.store.getState().cloudCrates || [];
  appCtx.actions.setCloudCrates(existing.filter((c) => c.id !== crateID));
}

export function getSavedTrackCues(appCtx, track) {
  const key = trackKeyFor(track);
  if (!key) return null;
  const cuesMap = appCtx?.store?.getState()?.cloudCues || {};
  return cuesMap[key] || null;
}

export async function saveTrackCues(appCtx, track, cuesArr, deckMeta = {}) {
  const st = appCtx?.store?.getState();
  if (!st?.auth?.authenticated) return null;
  const key = trackKeyFor(track);
  if (!key) return null;

  const hotCues = [];
  if (Array.isArray(cuesArr)) {
    for (let i = 0; i < 8 && i < cuesArr.length; i += 1) {
      const pos = cuesArr[i];
      if (pos !== null && pos !== undefined && Number.isFinite(Number(pos)) && Number(pos) >= 0) {
        hotCues.push({ index: i, pos_sec: Number(pos) });
      }
    }
  }

  try {
    const res = await apiPut(`api/profile/cues/${encodeURIComponent(key)}`, {
      bpm: Number(deckMeta.bpm ?? track?.bpm) || 0,
      key_camelot: String(deckMeta.keyCamelot || track?.key_camelot || ''),
      mix_in_ms: Number(deckMeta.mixInMs ?? track?.mix_in_ms) || 0,
      mix_out_ms: Number(deckMeta.mixOutMs ?? track?.mix_out_ms) || 0,
      hot_cues: hotCues,
    });
    if (res?.track_cues) {
      const curMap = appCtx.store.getState().cloudCues || {};
      appCtx.actions.setCloudCues({ ...curMap, [key]: res.track_cues });
      return res.track_cues;
    }
  } catch {
    // ignore transient sync error
  }
  return null;
}

export async function exportProfileJson() {
  const payload = await apiGet('api/profile/export');
  const blob = new Blob([JSON.stringify(payload, null, 2)], { type: 'application/json' });
  const url = URL.createObjectURL(blob);
  const a = document.createElement('a');
  a.href = url;
  a.download = `djayjay-profile-${new Date().toISOString().slice(0, 10)}.json`;
  document.body.appendChild(a);
  a.click();
  a.remove();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
  return payload;
}

export async function resetCloudProfile(appCtx) {
  await apiDelete('api/profile');
  appCtx.actions.resetCloudProfileState();
  lastSyncedSnapshot = '';
  return hydrateAuthenticatedProfile(appCtx);
}

export function resetLocalProfileState(appCtx) {
  if (syncTimer) {
    clearTimeout(syncTimer);
    syncTimer = null;
  }
  lastSyncedSnapshot = '';
  hydrating = false;
  try {
    window.localStorage?.removeItem(STORAGE_LAST_UID);
  } catch {
    // ignore
  }
  appCtx?.actions?.resetCloudProfileState?.();
}
