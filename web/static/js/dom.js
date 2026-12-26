const SVG_NS = 'http://www.w3.org/2000/svg';

const BOOLEAN_ATTRS = new Set([
  'hidden',
  'disabled',
  'checked',
  'selected',
  'open',
  'readonly',
  'multiple',
  'required',
  'autofocus',
]);

/**
 * Clamp a numeric value to [min, max].
 * @param {number} val
 * @param {number} min
 * @param {number} max
 * @returns {number}
 */
export function clamp(val, min, max) {
  const num = Number(val);
  if (!Number.isFinite(num)) {
    return min;
  }
  return Math.min(max, Math.max(min, num));
}

/**
 * Format seconds as M:SS or H:MM:SS.
 * @param {number} seconds
 * @returns {string}
 */
export function formatTime(seconds) {
  const total = Math.max(0, Math.floor(Number.isFinite(Number(seconds)) ? Number(seconds) : 0));
  const hrs = Math.floor(total / 3600);
  const mins = Math.floor((total % 3600) / 60);
  const secs = total % 60;
  const secPad = secs < 10 ? `0${secs}` : String(secs);
  if (hrs > 0) {
    const minPad = mins < 10 ? `0${mins}` : String(mins);
    return `${hrs}:${minPad}:${secPad}`;
  }
  return `${mins}:${secPad}`;
}

/**
 * Map a normalized ratio [0..1] to discrete CSS class .scale-0 .. .scale-20.
 * @param {number} ratio
 * @returns {string}
 */
export function scaleClass(ratio) {
  const safe = Number.isFinite(Number(ratio)) ? Number(ratio) : 0;
  return `scale-${clamp(Math.round(safe * 20), 0, 20)}`;
}

/**
 * Create a safe text node.
 * @param {unknown} str
 * @returns {Text}
 */
export function text(str) {
  return document.createTextNode(str == null ? '' : String(str));
}

function appendChildren(parent, children) {
  for (const child of children) {
    if (child == null || child === false || child === true) {
      continue;
    }
    if (Array.isArray(child)) {
      appendChildren(parent, child);
    } else if (child instanceof Node) {
      parent.appendChild(child);
    } else {
      parent.appendChild(text(child));
    }
  }
}

/**
 * Create an element safely via DOM APIs (blocks inline style and on* string attributes).
 * @param {string} tag
 * @param {Record<string, unknown> | null} [attrs]
 * @param {...unknown} children
 * @returns {Element}
 */
export function h(tag, attrs = null, ...children) {
  const isSvg = tag === 'svg' || (attrs && attrs.ns === SVG_NS);
  const el = isSvg
    ? document.createElementNS(SVG_NS, tag)
    : document.createElement(tag);

  if (attrs && typeof attrs === 'object') {
    for (const [key, val] of Object.entries(attrs)) {
      if (val == null || key === 'ns') {
        continue;
      }
      if (key === 'style') {
        continue;
      }
      if (key === 'on' && typeof val === 'object') {
        for (const [evt, fn] of Object.entries(val)) {
          if (typeof fn === 'function') {
            el.addEventListener(evt, fn);
          }
        }
        continue;
      }
      if (key.startsWith('on')) {
        if (typeof val === 'function') {
          el.addEventListener(key.slice(2).toLowerCase(), val);
        }
        continue;
      }
      if (key === 'class' || key === 'className') {
        const cls = Array.isArray(val) ? val.filter(Boolean).join(' ') : String(val);
        if (cls) {
          el.setAttribute('class', cls);
        }
        continue;
      }
      if (key === 'dataset' && typeof val === 'object' && 'dataset' in el) {
        for (const [dk, dv] of Object.entries(val)) {
          if (dv != null) {
            el.dataset[dk] = String(dv);
          }
        }
        continue;
      }
      if (key === 'textContent') {
        el.textContent = String(val);
        continue;
      }
      if (key === 'popoverTarget') {
        el.setAttribute('popovertarget', String(val));
        continue;
      }
      if (key === 'value' && 'value' in el) {
        el.value = String(val);
        if (tag === 'option') {
          el.setAttribute('value', String(val));
        }
        continue;
      }
      const lowerKey = key.toLowerCase();
      if (BOOLEAN_ATTRS.has(lowerKey)) {
        el.toggleAttribute(lowerKey, Boolean(val));
        continue;
      }
      el.setAttribute(key, String(val));
    }
  }

  appendChildren(el, children);
  return el;
}

/**
 * Append children into a parent node.
 * @param {Element | DocumentFragment} parent
 * @param {...unknown} children
 * @returns {Element | DocumentFragment}
 */
export function mount(parent, ...children) {
  appendChildren(parent, children);
  return parent;
}

/**
 * Clear all children from an element safely.
 * @param {Element} el
 * @returns {Element}
 */
export function clear(el) {
  el.replaceChildren();
  return el;
}

/**
 * Attach a delegated event listener bound to an optional AbortSignal.
 * @param {EventTarget} root
 * @param {string} event
 * @param {string} selector
 * @param {(ev: Event, matched: Element) => void} handler
 * @param {AbortSignal} [signal]
 * @returns {() => void}
 */
export function delegate(root, event, selector, handler, signal) {
  const listener = (ev) => {
    const target = ev.target;
    if (!(target instanceof Element)) {
      return;
    }
    const matched = target.closest(selector);
    if (matched && (!(root instanceof Node) || root.contains(matched))) {
      handler(ev, matched);
    }
  };
  const options = signal ? { signal } : undefined;
  root.addEventListener(event, listener, options);
  return () => root.removeEventListener(event, listener);
}
