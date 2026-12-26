import { apiGet, apiPost, resolveApiUrl } from './api.js';
import { clear, h, mount } from './dom.js';
import { icon } from './icons.js';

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
        oauthConfigured: Boolean(res.oauth_configured ?? (res.mode === 'google-oauth' && res.configured)),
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
    appCtx.actions.setAuth({ authenticated: false, isAdmin: false, user: null });
    appCtx.toast('Signed out', 'info');
  } catch (err) {
    appCtx.toast(`Sign-out failed: ${err.message}`, 'alert');
  }
}

/**
 * Render the compact header auth control (Google Sign-In / Profile Badge / Demo mode).
 */
export function renderAuthBadge(container, appCtx) {
  if (!container) return;
  const auth = appCtx.store.getState().auth;
  clear(container);

  if (auth.mode === 'none' || !auth.mode) {
    if (auth.allowPublicDemo) {
      container.appendChild(h('span', { class: 'badge badge-info' }, 'Demo mode'));
    }
    return;
  }

  if (auth.authenticated && auth.user) {
    const label = auth.user.name || auth.user.email || auth.user.subject || 'Signed in';
    const roleHint = auth.isAdmin ? 'Admin' : 'User';
    const badgeTitle = auth.user.email ? `${auth.user.email} (${roleHint})` : `${label} (${roleHint})`;
    mount(container, [
      h('span', { class: 'badge badge-live auth-user-badge', title: badgeTitle }, [
        icon('user', 14),
        h('span', { class: 'auth-user-name' }, label),
      ]),
      auth.mode === 'google-oauth' || auth.mode === 'token'
        ? h(
          'button',
          {
            type: 'button',
            class: 'btn btn-ghost btn-sm btn-header',
            title: 'Sign out',
            'aria-label': 'Sign out',
            onClick: () => signOut(appCtx),
          },
          [icon('logOut', 15), h('span', { class: 'btn-label' }, 'Sign out')],
        )
        : null,
    ]);
    return;
  }

  const oauthConfigured = Boolean(auth.oauthConfigured ?? (auth.mode === 'google-oauth' && auth.configured));
  if (oauthConfigured && !auth.authenticated) {
    mount(container, [
      auth.allowPublicDemo ? h('span', { class: 'badge badge-info' }, 'Demo mode') : null,
      h(
        'a',
        {
          href: resolveApiUrl('auth/login'),
          class: 'btn btn-secondary btn-sm btn-header',
          title: 'Sign in with Google',
          'aria-label': 'Sign in with Google',
        },
        [icon('logIn', 15), h('span', { class: 'btn-label' }, 'Sign in with Google')],
      ),
    ]);
    return;
  }

  if (auth.lanPlayback) {
    container.appendChild(
      h('span', { class: 'badge badge-live', title: 'Trusted local network playback control enabled' }, 'LAN Booth'),
    );
    return;
  }

  if (auth.allowPublicDemo) {
    container.appendChild(h('span', { class: 'badge badge-info' }, 'Read-only demo'));
  }
}
