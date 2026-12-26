/**
 * Automatic Screen Wake Lock manager for live DJ sessions.
 * Acquires navigator.wakeLock.request('screen') while a deck is playing
 * and releases when paused; re-acquires cleanly on visibilitychange.
 */

export function createWakeLockManager() {
  let sentinel = null;
  let desiredActive = false;

  const isSupported = () =>
    typeof navigator !== 'undefined' &&
    navigator.wakeLock &&
    typeof navigator.wakeLock.request === 'function';

  async function acquire() {
    if (!isSupported() || !desiredActive || sentinel || document.hidden) {
      return;
    }
    try {
      const next = await navigator.wakeLock.request('screen');
      sentinel = next;
      next.addEventListener('release', () => {
        if (sentinel === next) {
          sentinel = null;
        }
      });
    } catch {
      // Permission denied or battery saver active
    }
  }

  async function release() {
    if (!sentinel) return;
    const current = sentinel;
    sentinel = null;
    try {
      await current.release();
    } catch {
      // ignore
    }
  }

  const onVisibility = () => {
    if (document.hidden) {
      release();
    } else if (desiredActive) {
      acquire();
    }
  };

  if (typeof document !== 'undefined') {
    document.addEventListener('visibilitychange', onVisibility);
  }

  return {
    syncPlaying(isAnyDeckPlaying) {
      desiredActive = Boolean(isAnyDeckPlaying);
      if (desiredActive) {
        acquire();
      } else {
        release();
      }
    },
    destroy() {
      desiredActive = false;
      release();
      if (typeof document !== 'undefined') {
        document.removeEventListener('visibilitychange', onVisibility);
      }
    },
  };
}
