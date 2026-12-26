const SSE_EVENT_NAMES = [
  'status',
  'outputs',
  'relay',
  'scan',
  'warmup',
  'ip_drift',
  'auth',
  'ping',
];

let activeSseCleanup = null;

/**
 * Derive base path from optional <meta name="base-path"> or document.baseURI,
 * defaulting to relative './' so sub-path deployments work out of the box.
 * @returns {string}
 */
export function apiBase() {
  if (typeof document !== 'undefined') {
    const meta = document.querySelector('meta[name="base-path"]');
    const raw = meta ? (meta.getAttribute('content') || '').trim() : '';
    if (raw) {
      return raw.endsWith('/') ? raw : `${raw}/`;
    }
  }
  return './';
}

/**
 * Read the boot-computed asset cache-buster version from <meta name="asset-v">.
 * @returns {string}
 */
export function assetVersion() {
  const meta = typeof document !== 'undefined'
    ? document.querySelector('meta[name="asset-v"]')
    : null;
  return meta ? (meta.getAttribute('content') || '') : '';
}

export function resolveApiUrl(path) {
  const clean = String(path || '').replace(/^\/+/, '');
  return `${apiBase()}${clean}`;
}

async function request(method, path, body, opts = {}) {
  const headers = {
    Accept: 'application/json',
    ...(opts.headers || {}),
  };
  const init = {
    method,
    credentials: 'same-origin',
    headers,
    signal: opts.signal,
  };

  if (body !== undefined) {
    headers['Content-Type'] = 'application/json';
    init.body = typeof body === 'string' ? body : JSON.stringify(body);
  }

  const res = await fetch(resolveApiUrl(path), init);
  const contentType = res.headers.get('content-type') || '';
  let payload = null;
  if (res.status !== 204) {
    if (contentType.includes('application/json')) {
      payload = await res.json().catch(() => null);
    } else {
      payload = await res.text().catch(() => '');
    }
  }

  if (!res.ok) {
    const msg =
      (payload && typeof payload === 'object' && (payload.error || payload.detail || payload.message)) ||
      res.statusText ||
      `HTTP ${res.status}`;
    const err = new Error(String(msg));
    err.status = res.status;
    err.payload = payload;
    throw err;
  }

  return payload;
}

export function apiGet(path, opts) {
  return request('GET', path, undefined, opts);
}

export function apiPost(path, body, opts) {
  return request('POST', path, body, opts);
}

export function apiPut(path, body, opts) {
  return request('PUT', path, body, opts);
}

export function apiDelete(path, opts) {
  return request('DELETE', path, undefined, opts);
}

/**
 * Subscribe to the single multiplexed SSE endpoint (./api/events).
 * Pauses/closes on document.hidden and pagehide; reconnects with bounded backoff on resume.
 * @param {(event: { type: string, data: unknown }) => void} onEvent
 * @returns {() => void}
 */
export function subscribeEvents(onEvent) {
  if (typeof activeSseCleanup === 'function') {
    activeSseCleanup();
  }

  let source = null;
  let retryTimer = null;
  let closed = false;
  let backoffMs = 1000;
  const maxBackoffMs = 15000;

  const clearTimer = () => {
    if (retryTimer !== null) {
      clearTimeout(retryTimer);
      retryTimer = null;
    }
  };

  const closeSource = () => {
    clearTimer();
    if (source) {
      source.close();
      source = null;
    }
  };

  const parseData = (raw) => {
    if (typeof raw !== 'string' || !raw.length) {
      return null;
    }
    try {
      return JSON.parse(raw);
    } catch {
      return raw;
    }
  };

  const scheduleReconnect = () => {
    if (closed || document.hidden || retryTimer !== null) {
      return;
    }
    const waitMs = backoffMs;
    backoffMs = Math.min(maxBackoffMs, backoffMs * 2);
    retryTimer = setTimeout(() => {
      retryTimer = null;
      connect();
    }, waitMs);
  };

  const connect = () => {
    if (closed || document.hidden || source) {
      return;
    }
    clearTimer();
    const es = new EventSource(resolveApiUrl('api/events'));
    source = es;

    es.addEventListener('open', () => {
      backoffMs = 1000;
    });

    es.addEventListener('message', (ev) => {
      if (typeof onEvent === 'function') {
        onEvent({ type: 'message', data: parseData(ev.data) });
      }
    });

    for (const type of SSE_EVENT_NAMES) {
      es.addEventListener(type, (ev) => {
        if (typeof onEvent === 'function') {
          onEvent({ type, data: parseData(ev.data) });
        }
      });
    }

    es.addEventListener('error', () => {
      if (source === es) {
        es.close();
        source = null;
      }
      scheduleReconnect();
    });
  };

  const handleVisibility = () => {
    if (document.hidden) {
      closeSource();
    } else if (!closed) {
      backoffMs = 1000;
      connect();
    }
  };

  const handlePageHide = () => {
    closeSource();
  };

  const handlePageShow = () => {
    if (!closed && !document.hidden) {
      backoffMs = 1000;
      connect();
    }
  };

  document.addEventListener('visibilitychange', handleVisibility);
  window.addEventListener('pagehide', handlePageHide);
  window.addEventListener('pageshow', handlePageShow);

  if (!document.hidden) {
    connect();
  }

  const cleanup = () => {
    closed = true;
    closeSource();
    document.removeEventListener('visibilitychange', handleVisibility);
    window.removeEventListener('pagehide', handlePageHide);
    window.removeEventListener('pageshow', handlePageShow);
    if (activeSseCleanup === cleanup) {
      activeSseCleanup = null;
    }
  };

  activeSseCleanup = cleanup;
  return cleanup;
}
