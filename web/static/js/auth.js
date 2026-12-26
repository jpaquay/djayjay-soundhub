import { apiGet, apiPost, resolveApiUrl } from './api.js';
import { clear, h, mount } from './dom.js';
import { icon } from './icons.js';
import {
  deleteCloudCrate,
  exportProfileJson,
  resetCloudProfile,
  resetLocalProfileState,
  saveCloudCrate,
  updateDisplayName,
} from './profile-sync.js';

let popoverRoot = null;
let popoverAppCtx = null;
let resetArmed = false;
let resetTimer = null;
let lastPopoverKey = '';

/**
 * Fetch current authentication state from ./auth/me and update store.
 */
export async function refreshAuthState(actions) {
  try {
    const res = await apiGet('auth/me');
    if (res && typeof res === 'object') {
      actions.setAuth({
        mode: res.mode || 'none',
        configured: Boolean(res.configured),
        oauthConfigured: Boolean(res.oauth_configured ?? ((res.mode === 'google-oauth' || res.mode === 'iap-oauth') && res.configured)),
        iapConfigured: Boolean(res.iap_configured ?? (res.mode === 'iap' && res.configured)),
        authenticated: Boolean(res.authenticated),
        allowPublicDemo: Boolean(res.allow_public_demo),
        allowLanPlayback: Boolean(res.allow_lan_playback),
        lanPlayback: Boolean(res.lan_playback),
        network: res.network || 'unknown',
        isAdmin: Boolean(res.is_admin),
        user: res.user || res.principal || null,
      });
    }
  } catch {
    // Offline or standalone browser demo mode
  }
}

export async function signOut(appCtx) {
  try {
    await apiPost('auth/logout', {});
    document.getElementById('profile-popover')?.hidePopover?.();
    resetLocalProfileState(appCtx);
    appCtx.actions.setAuth({ authenticated: false, isAdmin: false, user: null });
    appCtx.toast('Signed out cleanly', 'info');
  } catch (err) {
    appCtx.toast(`Sign-out failed: ${err.message}`, 'alert');
  }
}

function initialsForUser(profile, user) {
  const src = String(profile?.display_name || user?.name || user?.email || 'DJ').trim();
  const parts = src.split(/[\s@._-]+/).filter(Boolean);
  if (parts.length >= 2) {
    return (parts[0][0] + parts[1][0]).toUpperCase();
  }
  return src.slice(0, 2).toUpperCase() || 'DJ';
}

function authMethodLabel(auth) {
  const method = auth?.user?.auth_method || auth?.mode || '';
  if (method === 'iap') return 'Cloud IAP';
  if (method === 'google-oauth' || method === 'iap-oauth') return 'Google Sign-In';
  if (method === 'tailscale') return 'Tailscale';
  if (method === 'token') return 'Operator Token';
  return 'Local';
}

function backendLabel(backend) {
  if (backend === 'firestore') return 'Firestore synced';
  if (backend === 'sqlite') return 'Local profile synced';
  return 'Profile ready';
}

export function initProfilePopover(el, appCtx) {
  popoverRoot = el;
  popoverAppCtx = appCtx;
  lastPopoverKey = '';
  renderProfilePopover(true);
}

export function renderProfilePopover(force = false) {
  if (!popoverRoot || !popoverAppCtx) return;
  const st = popoverAppCtx.store.getState();
  const auth = st.auth || {};

  if (!auth.authenticated || !auth.user) {
    if (lastPopoverKey !== 'anon') {
      clear(popoverRoot);
      lastPopoverKey = 'anon';
    }
    return;
  }

  const profile = st.profile;
  const prefs = profile?.preferences || {};
  const crates = Array.isArray(st.cloudCrates) ? st.cloudCrates : [];
  const cuesCount = Object.keys(st.cloudCues || {}).length;
  const midiCount = Object.keys(profile?.midi_mappings || {}).length;
  const displayName = profile?.display_name || auth.user.name || auth.user.email || 'DJ';
  const nextKey = JSON.stringify([
    auth.user.subject,
    auth.user.email,
    auth.isAdmin,
    displayName,
    st.profileSyncing,
    st.profileBackend,
    crates.map((c) => `${c.id}:${c.name}:${c.tracks?.length || 0}`).join(','),
    cuesCount,
    midiCount,
    prefs.theme || st.theme,
    prefs.density || st.density,
    prefs.auto_gain_target_lufs || st.autoGainTargetLufs,
    prefs.crossfader_mode || st.crossfaderMode,
    resetArmed,
  ]);
  if (!force && nextKey === lastPopoverKey) {
    return;
  }
  if (!force && popoverRoot.contains(document.activeElement) && document.activeElement?.tagName === 'INPUT') {
    return;
  }
  lastPopoverKey = nextKey;
  clear(popoverRoot);

  const initials = initialsForUser(profile, auth.user);

  const head = h('div', { class: 'profile-head' }, [
    h('span', { class: 'auth-avatar auth-avatar-lg', 'aria-hidden': 'true' }, initials),
    h('div', { class: 'deck-meta' }, [
      h('div', { class: 'deck-track-title' }, displayName),
      auth.user.email ? h('div', { class: 'deck-track-artist' }, auth.user.email) : null,
      h('div', { class: 'row-actions' }, [
        h('span', { class: 'badge badge-info' }, authMethodLabel(auth)),
        h('span', { class: 'badge badge-live' }, st.profileSyncing ? 'Syncing...' : backendLabel(st.profileBackend)),
        auth.isAdmin ? h('span', { class: 'badge badge-live' }, 'Admin') : null,
      ]),
    ]),
    h(
      'button',
      {
        type: 'button',
        class: 'btn btn-ghost btn-sm',
        'aria-label': 'Close profile menu',
        onClick: () => popoverRoot.hidePopover?.(),
      },
      icon('close', 16),
    ),
  ]);

  const nameInput = h('input', {
    type: 'text',
    class: 'search-input',
    maxlength: '80',
    value: displayName,
    placeholder: 'DJ Display Name',
    'aria-label': 'DJ display name',
  });
  const saveNameBtn = h(
    'button',
    {
      type: 'button',
      class: 'btn btn-primary btn-sm',
      onClick: async () => {
        saveNameBtn.disabled = true;
        try {
          await updateDisplayName(popoverAppCtx, nameInput.value);
          popoverAppCtx.toast('Profile display name saved', 'live');
          renderProfilePopover(true);
        } catch (err) {
          popoverAppCtx.toast(`Could not save name: ${err.message}`, 'alert');
        } finally {
          saveNameBtn.disabled = false;
        }
      },
    },
    [icon('save', 14), 'Save'],
  );

  const statsGrid = h('div', { class: 'profile-stat-grid' }, [
    h('div', { class: 'profile-stat-item' }, [
      h('span', { class: 'deck-track-artist' }, 'Theme / View'),
      h('strong', null, `${prefs.theme || st.theme} / ${prefs.density || st.density}`),
    ]),
    h('div', { class: 'profile-stat-item' }, [
      h('span', { class: 'deck-track-artist' }, 'LUFS / Crossfade'),
      h('strong', { class: 'tabular' }, `${prefs.auto_gain_target_lufs || st.autoGainTargetLufs} / ${prefs.crossfader_mode || st.crossfaderMode}`),
    ]),
    h('div', { class: 'profile-stat-item' }, [
      h('span', { class: 'deck-track-artist' }, 'Cloud Crates'),
      h('strong', { class: 'tabular' }, String(crates.length)),
    ]),
    h('div', { class: 'profile-stat-item' }, [
      h('span', { class: 'deck-track-artist' }, 'Cues / MIDI'),
      h('strong', { class: 'tabular' }, `${cuesCount} / ${midiCount}`),
    ]),
  ]);

  const queueTracks = st.crate?.queue || [];
  const crateNameInput = h('input', {
    type: 'text',
    class: 'search-input',
    maxlength: '80',
    placeholder: queueTracks.length
      ? `Save ${queueTracks.length} queued track(s) as crate`
      : 'Crate name (saves queue or loaded decks)',
    'aria-label': 'New cloud crate name',
  });
  const saveCrateBtn = h(
    'button',
    {
      type: 'button',
      class: 'btn btn-secondary btn-sm',
      onClick: async () => {
        const tracksToSave = queueTracks.length > 0
          ? queueTracks
          : [st.decks?.A?.track, st.decks?.B?.track].filter(Boolean);
        saveCrateBtn.disabled = true;
        try {
          const saved = await saveCloudCrate(popoverAppCtx, crateNameInput.value || 'Live Set', tracksToSave);
          crateNameInput.value = '';
          popoverAppCtx.toast(`Saved cloud crate "${saved?.name || 'Set'}"`, 'live');
          renderProfilePopover(true);
        } catch (err) {
          popoverAppCtx.toast(`Save crate failed: ${err.message}`, 'alert');
        } finally {
          saveCrateBtn.disabled = false;
        }
      },
    },
    [icon('plus', 14), 'Save Set'],
  );

  const crateList = h('div', { class: 'profile-crates-list' });
  if (!crates.length) {
    crateList.appendChild(
      h('p', { class: 'deck-track-artist' }, 'No cloud crates yet. Queue tracks or load decks and save your set across devices.'),
    );
  } else {
    for (const c of crates.slice(0, 6)) {
      const count = Array.isArray(c.tracks) ? c.tracks.length : 0;
      crateList.appendChild(
        h('div', { class: 'profile-crate-row' }, [
          h('div', { class: 'deck-meta' }, [
            h('span', { class: 'deck-track-title' }, c.name),
            h('span', { class: 'deck-track-artist tabular' }, `${count} track(s)`),
          ]),
          h('div', { class: 'row-actions' }, [
            h(
              'button',
              {
                type: 'button',
                class: 'btn btn-ghost btn-sm',
                onClick: () => {
                  const demos = popoverAppCtx.store.getState().demoTracks || [];
                  const first = c.tracks?.[0];
                  if (!first) {
                    popoverAppCtx.toast('Crate is empty', 'info');
                    return;
                  }
                  const demoMatch = first.source === 'demo'
                    ? demos.find((d) => String(d.id) === String(first.id) || d.title === first.title)
                    : null;
                  if (demoMatch) {
                    popoverAppCtx.loadDeck('A', demoMatch);
                    popoverAppCtx.toast(`Loaded "${first.title}" from ${c.name}`, 'live');
                  } else if (first.source === 'library' && first.id) {
                    popoverAppCtx.loadDeck('A', { ...first, id: Number(first.id) || first.id, source: 'library' });
                  } else {
                    popoverAppCtx.openCrate(first.title || '');
                  }
                  popoverRoot.hidePopover?.();
                },
              },
              'Load',
            ),
            h(
              'button',
              {
                type: 'button',
                class: 'btn btn-ghost btn-sm',
                'aria-label': `Delete cloud crate ${c.name}`,
                onClick: async () => {
                  try {
                    await deleteCloudCrate(popoverAppCtx, c.id);
                    popoverAppCtx.toast(`Removed crate "${c.name}"`, 'info');
                    renderProfilePopover(true);
                  } catch (err) {
                    popoverAppCtx.toast(`Delete failed: ${err.message}`, 'alert');
                  }
                },
              },
              icon('trash', 14),
            ),
          ]),
        ]),
      );
    }
  }

  const resetBtn = h(
    'button',
    {
      type: 'button',
      class: resetArmed ? 'btn btn-danger btn-sm' : 'btn btn-ghost btn-sm',
      onClick: async () => {
        if (!resetArmed) {
          resetArmed = true;
          renderProfilePopover(true);
          if (resetTimer) clearTimeout(resetTimer);
          resetTimer = setTimeout(() => {
            resetArmed = false;
            renderProfilePopover(true);
          }, 4000);
          return;
        }
        resetArmed = false;
        if (resetTimer) {
          clearTimeout(resetTimer);
          resetTimer = null;
        }
        try {
          await resetCloudProfile(popoverAppCtx);
          popoverAppCtx.toast('Cloud profile reset to defaults', 'info');
          renderProfilePopover(true);
        } catch (err) {
          popoverAppCtx.toast(`Profile reset failed: ${err.message}`, 'alert');
        }
      },
    },
    resetArmed ? 'Confirm reset' : 'Reset profile',
  );

  const exportBtn = h(
    'button',
    {
      type: 'button',
      class: 'btn btn-secondary btn-sm',
      onClick: async () => {
        try {
          await exportProfileJson();
          popoverAppCtx.toast('Exported DJayJay profile JSON', 'live');
        } catch (err) {
          popoverAppCtx.toast(`Export failed: ${err.message}`, 'alert');
        }
      },
    },
    [icon('download', 14), 'Export JSON'],
  );

  const showSignOut = auth.mode === 'google-oauth' || auth.mode === 'iap-oauth' || auth.mode === 'token';
  const signOutBtn = showSignOut
    ? h(
      'button',
      {
        type: 'button',
        class: 'btn btn-danger btn-sm',
        onClick: () => signOut(popoverAppCtx),
      },
      [icon('logOut', 14), 'Sign out'],
    )
    : null;

  mount(popoverRoot, [
    head,
    h('div', { class: 'profile-section' }, [
      h('div', { class: 'profile-form-row' }, [nameInput, saveNameBtn]),
      statsGrid,
    ]),
    h('div', { class: 'profile-section' }, [
      h('div', { class: 'panel-card-head' }, [
        h('strong', null, 'Cloud Crates & Saved Sets'),
      ]),
      h('div', { class: 'profile-form-row' }, [crateNameInput, saveCrateBtn]),
      crateList,
    ]),
    h('div', { class: 'profile-footer' }, [
      h('div', { class: 'row-actions' }, [exportBtn, resetBtn]),
      signOutBtn,
    ]),
  ]);
}

/**
 * Render the compact header auth control (Google Sign-In / Profile Popover Button / Demo mode).
 */
export function renderAuthBadge(container, appCtx) {
  if (!container) return;
  const st = appCtx.store.getState();
  const auth = st.auth;
  clear(container);

  if (auth.mode === 'none' || !auth.mode) {
    if (auth.allowPublicDemo) {
      container.appendChild(h('span', { class: 'badge badge-info auth-demo-badge' }, 'Demo mode'));
    }
    renderProfilePopover();
    return;
  }

  if (auth.authenticated && auth.user) {
    const label = st.profile?.display_name || auth.user.name || auth.user.email || auth.user.subject || 'Profile';
    const initials = initialsForUser(st.profile, auth.user);
    const roleHint = auth.isAdmin ? 'Admin' : 'DJ Profile';
    const badgeTitle = auth.user.email ? `${auth.user.email} (${roleHint})` : `${label} (${roleHint})`;

    mount(container, [
      h(
        'button',
        {
          type: 'button',
          class: 'btn btn-secondary btn-sm btn-header auth-profile-btn',
          popoverTarget: 'profile-popover',
          'aria-haspopup': 'dialog',
          'aria-controls': 'profile-popover',
          title: badgeTitle,
          'aria-label': `Open profile menu for ${label}`,
        },
        [
          h('span', { class: 'auth-avatar', 'aria-hidden': 'true' }, initials),
          h('span', { class: 'btn-label auth-user-name' }, label),
        ],
      ),
    ]);
    renderProfilePopover();
    return;
  }

  const oauthConfigured = Boolean(auth.oauthConfigured ?? ((auth.mode === 'google-oauth' || auth.mode === 'iap-oauth') && auth.configured));
  if (oauthConfigured && !auth.authenticated) {
    mount(container, [
      auth.allowPublicDemo ? h('span', { class: 'badge badge-info auth-demo-badge' }, 'Demo mode') : null,
      h(
        'a',
        {
          href: resolveApiUrl('auth/login'),
          class: 'btn btn-primary btn-sm btn-header',
          title: 'Sign in with Google to save your DJ profile and crates',
          'aria-label': 'Sign in with Google',
        },
        [icon('logIn', 15), h('span', { class: 'btn-label' }, 'Sign in with Google')],
      ),
    ]);
    renderProfilePopover();
    return;
  }

  if (auth.lanPlayback) {
    container.appendChild(
      h('span', { class: 'badge badge-live', title: 'Trusted local network playback control enabled' }, 'LAN Booth'),
    );
    renderProfilePopover();
    return;
  }

  if (auth.allowPublicDemo) {
    container.appendChild(h('span', { class: 'badge badge-info auth-demo-badge' }, 'Read-only demo'));
  }
  renderProfilePopover();
}
