import { clamp, h, scaleClass } from './dom.js';

/**
 * Attach multi-touch-safe single-pointer tracking keyed strictly by ev.pointerId.
 * Secondary fingers touching the same surface are ignored while the primary finger is held,
 * while independent surfaces (Deck A jog, Deck B jog, crossfader, XY pad) run concurrently.
 *
 * @param {Element} el
 * @param {{
 *   onStart?: (ev: PointerEvent) => boolean | void,
 *   onMove?: (ev: PointerEvent) => void,
 *   onEnd?: (ev: PointerEvent, cancelled: boolean) => void,
 *   allowMouseButton?: number,
 * }} handlers
 * @returns {() => void}
 */
export function attachPointerDrag(el, handlers = {}) {
  let activePointerId = null;
  const allowBtn = handlers.allowMouseButton ?? 0;

  const onDown = (ev) => {
    if (activePointerId !== null) return;
    if (ev.pointerType === 'mouse' && ev.button !== allowBtn) return;

    if (typeof handlers.onStart === 'function') {
      const accepted = handlers.onStart(ev);
      if (accepted === false) return;
    }

    activePointerId = ev.pointerId;
    try {
      el.setPointerCapture(ev.pointerId);
    } catch {
      // ignore if synthetic event
    }
  };

  const onMove = (ev) => {
    if (activePointerId === null || ev.pointerId !== activePointerId) return;
    if (typeof handlers.onMove === 'function') {
      handlers.onMove(ev);
    }
  };

  const finish = (ev, cancelled) => {
    if (activePointerId === null || ev.pointerId !== activePointerId) return;
    activePointerId = null;
    try {
      if (el.hasPointerCapture?.(ev.pointerId)) {
        el.releasePointerCapture(ev.pointerId);
      }
    } catch {
      // ignore
    }
    if (typeof handlers.onEnd === 'function') {
      handlers.onEnd(ev, cancelled);
    }
  };

  const onUp = (ev) => finish(ev, false);
  const onCancel = (ev) => finish(ev, true);

  el.addEventListener('pointerdown', onDown);
  el.addEventListener('pointermove', onMove);
  el.addEventListener('pointerup', onUp);
  el.addEventListener('pointercancel', onCancel);

  return () => {
    activePointerId = null;
    el.removeEventListener('pointerdown', onDown);
    el.removeEventListener('pointermove', onMove);
    el.removeEventListener('pointerup', onUp);
    el.removeEventListener('pointercancel', onCancel);
  };
}

/**
 * Attach momentary press/release pad handling (Loop Roll, stutter cues, sampler).
 * Locks onto the triggering pointerId so simultaneous multi-finger performance never drops release.
 *
 * @param {Element} el
 * @param {{
 *   onPress?: (ev: PointerEvent) => void,
 *   onRelease?: (ev: PointerEvent) => void,
 * }} handlers
 * @returns {() => void}
 */
export function attachMomentaryPad(el, handlers = {}) {
  let activePointerId = null;

  const onDown = (ev) => {
    if (activePointerId !== null) return;
    if (ev.pointerType === 'mouse' && ev.button !== 0) return;
    activePointerId = ev.pointerId;
    try {
      el.setPointerCapture(ev.pointerId);
    } catch {
      // ignore
    }
    el.classList.add('is-held');
    if (typeof handlers.onPress === 'function') {
      handlers.onPress(ev);
    }
  };

  const release = (ev) => {
    if (activePointerId === null || ev.pointerId !== activePointerId) return;
    activePointerId = null;
    try {
      if (el.hasPointerCapture?.(ev.pointerId)) {
        el.releasePointerCapture(ev.pointerId);
      }
    } catch {
      // ignore
    }
    el.classList.remove('is-held');
    if (typeof handlers.onRelease === 'function') {
      handlers.onRelease(ev);
    }
  };

  el.addEventListener('pointerdown', onDown);
  el.addEventListener('pointerup', release);
  el.addEventListener('pointercancel', release);

  let activeKey = null;
  const onKeyDown = (ev) => {
    if (activeKey !== null || ev.repeat) return;
    if (ev.key !== ' ' && ev.key !== 'Enter') return;
    ev.preventDefault();
    activeKey = ev.key;
    el.classList.add('is-held');
    el.setAttribute('aria-pressed', 'true');
    if (typeof handlers.onPress === 'function') {
      handlers.onPress(ev);
    }
  };
  const releaseKey = (ev) => {
    if (activeKey === null) return;
    if (ev.type === 'keyup' && ev.key !== activeKey) return;
    activeKey = null;
    el.classList.remove('is-held');
    el.setAttribute('aria-pressed', 'false');
    if (typeof handlers.onRelease === 'function') {
      handlers.onRelease(ev);
    }
  };

  el.setAttribute('aria-pressed', 'false');
  el.addEventListener('keydown', onKeyDown);
  el.addEventListener('keyup', releaseKey);
  el.addEventListener('blur', releaseKey);

  return () => {
    activePointerId = null;
    activeKey = null;
    el.removeEventListener('pointerdown', onDown);
    el.removeEventListener('pointerup', release);
    el.removeEventListener('pointercancel', release);
    el.removeEventListener('keydown', onKeyDown);
    el.removeEventListener('keyup', releaseKey);
    el.removeEventListener('blur', releaseKey);
  };
}

/**
 * Create a touch-safe vertical fader without CSS -90deg rotation (which desyncs touch hitboxes).
 * Uses discrete .scale-0 .. .scale-20 fill classes (zero inline CSSOM writes) paired with a
 * keyboard/screen-reader accessible <input type="range"> underneath.
 *
 * @param {{
 *   min?: number,
 *   max?: number,
 *   step?: number,
 *   value?: number,
 *   label: string,
 *   deckId?: 'A'|'B',
 *   onChange?: (val: number) => void,
 * }} opts
 */
export function createVerticalFader(opts) {
  const min = opts.min ?? 0;
  const max = opts.max ?? 1;
  const step = opts.step ?? 0.01;
  let current = clamp(opts.value ?? max, min, max);

  const fillEl = h('div', {
    class: `v-fader-fill scale-vertical ${scaleClass((current - min) / Math.max(1e-6, max - min))}`,
  });

  const thumbBadge = h('span', { class: 'v-fader-pct tabular' }, `${Math.round(((current - min) / Math.max(1e-6, max - min)) * 100)}%`);

  const initialPct = Math.round(((current - min) / Math.max(1e-6, max - min)) * 100);
  const hiddenRange = h('input', {
    type: 'range',
    class: 'v-fader-sr-range',
    min: String(min),
    max: String(max),
    step: String(step),
    value: String(current),
    'aria-label': opts.label,
    'aria-orientation': 'vertical',
    'aria-valuemin': String(min),
    'aria-valuemax': String(max),
    'aria-valuenow': String(current),
    'aria-valuetext': `${initialPct} percent`,
    onInput: (ev) => {
      setValue(Number(ev.target.value), true);
    },
  });

  const track = h(
    'div',
    {
      class: `v-fader-track${opts.deckId === 'B' ? ' deck-b' : ' deck-a'}`,
    },
    [fillEl, thumbBadge, hiddenRange],
  );

  function setValue(nextVal, notify = false) {
    const snapped = Math.round(clamp(nextVal, min, max) / step) * step;
    current = clamp(Number(snapped.toFixed(4)), min, max);
    const ratio = (current - min) / Math.max(1e-6, max - min);
    const pct = Math.round(ratio * 100);
    fillEl.className = `v-fader-fill scale-vertical ${scaleClass(ratio)}`;
    thumbBadge.textContent = `${pct}%`;
    hiddenRange.setAttribute('aria-valuenow', String(current));
    hiddenRange.setAttribute('aria-valuetext', `${pct} percent`);
    if (document.activeElement !== hiddenRange) {
      hiddenRange.value = String(current);
    }
    if (notify && typeof opts.onChange === 'function') {
      opts.onChange(current);
    }
  }

  const updateFromClientY = (clientY) => {
    const rect = track.getBoundingClientRect();
    const pad = 10;
    const usable = Math.max(1, rect.height - pad * 2);
    const ratio = clamp(1 - (clientY - rect.top - pad) / usable, 0, 1);
    setValue(min + ratio * (max - min), true);
  };

  attachPointerDrag(track, {
    onStart: (ev) => {
      if (ev.target === hiddenRange) return false;
      updateFromClientY(ev.clientY);
      return true;
    },
    onMove: (ev) => {
      updateFromClientY(ev.clientY);
    },
  });

  return {
    el: track,
    input: hiddenRange,
    getValue: () => current,
    setValue: (v) => setValue(v, false),
  };
}
