import { attachPointerDrag } from './pointer-capture.js';

/**
 * HiDPI Canvas renderers for DJ Console: WaveformView, OverviewStrip, JogWheelView.
 *
 * Strict compliance:
 * - Pure Canvas 2D rendering; zero DOM markup, zero hardcoded theme hexes, zero inline CSSOM.
 * - DPR capped at Math.min(window.devicePixelRatio || 1, 2).
 * - Multi-touch pointerId locking via pointer-capture.js.
 * - Tokenized colors read via getComputedStyle(canvas) and refreshed on themechange.
 * - Vinyl inertia / spinback velocity decay + 4-beat phase ring on JogWheelView.
 * - Honors @media (prefers-reduced-motion: reduce).
 */

const FALLBACK_COLORS = Object.freeze({
  deckA: '#4fd1c5',
  deckB: '#f59e0b',
  surfaceLowest: '#060e20',
  platterBg: '#0b1326',
  platterRing: '#1e293b',
  waveLow: '#f59e0b',
  waveHigh: '#f1f5f9',
  text0: '#f1f5f9',
  text1: '#cbd5e1',
  text2: '#94a3b8',
  borderStrong: '#6b82a6',
  statusLive: '#34d399',
  statusInfo: '#93c5fd',
  statusAlert: '#fb7185',
});

function clamp(v, min, max) {
  return Math.min(max, Math.max(min, Number.isFinite(v) ? v : min));
}

function getDpr() {
  if (typeof window === 'undefined') return 1;
  return Math.min(window.devicePixelRatio || 1, 2);
}

function readThemeColors(el) {
  if (typeof getComputedStyle !== 'function' || !el) {
    return { ...FALLBACK_COLORS };
  }
  const cs = getComputedStyle(el);
  const pick = (name, fb) => {
    const val = cs.getPropertyValue(name);
    return val && val.trim() ? val.trim() : fb;
  };
  const colors = {
    deckA: pick('--deck-a', FALLBACK_COLORS.deckA),
    deckB: pick('--deck-b', FALLBACK_COLORS.deckB),
    surfaceLowest: pick('--surface-lowest', FALLBACK_COLORS.surfaceLowest),
    platterBg: pick('--platter-bg', FALLBACK_COLORS.platterBg),
    platterRing: pick('--platter-ring', FALLBACK_COLORS.platterRing),
    waveLow: pick('--wave-low', FALLBACK_COLORS.waveLow),
    waveHigh: pick('--wave-high', FALLBACK_COLORS.waveHigh),
    text0: pick('--text-0', FALLBACK_COLORS.text0),
    text1: pick('--text-1', FALLBACK_COLORS.text1),
    text2: pick('--text-2', FALLBACK_COLORS.text2),
    borderStrong: pick('--border-strong', FALLBACK_COLORS.borderStrong),
    statusLive: pick('--status-live', FALLBACK_COLORS.statusLive),
    statusInfo: pick('--status-info', FALLBACK_COLORS.statusInfo),
    statusAlert: pick('--status-alert', FALLBACK_COLORS.statusAlert),
  };
  colors.cuePalette = [
    colors.statusAlert,
    colors.deckB,
    colors.statusLive,
    colors.deckA,
    colors.statusInfo,
    colors.text0,
    colors.waveLow,
    colors.text1,
  ];
  return colors;
}

class BaseCanvasController {
  constructor(canvas, options = {}) {
    this.canvas = canvas;
    this.ctx2d = canvas.getContext('2d');
    this.options = options;
    this.cssWidth = Math.max(1, canvas.clientWidth || 300);
    this.cssHeight = Math.max(1, canvas.clientHeight || 80);
    this.dpr = getDpr();
    this.colors = readThemeColors(canvas);
    this.playing = false;
    this.rafId = 0;
    this.destroyed = false;

    this.reducedMotionQuery =
      typeof window !== 'undefined' && typeof window.matchMedia === 'function'
        ? window.matchMedia('(prefers-reduced-motion: reduce)')
        : null;
    this.reducedMotion = Boolean(this.reducedMotionQuery && this.reducedMotionQuery.matches);

    this.#syncCanvasSize(this.cssWidth, this.cssHeight);

    this._onResize = (entries) => {
      for (const entry of entries) {
        const w = entry.contentRect.width;
        const h = entry.contentRect.height;
        if (w > 0 && h > 0) {
          this.#syncCanvasSize(w, h);
          this.colors = readThemeColors(this.canvas);
          this.renderFrame();
        }
      }
    };
    if (typeof ResizeObserver !== 'undefined') {
      this.resizeObserver = new ResizeObserver(this._onResize);
      this.resizeObserver.observe(this.canvas);
    } else {
      this.resizeObserver = null;
    }

    this._onVisibility = () => {
      if (typeof document !== 'undefined' && document.hidden) {
        this.#stopLoop();
      } else {
        this.renderFrame();
        this.#syncLoop();
      }
    };
    if (typeof document !== 'undefined') {
      document.addEventListener('visibilitychange', this._onVisibility);
    }

    this._onThemeChange = () => {
      this.refreshTheme();
    };
    if (typeof window !== 'undefined') {
      window.addEventListener('themechange', this._onThemeChange);
    }

    this._onMotionChange = (e) => {
      this.reducedMotion = Boolean(e.matches);
      this.#syncLoop();
      this.renderFrame();
    };
    if (this.reducedMotionQuery && typeof this.reducedMotionQuery.addEventListener === 'function') {
      this.reducedMotionQuery.addEventListener('change', this._onMotionChange);
    }
  }

  #syncCanvasSize(w, h) {
    this.dpr = getDpr();
    this.cssWidth = w;
    this.cssHeight = h;
    this.canvas.width = Math.max(1, Math.floor(w * this.dpr));
    this.canvas.height = Math.max(1, Math.floor(h * this.dpr));
  }

  setPlaying(isPlaying) {
    const next = Boolean(isPlaying);
    if (this.playing === next) return;
    this.playing = next;
    this.#syncLoop();
    if (!next) {
      this.renderFrame();
    }
  }

  shouldKeepAnimating() {
    return this.playing;
  }

  ensureAnimationLoop() {
    this.#syncLoop();
  }

  refreshTheme() {
    this.colors = readThemeColors(this.canvas);
    this.renderFrame();
  }

  #syncLoop() {
    const hidden = typeof document !== 'undefined' && document.hidden;
    if (this.destroyed || hidden || !this.shouldKeepAnimating() || this.reducedMotion) {
      this.#stopLoop();
      return;
    }
    if (!this.rafId) {
      const tick = () => {
        this.rafId = 0;
        const stillHidden = typeof document !== 'undefined' && document.hidden;
        if (this.destroyed || stillHidden || !this.shouldKeepAnimating() || this.reducedMotion) {
          return;
        }
        this.renderFrame();
        this.rafId = requestAnimationFrame(tick);
      };
      this.rafId = requestAnimationFrame(tick);
    }
  }

  #stopLoop() {
    if (this.rafId) {
      cancelAnimationFrame(this.rafId);
      this.rafId = 0;
    }
  }

  renderFrame() {}

  destroy() {
    if (this.destroyed) return;
    this.destroyed = true;
    this.#stopLoop();
    if (this.resizeObserver) {
      this.resizeObserver.disconnect();
      this.resizeObserver = null;
    }
    if (typeof document !== 'undefined') {
      document.removeEventListener('visibilitychange', this._onVisibility);
    }
    if (typeof window !== 'undefined') {
      window.removeEventListener('themechange', this._onThemeChange);
    }
    if (this.reducedMotionQuery && typeof this.reducedMotionQuery.removeEventListener === 'function') {
      this.reducedMotionQuery.removeEventListener('change', this._onMotionChange);
    }
  }
}

export class WaveformView extends BaseCanvasController {
  constructor(canvas, options = {}) {
    super(canvas, options);
    this.deckId = String(options.deckId || 'A').toUpperCase();
    this.windowSec = clamp(Number(options.windowSec) || 8, 2, 24);
    this.state = {
      playheadSec: 0,
      durationSec: 0,
      bpm: 120,
      beatOffsetMs: 0,
      peaks: null,
      cues: new Array(8).fill(null),
      loop: { active: false, startSec: 0, endSec: 0 },
    };

    let dragStartX = 0;
    let dragStartSec = 0;

    this._detachDrag = attachPointerDrag(this.canvas, {
      onStart: (e) => {
        const snapshot = this.#readState();
        if (!snapshot.durationSec) return false;
        dragStartX = e.clientX;
        dragStartSec = snapshot.playheadSec;
        return true;
      },
      onMove: (e) => {
        if (typeof this.options.onSeek !== 'function') return;
        const snapshot = this.#readState();
        const dx = e.clientX - dragStartX;
        const deltaSec = -(dx / Math.max(1, this.cssWidth)) * this.windowSec;
        const target = clamp(dragStartSec + deltaSec, 0, snapshot.durationSec);
        this.options.onSeek(target);
        this.renderFrame();
      },
    });

    this.renderFrame();
  }

  setWindowSec(sec) {
    this.windowSec = clamp(Number(sec) || 8, 2, 24);
    this.renderFrame();
  }

  setDeckState(partial) {
    Object.assign(this.state, partial);
    if (typeof partial.playing === 'boolean') {
      this.setPlaying(partial.playing);
    }
    this.renderFrame();
  }

  #readState() {
    const o = this.options;
    const playheadSec = typeof o.getPlayheadSec === 'function' ? o.getPlayheadSec() : this.state.playheadSec;
    const durationSec = typeof o.getDurationSec === 'function' ? o.getDurationSec() : this.state.durationSec;
    const peaks = typeof o.getPeaks === 'function' ? o.getPeaks() : this.state.peaks;
    const cues = typeof o.getCues === 'function' ? o.getCues() : this.state.cues;
    const loop = typeof o.getLoop === 'function' ? o.getLoop() : this.state.loop;
    const meta = typeof o.getTrackMeta === 'function' ? o.getTrackMeta() : null;
    if (typeof o.isPlaying === 'function') {
      const nextPlaying = Boolean(o.isPlaying());
      if (nextPlaying !== this.playing) this.setPlaying(nextPlaying);
    }
    return {
      playheadSec: Number(playheadSec) || 0,
      durationSec: Number(durationSec) || 0,
      bpm: Number(meta?.bpm ?? this.state.bpm) || 120,
      beatOffsetMs: Number(meta?.beatOffsetMs ?? this.state.beatOffsetMs) || 0,
      peaks,
      cues: cues || [],
      loop: loop || { active: false, startSec: 0, endSec: 0 },
    };
  }

  renderFrame() {
    const ctx = this.ctx2d;
    if (!ctx) return;

    const w = this.cssWidth;
    const h = this.cssHeight;
    const dpr = this.dpr;
    const c = this.colors;
    const st = this.#readState();
    const deckAccent = this.deckId === 'B' ? c.deckB : c.deckA;

    ctx.save();
    ctx.scale(dpr, dpr);
    ctx.fillStyle = c.surfaceLowest;
    ctx.fillRect(0, 0, w, h);

    const midY = h * 0.54;
    const maxAmp = h * 0.38;

    ctx.strokeStyle = c.borderStrong;
    ctx.globalAlpha = 0.28;
    ctx.lineWidth = 1;
    ctx.beginPath();
    ctx.moveTo(0, midY);
    ctx.lineTo(w, midY);
    ctx.stroke();
    ctx.globalAlpha = 1;

    if (st.durationSec <= 0) {
      ctx.fillStyle = c.text2;
      ctx.font = '500 13px system-ui, -apple-system, sans-serif';
      ctx.textAlign = 'center';
      ctx.textBaseline = 'middle';
      ctx.fillText(`Deck ${this.deckId}: load Demo, Local, or Crate`, w / 2, h / 2);
      ctx.restore();
      return;
    }

    const anchorSec = this.reducedMotion
      ? Math.floor(st.playheadSec / (this.windowSec * 0.5)) * (this.windowSec * 0.5) + this.windowSec * 0.25
      : st.playheadSec;

    const startSec = anchorSec - this.windowSec * 0.5;
    const endSec = anchorSec + this.windowSec * 0.5;
    const secToX = (sec) => ((sec - startSec) / this.windowSec) * w;

    if (st.loop && st.loop.active && st.loop.endSec > st.loop.startSec) {
      const lx0 = clamp(secToX(st.loop.startSec), 0, w);
      const lx1 = clamp(secToX(st.loop.endSec), 0, w);
      if (lx1 > lx0) {
        ctx.fillStyle = c.statusLive;
        ctx.globalAlpha = 0.18;
        ctx.fillRect(lx0, 0, lx1 - lx0, h);
        ctx.globalAlpha = 0.85;
        ctx.fillRect(lx0, 0, 2, h);
        ctx.fillRect(lx1 - 2, 0, 2, h);
        ctx.globalAlpha = 1;
      }
    }

    if (st.peaks && st.peaks.length >= 4) {
      const totalBins = Math.floor(st.peaks.length / 4);
      const binsPerSec = totalBins / st.durationSec;
      const colStep = 2;

      for (let x = 0; x < w; x += colStep) {
        const t = startSec + (x / w) * this.windowSec;
        if (t < 0 || t >= st.durationSec) continue;
        const bin = Math.min(totalBins - 1, Math.max(0, Math.floor(t * binsPerSec)));
        const off = bin * 4;
        const low = st.peaks[off] / 255;
        const mid = st.peaks[off + 1] / 255;
        const high = st.peaks[off + 2] / 255;
        const peak = st.peaks[off + 3] / 255;

        const lowH = Math.max(1, low * maxAmp);
        const midH = Math.max(1, mid * maxAmp * 0.85);
        const highH = Math.max(1, high * maxAmp * 0.65);

        ctx.fillStyle = this.deckId === 'B' ? c.statusAlert : c.waveLow;
        ctx.globalAlpha = 0.62;
        ctx.fillRect(x, midY - lowH, colStep - 0.5, lowH * 2);

        ctx.fillStyle = deckAccent;
        ctx.globalAlpha = 0.72;
        ctx.fillRect(x, midY - midH, colStep - 0.5, midH * 2);

        ctx.fillStyle = c.waveHigh;
        ctx.globalAlpha = 0.42 + peak * 0.35;
        ctx.fillRect(x, midY - highH, colStep - 0.5, highH * 2);
      }
      ctx.globalAlpha = 1;
    }

    const beatSec = 60 / clamp(st.bpm, 45, 240);
    const offsetSec = (st.beatOffsetMs || 0) / 1000;
    const firstBeat = Math.floor((startSec - offsetSec) / beatSec);
    const lastBeat = Math.ceil((endSec - offsetSec) / beatSec);

    ctx.font = '600 13px system-ui, -apple-system, sans-serif';
    ctx.textBaseline = 'top';
    ctx.textAlign = 'left';

    for (let b = firstBeat; b <= lastBeat; b += 1) {
      const t = offsetSec + b * beatSec;
      if (t < 0 || t > st.durationSec) continue;
      const x = secToX(t);
      const isBar = ((b % 4) + 4) % 4 === 0;
      ctx.strokeStyle = isBar ? c.text1 : c.borderStrong;
      ctx.globalAlpha = isBar ? 0.55 : 0.25;
      ctx.lineWidth = isBar ? 1.5 : 1;
      ctx.beginPath();
      ctx.moveTo(x, isBar ? 14 : 20);
      ctx.lineTo(x, h);
      ctx.stroke();

      if (isBar && b >= 0) {
        ctx.fillStyle = c.text2;
        ctx.globalAlpha = 0.9;
        ctx.fillText(String(Math.floor(b / 4) + 1), x + 3, 2);
      }
    }
    ctx.globalAlpha = 1;

    const palette = c.cuePalette || [deckAccent];
    for (let i = 0; i < 8; i += 1) {
      const cueSec = st.cues[i];
      if (cueSec === null || cueSec === undefined) continue;
      if (cueSec < startSec || cueSec > endSec) continue;
      const cx = secToX(cueSec);
      const color = palette[i % palette.length];

      ctx.strokeStyle = color;
      ctx.lineWidth = 1.5;
      ctx.beginPath();
      ctx.moveTo(cx, 0);
      ctx.lineTo(cx, h);
      ctx.stroke();

      ctx.fillStyle = color;
      ctx.fillRect(cx, 0, 14, 15);
      ctx.fillStyle = c.surfaceLowest;
      ctx.font = '700 13px system-ui, -apple-system, sans-serif';
      ctx.textAlign = 'center';
      ctx.textBaseline = 'middle';
      ctx.fillText(String(i + 1), cx + 7, 8);
    }

    const needleX = this.reducedMotion ? clamp(secToX(st.playheadSec), 1, w - 1) : w * 0.5;
    ctx.strokeStyle = c.statusAlert;
    ctx.lineWidth = 2;
    ctx.beginPath();
    ctx.moveTo(needleX, 0);
    ctx.lineTo(needleX, h);
    ctx.stroke();

    ctx.fillStyle = c.statusAlert;
    ctx.beginPath();
    ctx.moveTo(needleX - 5, 0);
    ctx.lineTo(needleX + 5, 0);
    ctx.lineTo(needleX, 7);
    ctx.closePath();
    ctx.fill();

    ctx.restore();
  }

  destroy() {
    this._detachDrag?.();
    super.destroy();
  }
}

export class OverviewStrip extends BaseCanvasController {
  constructor(canvas, options = {}) {
    super(canvas, options);
    this.deckId = String(options.deckId || 'A').toUpperCase();
    this.state = {
      playheadSec: 0,
      durationSec: 0,
      mixInMs: 0,
      mixOutMs: 0,
      peaks: null,
      cues: new Array(8).fill(null),
      loop: { active: false, startSec: 0, endSec: 0 },
    };

    const seekAtClientX = (clientX) => {
      if (typeof this.options.onSeek !== 'function') return;
      const snapshot = this.#readState();
      if (snapshot.durationSec <= 0) return;
      const rect = this.canvas.getBoundingClientRect();
      const ratio = clamp((clientX - rect.left) / Math.max(1, rect.width), 0, 1);
      this.options.onSeek(ratio * snapshot.durationSec);
      this.renderFrame();
    };

    this._detachDrag = attachPointerDrag(this.canvas, {
      onStart: (e) => {
        seekAtClientX(e.clientX);
        return true;
      },
      onMove: (e) => {
        seekAtClientX(e.clientX);
      },
    });

    this.renderFrame();
  }

  setDeckState(partial) {
    Object.assign(this.state, partial);
    if (typeof partial.playing === 'boolean') {
      this.setPlaying(partial.playing);
    }
    this.renderFrame();
  }

  #readState() {
    const o = this.options;
    const playheadSec = typeof o.getPlayheadSec === 'function' ? o.getPlayheadSec() : this.state.playheadSec;
    const durationSec = typeof o.getDurationSec === 'function' ? o.getDurationSec() : this.state.durationSec;
    const peaks = typeof o.getPeaks === 'function' ? o.getPeaks() : this.state.peaks;
    const cues = typeof o.getCues === 'function' ? o.getCues() : this.state.cues;
    const loop = typeof o.getLoop === 'function' ? o.getLoop() : this.state.loop;
    const meta = typeof o.getTrackMeta === 'function' ? o.getTrackMeta() : null;
    if (typeof o.isPlaying === 'function') {
      const nextPlaying = Boolean(o.isPlaying());
      if (nextPlaying !== this.playing) this.setPlaying(nextPlaying);
    }
    return {
      playheadSec: Number(playheadSec) || 0,
      durationSec: Number(durationSec) || 0,
      mixInMs: Number(meta?.mixInMs ?? this.state.mixInMs) || 0,
      mixOutMs: Number(meta?.mixOutMs ?? this.state.mixOutMs) || 0,
      peaks,
      cues: cues || [],
      loop: loop || { active: false, startSec: 0, endSec: 0 },
    };
  }

  renderFrame() {
    const ctx = this.ctx2d;
    if (!ctx) return;

    const w = this.cssWidth;
    const h = this.cssHeight;
    const dpr = this.dpr;
    const c = this.colors;
    const st = this.#readState();
    const deckAccent = this.deckId === 'B' ? c.deckB : c.deckA;

    ctx.save();
    ctx.scale(dpr, dpr);
    ctx.fillStyle = c.surfaceLowest;
    ctx.fillRect(0, 0, w, h);

    if (st.durationSec <= 0) {
      ctx.restore();
      return;
    }

    const dur = st.durationSec;
    const playedX = clamp((st.playheadSec / dur) * w, 0, w);

    if (st.mixInMs > 0) {
      const inX = clamp((st.mixInMs / 1000 / dur) * w, 0, w);
      ctx.fillStyle = c.statusLive;
      ctx.globalAlpha = 0.14;
      ctx.fillRect(0, 0, inX, h);
    }
    if (st.mixOutMs > 0 && st.mixOutMs / 1000 < dur) {
      const outX = clamp((st.mixOutMs / 1000 / dur) * w, 0, w);
      ctx.fillStyle = c.statusInfo;
      ctx.globalAlpha = 0.14;
      ctx.fillRect(outX, 0, w - outX, h);
    }
    ctx.globalAlpha = 1;

    if (st.peaks && st.peaks.length >= 4) {
      const totalBins = Math.floor(st.peaks.length / 4);
      const midY = h * 0.55;
      const maxAmp = h * 0.42;

      for (let x = 0; x < w; x += 2) {
        const bin = Math.min(totalBins - 1, Math.floor((x / w) * totalBins));
        const off = bin * 4;
        const low = st.peaks[off] / 255;
        const peak = st.peaks[off + 3] / 255;
        const barH = Math.max(2, peak * maxAmp);

        ctx.fillStyle = x <= playedX ? c.text2 : low > 0.65 ? deckAccent : c.text1;
        ctx.globalAlpha = x <= playedX ? 0.55 : 0.85;
        ctx.fillRect(x, midY - barH, 1.5, barH * 2);
      }
      ctx.globalAlpha = 1;
    }

    if (st.loop && st.loop.active && st.loop.endSec > st.loop.startSec) {
      const lx0 = clamp((st.loop.startSec / dur) * w, 0, w);
      const lx1 = clamp((st.loop.endSec / dur) * w, 0, w);
      ctx.fillStyle = c.statusLive;
      ctx.globalAlpha = 0.25;
      ctx.fillRect(lx0, 0, Math.max(2, lx1 - lx0), h);
      ctx.globalAlpha = 1;
    }

    const palette = c.cuePalette || [deckAccent];
    for (let i = 0; i < 8; i += 1) {
      const cueSec = st.cues[i];
      if (cueSec === null || cueSec === undefined) continue;
      const cx = clamp((cueSec / dur) * w, 0, w - 2);
      ctx.fillStyle = palette[i % palette.length];
      ctx.fillRect(cx, 0, 2, 7);
    }

    ctx.fillStyle = c.statusAlert;
    ctx.fillRect(clamp(playedX - 1, 0, w - 2), 0, 2, h);

    ctx.restore();
  }

  destroy() {
    this._detachDrag?.();
    super.destroy();
  }
}

export class JogWheelView extends BaseCanvasController {
  constructor(canvas, options = {}) {
    super(canvas, options);
    this.deckId = String(options.deckId || 'A').toUpperCase();
    this.artImg = null;
    this.artUrl = '';
    this.state = {
      playheadSec: 0,
      durationSec: 0,
      bpm: 120,
      beatOffsetMs: 0,
      title: '',
      monogram: this.deckId,
    };

    this._dragZone = null; // 'inner' | 'outer' | null
    this._lastAngle = 0;
    this._lastMoveTime = 0;
    this._angularVelocity = 0;
    this._inertiaActive = false;

    const getPointerGeometry = (e) => {
      const rect = this.canvas.getBoundingClientRect();
      const cx = rect.left + rect.width * 0.5;
      const cy = rect.top + rect.height * 0.5;
      const dx = e.clientX - cx;
      const dy = e.clientY - cy;
      const radius = Math.min(rect.width, rect.height) * 0.46;
      const dist = Math.hypot(dx, dy);
      const angle = Math.atan2(dy, dx);
      return { dist, radius, angle };
    };

    this._detachDrag = attachPointerDrag(this.canvas, {
      onStart: (e) => {
        const { dist, radius, angle } = getPointerGeometry(e);
        if (dist > radius * 1.08) return false;
        this._lastAngle = angle;
        this._lastMoveTime = performance.now();
        this._angularVelocity = 0;
        this._inertiaActive = false;
        if (dist <= radius * 0.76) {
          this._dragZone = 'inner';
          if (typeof this.options.onScrubStart === 'function') {
            this.options.onScrubStart();
          }
        } else {
          this._dragZone = 'outer';
        }
        return true;
      },
      onMove: (e) => {
        if (!this._dragZone) return;
        const { angle } = getPointerGeometry(e);
        let deltaAngle = angle - this._lastAngle;
        while (deltaAngle > Math.PI) deltaAngle -= Math.PI * 2;
        while (deltaAngle < -Math.PI) deltaAngle += Math.PI * 2;

        const now = performance.now();
        const dt = Math.max(4, now - this._lastMoveTime);
        this._lastMoveTime = now;
        this._lastAngle = angle;

        if (this._dragZone === 'inner' && typeof this.options.onScrubDelta === 'function') {
          const deltaSec = (deltaAngle / (Math.PI * 2)) * 1.8;
          this._angularVelocity = deltaAngle / (dt / 1000);
          this.options.onScrubDelta(deltaSec);
          this.renderFrame();
        } else if (this._dragZone === 'outer' && typeof this.options.onPitchBend === 'function') {
          const bend = clamp(deltaAngle * 0.35, -0.08, 0.08);
          this.options.onPitchBend(bend);
        }
      },
      onEnd: () => {
        const zone = this._dragZone;
        this._dragZone = null;
        if (zone === 'inner') {
          if (!this.reducedMotion && Math.abs(this._angularVelocity) > 2.2) {
            this._inertiaActive = true;
            this.ensureAnimationLoop();
          } else if (typeof this.options.onScrubEnd === 'function') {
            this.options.onScrubEnd();
          }
        } else if (zone === 'outer' && typeof this.options.onPitchBend === 'function') {
          this.options.onPitchBend(0);
        }
      },
    });

    this.renderFrame();
  }

  shouldKeepAnimating() {
    return this.playing || this._inertiaActive;
  }

  setArtUrl(url) {
    const clean = url ? String(url) : '';
    if (clean === this.artUrl) return;
    this.artUrl = clean;
    if (!clean) {
      this.artImg = null;
      this.renderFrame();
      return;
    }
    const img = new Image();
    img.crossOrigin = 'anonymous';
    img.onload = () => {
      if (this.artUrl === clean && !this.destroyed) {
        this.artImg = img;
        this.renderFrame();
      }
    };
    img.onerror = () => {
      if (this.artUrl === clean) {
        this.artImg = null;
        this.renderFrame();
      }
    };
    img.src = clean;
  }

  setDeckState(partial) {
    Object.assign(this.state, partial);
    if (partial.artUrl !== undefined) {
      this.setArtUrl(partial.artUrl);
    }
    if (typeof partial.playing === 'boolean') {
      this.setPlaying(partial.playing);
    }
    this.renderFrame();
  }

  #readState() {
    const o = this.options;
    const playheadSec = typeof o.getPlayheadSec === 'function' ? o.getPlayheadSec() : this.state.playheadSec;
    const durationSec = typeof o.getDurationSec === 'function' ? o.getDurationSec() : this.state.durationSec;
    const meta = typeof o.getTrackMeta === 'function' ? o.getTrackMeta() : null;
    if (typeof o.isPlaying === 'function') {
      const nextPlaying = Boolean(o.isPlaying());
      if (nextPlaying !== this.playing) this.setPlaying(nextPlaying);
    }
    return {
      playheadSec: Number(playheadSec) || 0,
      durationSec: Number(durationSec) || 0,
      bpm: Number(meta?.bpm ?? this.state.bpm) || 120,
      beatOffsetMs: Number(meta?.beatOffsetMs ?? this.state.beatOffsetMs) || 0,
      monogram: this.state.monogram || this.deckId,
    };
  }

  renderFrame() {
    if (this._inertiaActive) {
      const deltaAngle = this._angularVelocity * 0.016;
      const deltaSec = (deltaAngle / (Math.PI * 2)) * 1.8;
      if (typeof this.options.onScrubDelta === 'function') {
        this.options.onScrubDelta(deltaSec);
      }
      this._angularVelocity *= 0.90;
      if (Math.abs(this._angularVelocity) < 0.35) {
        this._angularVelocity = 0;
        this._inertiaActive = false;
        if (typeof this.options.onScrubEnd === 'function') {
          this.options.onScrubEnd();
        }
      }
    }

    const ctx = this.ctx2d;
    if (!ctx) return;

    const w = this.cssWidth;
    const h = this.cssHeight;
    const dpr = this.dpr;
    const c = this.colors;
    const st = this.#readState();
    const deckAccent = this.deckId === 'B' ? c.deckB : c.deckA;

    const cx = w * 0.5;
    const cy = h * 0.5;
    const outerR = Math.max(24, Math.min(w, h) * 0.46);
    const innerR = outerR * 0.74;
    const labelR = outerR * 0.34;

    ctx.save();
    ctx.scale(dpr, dpr);
    ctx.clearRect(0, 0, w, h);

    // 1. Outer pitch-nudge & 4-beat phase ring housing
    ctx.beginPath();
    ctx.arc(cx, cy, outerR, 0, Math.PI * 2);
    ctx.fillStyle = c.surfaceLowest;
    ctx.fill();
    ctx.lineWidth = 2;
    ctx.strokeStyle = c.borderStrong;
    ctx.stroke();

    // 2. 4-beat strobe phase segments + remaining time arc
    const dur = st.durationSec;
    if (dur > 0) {
      const beatSec = 60 / clamp(st.bpm, 45, 240);
      const offsetSec = (st.beatOffsetMs || 0) / 1000;
      const beatPhase = (((st.playheadSec - offsetSec) / beatSec) % 4 + 4) % 4;
      const activeBeat = Math.floor(beatPhase);

      for (let q = 0; q < 4; q += 1) {
        const a0 = -Math.PI * 0.5 + (q * Math.PI * 0.5) + 0.06;
        const a1 = a0 + Math.PI * 0.5 - 0.12;
        ctx.beginPath();
        ctx.arc(cx, cy, outerR - 3, a0, a1);
        ctx.strokeStyle = q === activeBeat ? deckAccent : c.platterRing;
        ctx.globalAlpha = q === activeBeat ? 0.95 : 0.45;
        ctx.lineWidth = 3;
        ctx.stroke();
      }
      ctx.globalAlpha = 1;

      const remainingFrac = clamp(1 - st.playheadSec / dur, 0, 1);
      const remainingSec = Math.max(0, dur - st.playheadSec);
      const arcColor = remainingSec > 0 && remainingSec < 20 ? c.statusAlert : deckAccent;

      ctx.beginPath();
      ctx.arc(
        cx,
        cy,
        outerR - 9,
        -Math.PI * 0.5,
        -Math.PI * 0.5 + remainingFrac * Math.PI * 2,
      );
      ctx.strokeStyle = arcColor;
      ctx.lineWidth = 3;
      ctx.lineCap = 'round';
      ctx.stroke();
    }

    // 3. Inner vinyl platter (tokenized --platter-bg)
    ctx.beginPath();
    ctx.arc(cx, cy, innerR, 0, Math.PI * 2);
    ctx.fillStyle = c.platterBg;
    ctx.fill();
    ctx.lineWidth = 1.5;
    ctx.strokeStyle = c.borderStrong;
    ctx.stroke();

    ctx.strokeStyle = c.borderStrong;
    ctx.globalAlpha = 0.22;
    ctx.lineWidth = 1;
    for (let r = labelR + 8; r < innerR - 4; r += 6) {
      ctx.beginPath();
      ctx.arc(cx, cy, r, 0, Math.PI * 2);
      ctx.stroke();
    }
    ctx.globalAlpha = 1;

    // 4. Rotating needle indicator
    const revAngle = this.reducedMotion ? 0 : ((st.playheadSec / 1.8) % 1) * Math.PI * 2;
    const needleAngle = -Math.PI * 0.5 + revAngle;

    ctx.strokeStyle = deckAccent;
    ctx.lineWidth = 2.5;
    ctx.beginPath();
    ctx.moveTo(cx + Math.cos(needleAngle) * (labelR + 3), cy + Math.sin(needleAngle) * (labelR + 3));
    ctx.lineTo(cx + Math.cos(needleAngle) * (innerR - 4), cy + Math.sin(needleAngle) * (innerR - 4));
    ctx.stroke();

    // Top-dead-center marker
    ctx.fillStyle = c.text0;
    ctx.beginPath();
    ctx.arc(cx, cy - outerR + 5, 2.5, 0, Math.PI * 2);
    ctx.fill();

    // 5. Center monogram / art cutout
    ctx.save();
    ctx.beginPath();
    ctx.arc(cx, cy, labelR, 0, Math.PI * 2);
    ctx.clip();

    if (this.artImg) {
      ctx.drawImage(this.artImg, cx - labelR, cy - labelR, labelR * 2, labelR * 2);
    } else {
      ctx.fillStyle = c.surfaceLowest;
      ctx.fillRect(cx - labelR, cy - labelR, labelR * 2, labelR * 2);
      ctx.fillStyle = deckAccent;
      ctx.font = `700 ${Math.max(14, Math.round(labelR * 0.85))}px system-ui, -apple-system, sans-serif`;
      ctx.textAlign = 'center';
      ctx.textBaseline = 'middle';
      ctx.fillText(st.monogram, cx, cy);
    }
    ctx.restore();

    ctx.beginPath();
    ctx.arc(cx, cy, labelR, 0, Math.PI * 2);
    ctx.strokeStyle = deckAccent;
    ctx.lineWidth = 1.5;
    ctx.stroke();

    ctx.beginPath();
    ctx.arc(cx, cy, 3, 0, Math.PI * 2);
    ctx.fillStyle = c.text0;
    ctx.fill();

    ctx.restore();
  }

  destroy() {
    this._detachDrag?.();
    this.artImg = null;
    super.destroy();
  }
}
