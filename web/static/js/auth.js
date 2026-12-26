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
        authenticated: Boolean(res.authenticated),
        allowPublicDemo: Boolean(res.allow_public_demo),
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
    appCtx.actions.setAuth({ authenticated: false, user: null });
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
    mount(container, [
      h('span', { class: 'badge badge-live auth-user-badge', title: auth.user.email || label }, [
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

  if (auth.mode === 'google-oauth') {
    mount(container, [
      h(
        'a',
        {
          href: resolveApiUrl('auth/login'),
          class: 'btn btn-secondary btn-sm btn-header',
          'aria-label': 'Sign in with Google',
        },
        [icon('logIn', 15), h('span', { class: 'btn-label' }, 'Sign in')],
      ),
    ]);
    return;
  }

  if (auth.allowPublicDemo) {
    container.appendChild(h('span', { class: 'badge badge-info' }, 'Read-only demo'));
  }
}
