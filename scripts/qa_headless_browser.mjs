#!/usr/bin/env node
/**
 * Headless Chromium CDP Visual & Functional QA Harness for DJayJay SoundHub.
 * Zero npm dependencies: uses Node 25 built-in WebSocket + fetch + child_process.
 *
 * Usage:
 *   node scripts/qa_headless_browser.mjs \
 *     --url http://127.0.0.1:8888 \
 *     --out /path/to/brain/dir \
 *     --docs-dir /path/to/djayjay-soundhub/docs/screenshots
 */

import { spawn } from 'node:child_process';
import fs from 'node:fs';
import net from 'node:net';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const SCRIPTS_DIR = path.dirname(fileURLToPath(import.meta.url));
const REPO_ROOT = path.resolve(SCRIPTS_DIR, '..');

function parseArgs(argv) {
  const opts = {
    url: process.env.DJAYJAY_URL || 'http://127.0.0.1:8888',
    out: process.env.DJAYJAY_QA_OUT || path.join(os.tmpdir(), 'djayjay-qa-screenshots'),
    docsDir: path.join(REPO_ROOT, 'docs', 'screenshots'),
    chrome: process.env.CHROME_BIN || '/usr/bin/google-chrome',
  };
  for (let i = 0; i < argv.length; i += 1) {
    const arg = argv[i];
    if (arg === '--url' && argv[i + 1]) opts.url = argv[++i];
    else if (arg === '--out' && argv[i + 1]) opts.out = argv[++i];
    else if (arg === '--docs-dir' && argv[i + 1]) opts.docsDir = argv[++i];
    else if (arg === '--chrome' && argv[i + 1]) opts.chrome = argv[++i];
  }
  return opts;
}

function getFreePort() {
  return new Promise((resolve, reject) => {
    const srv = net.createServer();
    srv.unref();
    srv.on('error', reject);
    srv.listen(0, '127.0.0.1', () => {
      const addr = srv.address();
      const port = addr && typeof addr === 'object' ? addr.port : 0;
      srv.close((err) => (err ? reject(err) : resolve(port)));
    });
  });
}

function sleep(ms) {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

async function waitForCdpTarget(port, timeoutMs = 15000) {
  const deadline = Date.now() + timeoutMs;
  while (Date.now() < deadline) {
    try {
      const resp = await fetch(`http://127.0.0.1:${port}/json/list`);
      if (resp.ok) {
        const list = await resp.json();
        const page = list.find((t) => t.type === 'page' && t.url === 'about:blank' && t.webSocketDebuggerUrl)
          || list.find((t) => t.type === 'page' && t.webSocketDebuggerUrl);
        if (page) return page.webSocketDebuggerUrl;
      }
    } catch {
      // retry
    }
    await sleep(150);
  }
  throw new Error(`Timed out waiting for Chrome CDP on port ${port}`);
}

class CDPClient {
  constructor(wsUrl) {
    this.ws = new WebSocket(wsUrl);
    this.nextId = 1;
    this.pending = new Map();
    this.listeners = new Map();
    this.ready = new Promise((resolve, reject) => {
      this.ws.addEventListener('open', resolve, { once: true });
      this.ws.addEventListener('error', (ev) => reject(ev?.error || new Error('CDP WebSocket error')), { once: true });
    });
    this.ws.addEventListener('message', (ev) => {
      let msg;
      try {
        msg = JSON.parse(String(ev.data));
      } catch {
        return;
      }
      if (typeof msg.id === 'number') {
        const entry = this.pending.get(msg.id);
        if (entry) {
          this.pending.delete(msg.id);
          if (msg.error) {
            entry.reject(new Error(`CDP ${entry.method}: ${msg.error.message || JSON.stringify(msg.error)}`));
          } else {
            entry.resolve(msg.result || {});
          }
        }
      } else if (msg.method) {
        const set = this.listeners.get(msg.method);
        if (set) {
          for (const fn of set) fn(msg.params || {});
        }
      }
    });
  }

  on(method, fn) {
    if (!this.listeners.has(method)) this.listeners.set(method, new Set());
    this.listeners.get(method).add(fn);
  }

  send(method, params = {}, timeoutMs = 15000) {
    const id = this.nextId++;
    return new Promise((resolve, reject) => {
      const timer = setTimeout(() => {
        this.pending.delete(id);
        reject(new Error(`CDP ${method} timed out after ${timeoutMs}ms`));
      }, timeoutMs);
      this.pending.set(id, {
        resolve: (v) => { clearTimeout(timer); resolve(v); },
        reject: (e) => { clearTimeout(timer); reject(e); },
        method,
      });
      this.ws.send(JSON.stringify({ id, method, params }));
    });
  }

  async eval(expression) {
    const res = await this.send('Runtime.evaluate', {
      expression,
      awaitPromise: true,
      returnByValue: true,
    });
    if (res.exceptionDetails) {
      const text = res.exceptionDetails.exception?.description || res.exceptionDetails.text || 'Runtime exception';
      throw new Error(`Page eval error: ${text}`);
    }
    return res.result ? res.result.value : undefined;
  }

  async close() {
    try {
      this.ws.close();
    } catch {
      // ignore
    }
  }
}

async function setViewport(cdp, width, height, mobile = false) {
  await cdp.send('Emulation.setDeviceMetricsOverride', {
    width,
    height,
    deviceScaleFactor: mobile ? 2 : 1,
    mobile,
    screenWidth: width,
    screenHeight: height,
  });
  await cdp.send('Emulation.setTouchEmulationEnabled', {
    enabled: mobile,
    maxTouchPoints: mobile ? 5 : 1,
  });
  await sleep(250);
}

async function capturePng(cdp, outPath) {
  const res = await cdp.send('Page.captureScreenshot', { format: 'png', fromSurface: true });
  fs.mkdirSync(path.dirname(outPath), { recursive: true });
  fs.writeFileSync(outPath, Buffer.from(res.data, 'base64'));
}

async function switchTheme(cdp, themeCandidates, label) {
  const result = await cdp.eval(`(() => {
    const candidates = ${JSON.stringify(themeCandidates)};
    // 1. Try <select> theme switcher
    for (const sel of document.querySelectorAll('select')) {
      for (const opt of sel.options) {
        const v = (opt.value || '').toLowerCase();
        const t = (opt.textContent || '').toLowerCase();
        if (candidates.some((c) => v === c || v.includes(c) || t.includes(c))) {
          sel.value = opt.value;
          sel.dispatchEvent(new Event('change', { bubbles: true }));
          return { via: 'select', theme: document.documentElement.dataset.theme || opt.value };
        }
      }
    }
    // 2. Try clickable button / menuitem / radio with data-theme or text match
    for (const btn of document.querySelectorAll('button, [role="menuitemradio"], [role="radio"], [data-theme-pick], [data-theme-value], [data-theme-choice]')) {
      const dv = (btn.getAttribute('data-theme-pick') || btn.getAttribute('data-theme-value') || btn.getAttribute('data-theme-choice') || btn.getAttribute('data-theme') || '').toLowerCase();
      const txt = (btn.textContent || '').toLowerCase();
      const aria = (btn.getAttribute('aria-label') || '').toLowerCase();
      if (candidates.some((c) => dv === c || dv.includes(c) || txt.includes(c) || aria.includes(c))) {
        btn.click();
        return { via: 'button', theme: document.documentElement.dataset.theme || dv };
      }
    }
    return { via: 'missing', theme: document.documentElement.dataset.theme || '' };
  })()`);

  if (!result || result.via === 'missing') {
    throw new Error(`Could not find theme control for ${label} (${themeCandidates.join('/')})`);
  }
  await sleep(250);
  return result.theme;
}

async function loadDemoDecksAndVerifyCanvases(cdp) {
  const loadInfo = await cdp.eval(`(async () => {
    const clickMatching = (patterns) => {
      const btns = Array.from(document.querySelectorAll('button'));
      for (const btn of btns) {
        const text = (btn.textContent || '').trim().toLowerCase();
        const aria = (btn.getAttribute('aria-label') || '').trim().toLowerCase();
        const id = (btn.id || '').toLowerCase();
        const act = (btn.dataset.action || '').toLowerCase();
        const blob = text + ' ' + aria + ' ' + id + ' ' + act;
        if (patterns.every((p) => blob.includes(p))) {
          btn.click();
          return btn.textContent?.trim() || id || aria;
        }
      }
      return null;
    };

    const aClicked = clickMatching(['load-demo-a']) || clickMatching(['load', 'demo', 'mix']);
    await new Promise((r) => setTimeout(r, 450));
    const bClicked = aClicked && String(aClicked).toLowerCase().includes('mix')
      ? 'via-mix'
      : clickMatching(['load-demo-b']);
    await new Promise((r) => setTimeout(r, 600));

    // If neither button matched directly, open Crate and click Load A / Load B on first two demo tracks
    let crateFallback = false;
    if (!aClicked) {
      const crateBtn = clickMatching(['crate']) || clickMatching(['library']);
      if (crateBtn) {
        crateFallback = true;
        await new Promise((r) => setTimeout(r, 400));
        const loadAs = Array.from(document.querySelectorAll('button')).filter((b) => /\\bload\\s*a\\b|\\bdeck\\s*a\\b/i.test((b.textContent || '') + ' ' + (b.getAttribute('aria-label') || '')));
        const loadBs = Array.from(document.querySelectorAll('button')).filter((b) => /\\bload\\s*b\\b|\\bdeck\\s*b\\b/i.test((b.textContent || '') + ' ' + (b.getAttribute('aria-label') || '')));
        if (loadAs[0]) loadAs[0].click();
        await new Promise((r) => setTimeout(r, 350));
        if (loadBs[1] || loadBs[0]) (loadBs[1] || loadBs[0]).click();
        await new Promise((r) => setTimeout(r, 500));
      }
    }

    // Inspect canvases for non-blank rendered pixels
    const canvases = Array.from(document.querySelectorAll('canvas'));
    const canvasStats = canvases.map((c, idx) => {
      const rect = c.getBoundingClientRect();
      let nonZeroPixels = 0;
      let sampleColors = 0;
      try {
        const ctx = c.getContext('2d');
        if (ctx && c.width > 0 && c.height > 0) {
          const data = ctx.getImageData(0, 0, Math.min(c.width, 400), Math.min(c.height, 120)).data;
          const seen = new Set();
          for (let i = 0; i < data.length; i += 16) {
            if (data[i + 3] > 0) {
              nonZeroPixels += 1;
              if (seen.size < 20) seen.add((data[i] << 16) | (data[i + 1] << 8) | data[i + 2]);
            }
          }
          sampleColors = seen.size;
        }
      } catch {
        // ignore tainted/offscreen
      }
      return {
        idx,
        id: c.id || '',
        cls: c.className || '',
        width: c.width,
        height: c.height,
        visible: rect.width > 0 && rect.height > 0,
        nonZeroPixels,
        sampleColors,
      };
    });

    const visibleNonBlankWaveforms = canvasStats.filter(
      (s) => s.visible && s.nonZeroPixels > 10 && s.sampleColors >= 2
    );

    return {
      aClicked,
      bClicked,
      crateFallback,
      totalCanvases: canvases.length,
      visibleNonBlankCount: visibleNonBlankWaveforms.length,
      canvasStats,
    };
  })()`);

  if (!loadInfo.aClicked && !loadInfo.crateFallback) {
    throw new Error('Could not find Load Demo Deck A (or Load Demo Mix) button');
  }
  if (loadInfo.visibleNonBlankCount < 2) {
    throw new Error(
      `Expected >=2 visible non-blank waveform/jog canvases after loading demo tracks, got ${loadInfo.visibleNonBlankCount}: ${JSON.stringify(loadInfo.canvasStats)}`
    );
  }
  return loadInfo;
}

async function checkLayoutMetrics(cdp, label, { requireMobileBooth = false, requireSideBySideDecks = false, requireMixerInViewport = false } = {}) {
  const metrics = await cdp.eval(`(() => {
    const innerWidth = window.innerWidth;
    const innerHeight = window.innerHeight;
    const scrollWidth = document.documentElement.scrollWidth;
    const scrollY = window.scrollY;

    const findVisibleRect = (selectors) => {
      for (const sel of selectors) {
        const el = document.querySelector(sel);
        if (!el) continue;
        const r = el.getBoundingClientRect();
        if (r.width > 0 && r.height > 0) {
          return { selector: sel, top: r.top, bottom: r.bottom, left: r.left, right: r.right, width: r.width, height: r.height };
        }
      }
      return null;
    };

    const waveStrip = findVisibleRect([
      '.waveform-lane',
      '.sticky-wave-strip',
      '.waveform-strip',
      '.dual-waveform-strip',
      '[data-testid="waveform-strip"]',
      '#waveform-strip',
    ]);
    const crossfader = findVisibleRect([
      '.mobile-mix-dock input[type="range"]',
      '.mix-dock input[type="range"]',
      '.bottom-mix-dock input[type="range"]',
      '#mix-dock input[type="range"]',
      '[data-crossfader]',
      '#crossfader',
      '.crossfader-slider',
      '.crossfader',
    ]);
    const mixDock = findVisibleRect([
      '.mobile-mix-dock',
      '.mix-dock',
      '.bottom-mix-dock',
      '#mix-dock',
      '[data-testid="mix-dock"]',
    ]);
    const deckA = findVisibleRect(['.deck-panel.deck-a', '.deck-a']);
    const deckB = findVisibleRect(['.deck-panel.deck-b', '.deck-b']);
    const mixer = findVisibleRect(['.mixer-column']);
    const header = findVisibleRect(['.app-header']);
    const modeSwitch = findVisibleRect(['.header-mode-switch']);
    const headerControls = findVisibleRect(['.header-controls']);
    const checkNoInnerXOverflow = (sel) => {
      const el = document.querySelector(sel);
      if (!el) return null;
      return { sel, scrollWidth: el.scrollWidth, clientWidth: el.clientWidth };
    };
    const panelScrolls = [
      checkNoInnerXOverflow('.deck-a'),
      checkNoInnerXOverflow('.deck-b'),
      checkNoInnerXOverflow('.mixer-column'),
    ].filter(Boolean);

    return {
      innerWidth,
      innerHeight,
      scrollWidth,
      scrollY,
      waveStrip,
      crossfader,
      mixDock,
      deckA,
      deckB,
      mixer,
      header,
      modeSwitch,
      headerControls,
      panelScrolls,
    };
  })()`);

  if (metrics.scrollWidth > metrics.innerWidth) {
    throw new Error(
      `[${label}] Horizontal overflow detected: scrollWidth=${metrics.scrollWidth} > innerWidth=${metrics.innerWidth}`
    );
  }

  if (metrics.header && metrics.modeSwitch && metrics.headerControls) {
    if (metrics.modeSwitch.right > metrics.headerControls.left + 1) {
      throw new Error(
        `[${label}] Header collision: modeSwitch.right=${metrics.modeSwitch.right.toFixed(1)} > headerControls.left=${metrics.headerControls.left.toFixed(1)}`
      );
    }
    if (metrics.modeSwitch.top < metrics.header.top - 2 || metrics.modeSwitch.bottom > metrics.header.bottom + 2) {
      throw new Error(
        `[${label}] Mode switch clips outside header: mode=${JSON.stringify(metrics.modeSwitch)} vs header=${JSON.stringify(metrics.header)}`
      );
    }
  }

  if (requireSideBySideDecks) {
    if (!metrics.deckA || !metrics.deckB) {
      throw new Error(`[${label}] Expected both Deck A and Deck B visible, got deckA=${JSON.stringify(metrics.deckA)} deckB=${JSON.stringify(metrics.deckB)}`);
    }
    if (metrics.deckB.left < metrics.deckA.right - 2 || Math.abs(metrics.deckA.top - metrics.deckB.top) > 20) {
      throw new Error(
        `[${label}] Expected Deck A and Deck B side-by-side on the same row, got deckA=${JSON.stringify(metrics.deckA)} deckB=${JSON.stringify(metrics.deckB)}`
      );
    }
    if (requireMixerInViewport) {
      for (const ps of metrics.panelScrolls) {
        if (ps.scrollWidth > ps.clientWidth + 2) {
          throw new Error(
            `[${label}] Horizontal clipping inside ${ps.sel}: scrollWidth=${ps.scrollWidth} > clientWidth=${ps.clientWidth}`
          );
        }
      }
    }
  }

  if (requireMixerInViewport) {
    if (!metrics.mixer || metrics.mixer.top >= metrics.innerHeight || metrics.mixer.bottom <= 0) {
      throw new Error(`[${label}] Expected mixer column visible inside ${metrics.innerWidth}x${metrics.innerHeight}, got ${JSON.stringify(metrics.mixer)}`);
    }
  }

  if (requireMobileBooth) {
    if (metrics.deckA && metrics.deckB) {
      if (metrics.deckB.top < metrics.deckA.bottom - 1) {
        throw new Error(
          `[${label}] Mobile portrait Deck A/B overlap: deckA.bottom=${metrics.deckA.bottom.toFixed(1)}, deckB.top=${metrics.deckB.top.toFixed(1)}`
        );
      }
      if (metrics.deckA.right > metrics.innerWidth + 1 || metrics.deckB.right > metrics.innerWidth + 1) {
        throw new Error(
          `[${label}] Mobile portrait deck overflows right edge (${metrics.innerWidth}): deckA=${JSON.stringify(metrics.deckA)} deckB=${JSON.stringify(metrics.deckB)}`
        );
      }
    }
    if (!metrics.waveStrip) {
      throw new Error(`[${label}] Sticky dual-waveform strip not found/visible`);
    }
    if (metrics.waveStrip.top < -1 || metrics.waveStrip.bottom > metrics.innerHeight + 1) {
      throw new Error(
        `[${label}] Sticky dual-waveform strip not within viewport without scrolling: ${JSON.stringify(metrics.waveStrip)} vs height=${metrics.innerHeight}`
      );
    }
    if (!metrics.crossfader) {
      throw new Error(`[${label}] Bottom mix dock crossfader not found/visible`);
    }
    if (metrics.crossfader.top < 0 || metrics.crossfader.bottom > metrics.innerHeight + 1) {
      throw new Error(
        `[${label}] Bottom mix dock crossfader not visible inside ${metrics.innerWidth}x${metrics.innerHeight} without scrolling: ${JSON.stringify(metrics.crossfader)}`
      );
    }
  }

  return metrics;
}

async function checkMobileStageTabs(cdp) {
  const tabsChecked = await cdp.eval(`(async () => {
    const tablist = document.querySelector('[role="tablist"]');
    if (!tablist) return [];
    const tabs = Array.from(tablist.querySelectorAll('[role="tab"]'));
    const results = [];
    for (const tab of tabs) {
      const r = tab.getBoundingClientRect();
      if (r.width === 0 || r.height === 0) continue;
      tab.click();
      await new Promise((res) => setTimeout(res, 150));
      results.push({
        label: (tab.textContent || '').trim(),
        selected: tab.getAttribute('aria-selected'),
        overflow: document.documentElement.scrollWidth > window.innerWidth,
        scrollWidth: document.documentElement.scrollWidth,
        innerWidth: window.innerWidth,
      });
    }
    if (tabs[0]) tabs[0].click();
    return results;
  })()`);

  for (const t of tabsChecked) {
    if (t.overflow) {
      throw new Error(`Mobile tab "${t.label}" overflowed: scrollWidth=${t.scrollWidth} > innerWidth=${t.innerWidth}`);
    }
  }
  return tabsChecked;
}

async function main() {
  const opts = parseArgs(process.argv.slice(2));
  if (!fs.existsSync(opts.chrome)) {
    throw new Error(`Chrome binary not found at ${opts.chrome}`);
  }

  fs.mkdirSync(opts.out, { recursive: true });
  fs.mkdirSync(opts.docsDir, { recursive: true });

  const cdpPort = await getFreePort();
  const userDataDir = fs.mkdtempSync(path.join(os.tmpdir(), 'djayjay-chrome-'));

  const chromeArgs = [
    '--headless=new',
    '--no-sandbox',
    '--disable-gpu',
    '--disable-dev-shm-usage',
    '--no-proxy-server',
    '--disable-extensions',
    '--disable-component-extensions-with-background-pages',
    '--disable-background-networking',
    '--disable-sync',
    '--password-store=basic',
    '--autoplay-policy=no-user-gesture-required',
    '--mute-audio',
    `--remote-debugging-port=${cdpPort}`,
    `--user-data-dir=${userDataDir}`,
    'about:blank',
  ];

  const chromeProc = spawn(opts.chrome, chromeArgs, {
    stdio: ['ignore', 'ignore', 'pipe'],
  });

  let chromeStderr = '';
  chromeProc.stderr.on('data', (chunk) => {
    if (chromeStderr.length < 4096) chromeStderr += String(chunk);
  });

  let cdp = null;
  const consoleErrors = [];
  const pageErrors = [];
  const cspViolations = [];
  const failedRequests = [];

  try {
    const wsUrl = await waitForCdpTarget(cdpPort, 15000);
    cdp = new CDPClient(wsUrl);
    await cdp.ready;

    await cdp.send('Page.enable');
    await cdp.send('Runtime.enable');
    await cdp.send('Log.enable');
    await cdp.send('Network.enable');

    // Capture any CSP violation event inside the page before scripts run
    await cdp.send('Page.addScriptToEvaluateOnNewDocument', {
      source: `
        window.__djayjayCspViolations = [];
        document.addEventListener('securitypolicyviolation', (e) => {
          window.__djayjayCspViolations.push({
            violatedDirective: e.violatedDirective,
            effectiveDirective: e.effectiveDirective,
            blockedURI: e.blockedURI,
            sourceFile: e.sourceFile,
            lineNumber: e.lineNumber,
          });
        });
      `,
    });

    cdp.on('Runtime.consoleAPICalled', (params) => {
      if (params.type === 'error') {
        const msg = (params.args || []).map((a) => a.value ?? a.description ?? '').join(' ');
        consoleErrors.push(msg || 'console.error');
      }
    });
    cdp.on('Runtime.exceptionThrown', (params) => {
      const desc = params.exceptionDetails?.exception?.description || params.exceptionDetails?.text || 'Uncaught exception';
      pageErrors.push(desc);
    });
    cdp.on('Log.entryAdded', (params) => {
      const e = params.entry;
      if (e && e.level === 'error') {
        if (String(e.text || '').toLowerCase().includes('content security policy')) {
          cspViolations.push(e.text);
        } else {
          consoleErrors.push(`${e.source}: ${e.text} (${e.url || ''})`);
        }
      }
    });
    cdp.on('Network.responseReceived', (params) => {
      const status = params.response?.status || 0;
      const url = params.response?.url || '';
      if (status >= 400 && !url.includes('favicon.ico')) {
        failedRequests.push(`${status} ${url}`);
      }
    });

    // 1. Desktop Pro (1440x900) - Atmospheric Glass (explicitly select default dark glass)
    await setViewport(cdp, 1440, 900, false);
    await cdp.send('Page.navigate', { url: opts.url });
    await sleep(1000);

    await switchTheme(cdp, ['glass', 'atmospheric-glass'], 'Atmospheric Glass');
    const demoLoad = await loadDemoDecksAndVerifyCanvases(cdp);
    const mDesktopGlass = await checkLayoutMetrics(cdp, '1440x900 glass');
    const desktopProPath = path.join(opts.out, 'desktop-pro.png');
    await capturePng(cdp, desktopProPath);

    // 1b. Desktop Party Mode (1440x900)
    await cdp.eval(`(() => { document.querySelector('[data-mode-pick="party"]')?.click(); })()`);
    await sleep(300);
    const mDesktopParty = await checkLayoutMetrics(cdp, '1440x900 party');
    await capturePng(cdp, path.join(opts.out, 'desktop-party.png'));

    // 1c. Desktop Beatbox Studio (1440x900)
    await cdp.eval(`(async () => {
      document.querySelector('[data-mode-pick="beatbox"]')?.click();
      await new Promise((r) => setTimeout(r, 250));
      const pad = document.querySelector('.beatbox-pad');
      if (pad) pad.dispatchEvent(new PointerEvent('pointerdown', { bubbles: true }));
      const step = document.querySelector('.beatbox-step');
      if (step) step.click();
    })()`);
    await sleep(300);
    const mDesktopBeatbox = await checkLayoutMetrics(cdp, '1440x900 beatbox');
    await capturePng(cdp, path.join(opts.out, 'desktop-beatbox.png'));

    // 1d. Guide Modal & Quick Tour smoke check, then return to Pro for Daylight shot
    await cdp.eval(`(async () => {
      document.getElementById('btn-open-guide')?.click();
      await new Promise((r) => setTimeout(r, 200));
      const tourBtn = Array.from(document.querySelectorAll('#guide-dialog button')).find((b) => (b.textContent || '').includes('Interactive Quick Tour'));
      tourBtn?.click();
      await new Promise((r) => setTimeout(r, 200));
      const closeTourBtn = document.querySelector('#tour-card button[aria-label="Close tour"]');
      closeTourBtn?.click();
      document.querySelector('[data-mode-pick="pro"]')?.click();
    })()`);
    await sleep(300);

    // 2. Desktop Daylight Studio (1440x900)
    await switchTheme(cdp, ['daylight', 'daylight-studio'], 'Daylight Studio');
    const mDesktopDaylight = await checkLayoutMetrics(cdp, '1440x900 daylight');
    const desktopDaylightPath = path.join(opts.out, 'desktop-daylight.png');
    await capturePng(cdp, desktopDaylightPath);

    // 3. Mobile Portrait (390x844) across all 3 themes
    await setViewport(cdp, 390, 844, true);

    await switchTheme(cdp, ['glass', 'atmospheric-glass'], 'Atmospheric Glass');
    const mMobileGlass = await checkLayoutMetrics(cdp, '390x844 glass', { requireMobileBooth: true });
    const mobileTabs = await checkMobileStageTabs(cdp);
    const mobilePortraitPath = path.join(opts.out, 'mobile-portrait.png');
    await capturePng(cdp, mobilePortraitPath);

    // 3b. Mobile Beatbox Studio (390x844)
    await cdp.eval(`(() => { document.querySelector('[data-mode-pick="beatbox"]')?.click(); })()`);
    await sleep(300);
    const mMobileBeatbox = await checkLayoutMetrics(cdp, '390x844 beatbox');
    await capturePng(cdp, path.join(opts.out, 'mobile-beatbox.png'));
    await cdp.eval(`(() => { document.querySelector('[data-mode-pick="party"]')?.click(); })()`);
    await sleep(250);

    // 3c. Mobile Crate Bottom Sheet (390x844)
    await cdp.eval(`(async () => {
      document.getElementById('btn-open-crate')?.click();
      const deadline = Date.now() + 2500;
      while (Date.now() < deadline) {
        if (document.querySelector('#crate-dialog .crate-row')) break;
        await new Promise((r) => setTimeout(r, 150));
      }
    })()`);
    await sleep(250);
    const mMobileCrate = await checkLayoutMetrics(cdp, '390x844 crate');
    await capturePng(cdp, path.join(opts.out, 'mobile-crate.png'));
    await cdp.eval(`(() => { document.getElementById('crate-dialog')?.close(); })()`);
    await sleep(200);

    await switchTheme(cdp, ['oled', 'midnight-oled'], 'Midnight OLED');
    const mMobileOled = await checkLayoutMetrics(cdp, '390x844 oled', { requireMobileBooth: true });
    const mobileOledPath = path.join(opts.out, 'mobile-oled.png');
    await capturePng(cdp, mobileOledPath);

    await switchTheme(cdp, ['daylight', 'daylight-studio'], 'Daylight Studio');
    const mMobileDaylight = await checkLayoutMetrics(cdp, '390x844 daylight', { requireMobileBooth: true });
    await capturePng(cdp, path.join(opts.out, 'mobile-daylight.png'));

    // Reset back to default glass for remaining responsive viewports
    await switchTheme(cdp, ['glass', 'atmospheric-glass'], 'Atmospheric Glass');

    // 4. Mobile Landscape (844x390)
    await setViewport(cdp, 844, 390, true);
    const mLandscape = await checkLayoutMetrics(cdp, '844x390 landscape', { requireSideBySideDecks: true, requireMixerInViewport: true });
    await capturePng(cdp, path.join(opts.out, 'mobile-landscape.png'));

    // 5. Tablet Portrait (768x1024)
    await setViewport(cdp, 768, 1024, true);
    const mTablet = await checkLayoutMetrics(cdp, '768x1024 tablet', { requireSideBySideDecks: true });
    await capturePng(cdp, path.join(opts.out, 'tablet-portrait.png'));

    // Collect in-page CSP violations
    const pageCsp = await cdp.eval('window.__djayjayCspViolations || []');
    for (const v of pageCsp) {
      cspViolations.push(`${v.violatedDirective} blocked=${v.blockedURI} (${v.sourceFile}:${v.lineNumber})`);
    }

    if (consoleErrors.length > 0 || pageErrors.length > 0 || cspViolations.length > 0 || failedRequests.length > 0) {
      throw new Error(
        [
          consoleErrors.length ? `Console errors: ${JSON.stringify(consoleErrors)}` : null,
          pageErrors.length ? `Page errors: ${JSON.stringify(pageErrors)}` : null,
          cspViolations.length ? `CSP violations: ${JSON.stringify(cspViolations)}` : null,
          failedRequests.length ? `HTTP >=400 responses: ${JSON.stringify(failedRequests)}` : null,
        ].filter(Boolean).join('\n')
      );
    }

    // Copy curated screenshots to docs/screenshots/
    const curated = [
      'desktop-pro.png',
      'desktop-party.png',
      'desktop-beatbox.png',
      'mobile-portrait.png',
      'mobile-oled.png',
      'desktop-daylight.png',
    ];
    for (const name of curated) {
      fs.copyFileSync(path.join(opts.out, name), path.join(opts.docsDir, name));
    }

    console.log(
      JSON.stringify(
        {
          status: 'PASS',
          url: opts.url,
          outDir: opts.out,
          docsDir: opts.docsDir,
          demoCanvases: demoLoad.visibleNonBlankCount,
          mobileTabsChecked: mobileTabs.length,
          viewports: {
            desktopGlass: `${mDesktopGlass.scrollWidth}/${mDesktopGlass.innerWidth}`,
            desktopParty: `${mDesktopParty.scrollWidth}/${mDesktopParty.innerWidth}`,
            desktopBeatbox: `${mDesktopBeatbox.scrollWidth}/${mDesktopBeatbox.innerWidth}`,
            desktopDaylight: `${mDesktopDaylight.scrollWidth}/${mDesktopDaylight.innerWidth}`,
            mobileGlass: `${mMobileGlass.scrollWidth}/${mMobileGlass.innerWidth}`,
            mobileBeatbox: `${mMobileBeatbox.scrollWidth}/${mMobileBeatbox.innerWidth}`,
            mobileCrate: `${mMobileCrate.scrollWidth}/${mMobileCrate.innerWidth}`,
            mobileOled: `${mMobileOled.scrollWidth}/${mMobileOled.innerWidth}`,
            mobileDaylight: `${mMobileDaylight.scrollWidth}/${mMobileDaylight.innerWidth}`,
            mobileLandscape: `${mLandscape.scrollWidth}/${mLandscape.innerWidth}`,
            tablet: `${mTablet.scrollWidth}/${mTablet.innerWidth}`,
          },
          consoleErrors: 0,
          pageErrors: 0,
          cspViolations: 0,
        },
        null,
        2
      )
    );
  } finally {
    if (cdp) await cdp.close();
    try {
      chromeProc.kill('SIGKILL');
    } catch {
      // ignore
    }
    try {
      fs.rmSync(userDataDir, { recursive: true, force: true });
    } catch {
      // ignore
    }
  }
}

main().catch((err) => {
  console.error(`qa_headless_browser.mjs FAILED:\n${err?.stack || err}`);
  process.exit(1);
});
