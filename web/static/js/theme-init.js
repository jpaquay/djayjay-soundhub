(function initTheme() {
  var VALID = { glass: true, oled: true, daylight: true };
  var STORAGE_KEY = 'djayjay_theme';
  var theme = 'glass';

  try {
    var saved = window.localStorage.getItem(STORAGE_KEY);
    if (saved && VALID[saved]) {
      theme = saved;
    } else if (
      typeof window.matchMedia === 'function' &&
      window.matchMedia('(prefers-color-scheme: light)').matches
    ) {
      theme = 'daylight';
    }
  } catch (e) {
    // localStorage unavailable in restricted contexts
  }

  var root = document.documentElement;
  root.setAttribute('data-theme', theme);

  var metaScheme = document.querySelector('meta[name="color-scheme"]');
  if (metaScheme) {
    metaScheme.setAttribute('content', theme === 'daylight' ? 'light' : 'dark');
  }
})();
