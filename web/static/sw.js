const CACHE_VERSION = '__ASSET_V__';
const SHELL_CACHE = `djayjay-shell-${CACHE_VERSION}`;

const SHELL_ASSETS = [
  './',
  './index.html',
  './manifest.webmanifest',
  './icons/app-icon.svg',
  './css/tokens.css',
  './css/console.css',
  './css/mobile.css',
  './css/crate.css',
  './css/beatbox.css',
  './js/theme-init.js',
  './js/dom.js',
  './js/icons.js',
  './js/camelot.js',
  './js/pointer-capture.js',
  './js/api.js',
  './js/state.js',
  './js/dsp-stem-eq.js',
  './js/sampler.js',
  './js/demo-synth.js',
  './js/local-files.js',
  './js/audio-engine.js',
  './js/viz-canvas.js',
  './js/midi-controller.js',
  './js/wake-lock.js',
  './js/media-session.js',
  './js/nd-analytics.js',
  './js/auth.js',
  './js/profile-sync.js',
  './js/output-popover.js',
  './js/crate-dialog.js',
  './js/beatbox-engine.js',
  './js/beatbox-view.js',
  './js/quick-tour.js',
  './js/dj-console.js',
  './js/main.js',
  './js/workers/audio-analyzer.js',
  './js/worklets/pcm-uplink-processor.js',
  './js/worklets/mic-capture-processor.js',
];

self.addEventListener('install', (event) => {
  event.waitUntil(
    caches.open(SHELL_CACHE).then((cache) => cache.addAll(SHELL_ASSETS).catch(() => {})),
  );
  self.skipWaiting();
});

self.addEventListener('activate', (event) => {
  event.waitUntil(
    caches.keys().then((keys) =>
      Promise.all(keys.filter((k) => k !== SHELL_CACHE).map((k) => caches.delete(k))),
    ),
  );
  self.clients.claim();
});

self.addEventListener('fetch', (event) => {
  const req = event.request;
  if (req.method !== 'GET') return;

  const url = new URL(req.url);
  if (url.origin !== self.location.origin) return;

  // Strictly pass through API, auth, stream, and Range audio requests to network
  if (
    req.headers.has('range') ||
    url.pathname.includes('/api/') ||
    url.pathname.includes('/auth/') ||
    url.pathname.includes('/stream/')
  ) {
    return;
  }

  event.respondWith(
    caches.match(req, { ignoreSearch: false }).then((cached) => {
      const networkFetch = fetch(req)
        .then((res) => {
          if (res && res.ok && res.type === 'basic') {
            const copy = res.clone();
            caches.open(SHELL_CACHE).then((cache) => cache.put(req, copy));
          }
          return res;
        })
        .catch(() => cached || caches.match('./index.html'));

      return cached || networkFetch;
    }),
  );
});
