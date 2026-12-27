#!/usr/bin/env node
/**
 * Zero-dependency read-only live smoke & security header auditor for DJayJay SoundHub.
 *
 * Usage:
 *   node scripts/audit_live_site.mjs --base-url https://djay.netdev.be [--json|--markdown]
 */

import process from 'node:process';
import { pathToFileURL } from 'node:url';

const DEFAULT_TIMEOUT_MS = 10_000;
const DEFAULT_HEALTH_PATH = '/api/capabilities';
const EVIL_ORIGIN = 'https://evil-origin.invalid';

function normalizePath(rawPath) {
  if (!rawPath || typeof rawPath !== 'string') return '/';
  return rawPath.startsWith('/') ? rawPath : `/${rawPath}`;
}

export function parseArgs(argv) {
  const opts = {
    baseUrl: '',
    format: 'text', // 'text' | 'json' | 'markdown'
    healthPath: DEFAULT_HEALTH_PATH,
    timeoutMs: DEFAULT_TIMEOUT_MS,
    help: false,
  };

  for (let i = 0; i < argv.length; i += 1) {
    const arg = argv[i];
    if (arg === '--help' || arg === '-h') {
      opts.help = true;
    } else if (arg === '--base-url') {
      const next = argv[i + 1];
      if (!next || next.startsWith('--')) {
        throw new Error('--base-url requires a URL value');
      }
      opts.baseUrl = next;
      i += 1;
    } else if (arg.startsWith('--base-url=')) {
      opts.baseUrl = arg.slice('--base-url='.length);
    } else if (arg === '--health-path') {
      const next = argv[i + 1];
      if (!next || next.startsWith('--')) {
        throw new Error('--health-path requires a path value');
      }
      opts.healthPath = normalizePath(next);
      i += 1;
    } else if (arg.startsWith('--health-path=')) {
      opts.healthPath = normalizePath(arg.slice('--health-path='.length));
    } else if (arg === '--json') {
      opts.format = 'json';
    } else if (arg === '--markdown') {
      opts.format = 'markdown';
    } else if (arg === '--timeout-ms') {
      const next = argv[i + 1];
      const parsed = Number.parseInt(next ?? '', 10);
      if (!Number.isFinite(parsed) || parsed <= 0) {
        throw new Error('--timeout-ms must be a positive integer');
      }
      opts.timeoutMs = parsed;
      i += 1;
    } else if (arg.startsWith('--timeout-ms=')) {
      const parsed = Number.parseInt(arg.slice('--timeout-ms='.length), 10);
      if (!Number.isFinite(parsed) || parsed <= 0) {
        throw new Error('--timeout-ms must be a positive integer');
      }
      opts.timeoutMs = parsed;
    } else {
      throw new Error(`Unknown argument: ${arg}`);
    }
  }

  if (!opts.help) {
    if (!opts.baseUrl) {
      throw new Error('--base-url is required (e.g. --base-url https://djay.netdev.be)');
    }
    let parsedUrl;
    try {
      parsedUrl = new URL(opts.baseUrl);
    } catch {
      throw new Error(`Invalid --base-url: ${opts.baseUrl}`);
    }
    if (parsedUrl.protocol !== 'http:' && parsedUrl.protocol !== 'https:') {
      throw new Error(`--base-url must use http:// or https:// (got ${parsedUrl.protocol})`);
    }
    opts.baseUrl = parsedUrl.toString().replace(/\/+$/, '');
  }

  return opts;
}

export function parseCSP(rawHeader) {
  const directives = new Map();
  if (!rawHeader || typeof rawHeader !== 'string') {
    return directives;
  }
  for (const part of rawHeader.split(';')) {
    const trimmed = part.trim();
    if (!trimmed) continue;
    const tokens = trimmed.split(/\s+/);
    const name = tokens[0].toLowerCase();
    if (!directives.has(name)) {
      directives.set(name, tokens.slice(1));
    }
  }
  return directives;
}

function getHeader(headers, name) {
  if (!headers) return '';
  if (typeof headers.get === 'function') {
    return (headers.get(name) || '').trim();
  }
  const lower = name.toLowerCase();
  for (const [k, v] of Object.entries(headers)) {
    if (k.toLowerCase() === lower) {
      return String(v ?? '').trim();
    }
  }
  return '';
}

function hasToken(tokens, target) {
  return Array.isArray(tokens) && tokens.some((t) => t.toLowerCase() === target.toLowerCase());
}

export function evaluateSecurityHeaders(headers, isHttps = true) {
  const results = [];

  // 1. Strict-Transport-Security (HSTS with preload when HTTPS)
  const hsts = getHeader(headers, 'strict-transport-security');
  const maxAgeMatch = /max-age=(\d+)/i.exec(hsts);
  const maxAge = maxAgeMatch ? Number.parseInt(maxAgeMatch[1], 10) : 0;
  const hasPreload = /\bpreload\b/i.test(hsts);
  if (!isHttps) {
    results.push({
      id: 'header.hsts',
      name: 'Strict-Transport-Security (HSTS preload)',
      ok: true,
      detail: hsts ? `Present on HTTP (${hsts})` : 'Skipped requirement for non-HTTPS base URL',
    });
  } else if (hsts && maxAge >= 31_536_000 && hasPreload) {
    results.push({
      id: 'header.hsts',
      name: 'Strict-Transport-Security (HSTS preload)',
      ok: true,
      detail: hsts,
    });
  } else {
    results.push({
      id: 'header.hsts',
      name: 'Strict-Transport-Security (HSTS preload)',
      ok: false,
      detail: hsts ? `Missing preload or max-age too low: ${hsts}` : 'Missing Strict-Transport-Security header',
    });
  }

  // 2. X-Content-Type-Options: nosniff
  const xcto = getHeader(headers, 'x-content-type-options');
  results.push({
    id: 'header.x_content_type_options',
    name: 'X-Content-Type-Options',
    ok: xcto.toLowerCase() === 'nosniff',
    detail: xcto || 'Missing X-Content-Type-Options header',
  });

  // 3. X-Frame-Options: DENY
  const xfo = getHeader(headers, 'x-frame-options');
  results.push({
    id: 'header.x_frame_options',
    name: 'X-Frame-Options',
    ok: xfo.toUpperCase() === 'DENY',
    detail: xfo || 'Missing X-Frame-Options header',
  });

  // 4. Cross-Origin-Opener-Policy
  const coop = getHeader(headers, 'cross-origin-opener-policy');
  const coopLower = coop.toLowerCase();
  results.push({
    id: 'header.coop',
    name: 'Cross-Origin-Opener-Policy (COOP)',
    ok: coopLower === 'same-origin-allow-popups' || coopLower === 'same-origin',
    detail: coop || 'Missing Cross-Origin-Opener-Policy header',
  });

  // 5. Cross-Origin-Resource-Policy
  const corp = getHeader(headers, 'cross-origin-resource-policy');
  results.push({
    id: 'header.corp',
    name: 'Cross-Origin-Resource-Policy (CORP)',
    ok: corp.toLowerCase() === 'same-origin',
    detail: corp || 'Missing Cross-Origin-Resource-Policy header',
  });

  // 6. Referrer-Policy
  const rp = getHeader(headers, 'referrer-policy');
  results.push({
    id: 'header.referrer_policy',
    name: 'Referrer-Policy',
    ok: rp.length > 0,
    detail: rp || 'Missing Referrer-Policy header',
  });

  // 7. Permissions-Policy
  const pp = getHeader(headers, 'permissions-policy');
  const ppLower = pp.toLowerCase();
  const hasRestricted =
    ppLower.includes('camera=()') &&
    ppLower.includes('microphone=(self)') &&
    ppLower.includes('geolocation=()');
  results.push({
    id: 'header.permissions_policy',
    name: 'Permissions-Policy',
    ok: hasRestricted,
    detail: pp || 'Missing Permissions-Policy header',
  });

  // 8. Content-Security-Policy (strict)
  const cspRaw = getHeader(headers, 'content-security-policy');
  if (!cspRaw) {
    results.push({
      id: 'header.csp',
      name: 'Content-Security-Policy (Strict)',
      ok: false,
      detail: 'Missing Content-Security-Policy header',
    });
  } else {
    const directives = parseCSP(cspRaw);
    const scriptTokens = directives.get('script-src') ?? directives.get('default-src') ?? [];
    const styleAttrTokens = directives.get('style-src-attr') ?? [];
    const problems = [];

    if (!hasToken(directives.get('default-src'), "'self'")) {
      problems.push("missing default-src 'self'");
    }
    if (!hasToken(scriptTokens, "'self'") || hasToken(scriptTokens, "'unsafe-inline'") || hasToken(scriptTokens, "'unsafe-eval'")) {
      problems.push(`insecure script-src (${scriptTokens.join(' ')})`);
    }
    if (!hasToken(styleAttrTokens, "'none'")) {
      problems.push("missing style-src-attr 'none'");
    }
    if (!hasToken(directives.get('object-src'), "'none'")) {
      problems.push("missing object-src 'none'");
    }
    if (!hasToken(directives.get('frame-ancestors'), "'none'")) {
      problems.push("missing frame-ancestors 'none'");
    }
    if (!hasToken(directives.get('base-uri'), "'self'")) {
      problems.push("missing base-uri 'self'");
    }
    if (!hasToken(directives.get('form-action'), "'self'")) {
      problems.push("missing form-action 'self'");
    }

    results.push({
      id: 'header.csp',
      name: 'Content-Security-Policy (Strict)',
      ok: problems.length === 0,
      detail: problems.length === 0 ? cspRaw : `CSP violations: ${problems.join('; ')}`,
    });
  }

  return results;
}

async function fetchWithTimeout(fetchImpl, url, init, timeoutMs) {
  const controller = new AbortController();
  const timer = setTimeout(() => controller.abort(), timeoutMs);
  try {
    return await fetchImpl(url, { ...init, signal: controller.signal });
  } finally {
    clearTimeout(timer);
  }
}

async function drainBody(res) {
  try {
    if (typeof res.text === 'function') {
      return await res.text();
    }
    if (res.body && typeof res.body.cancel === 'function') {
      await res.body.cancel();
    }
  } catch {
    // ignore
  }
  return '';
}

export async function auditLiveSite(options) {
  const {
    baseUrl,
    healthPath = DEFAULT_HEALTH_PATH,
    timeoutMs = DEFAULT_TIMEOUT_MS,
    fetchImpl = globalThis.fetch,
  } = options;

  const cleanBase = baseUrl.replace(/\/+$/, '');
  const cleanHealthPath = normalizePath(healthPath);
  const parsedBase = new URL(cleanBase);
  const isHttps = parsedBase.protocol === 'https:';
  const checks = [];

  // 1. Health endpoint
  try {
    const res = await fetchWithTimeout(
      fetchImpl,
      `${cleanBase}${cleanHealthPath}`,
      { method: 'GET', redirect: 'manual' },
      timeoutMs,
    );
    const ct = getHeader(res.headers, 'content-type');
    const rawText = await drainBody(res);
    let parsedJson = null;
    try {
      parsedJson = JSON.parse(rawText);
    } catch {
      parsedJson = null;
    }
    const ok = res.status === 200 && ct.toLowerCase().includes('application/json') && parsedJson?.ok === true;
    checks.push({
      id: 'endpoint.healthz',
      name: `GET ${cleanHealthPath} (200 JSON)`,
      ok,
      detail: ok ? `HTTP 200 (mode=${parsedJson.mode ?? ''})` : `HTTP ${res.status}, ct=${ct || '<none>'}, body=${rawText.slice(0, 120)}`,
    });
  } catch (err) {
    checks.push({
      id: 'endpoint.healthz',
      name: `GET ${cleanHealthPath} (200 JSON)`,
      ok: false,
      detail: `Request failed: ${err.message}`,
    });
  }

  // 2. Root "/" security headers
  try {
    const res = await fetchWithTimeout(
      fetchImpl,
      `${cleanBase}/`,
      { method: 'GET', redirect: 'manual', headers: { 'Accept-Encoding': 'gzip' } },
      timeoutMs,
    );
    await drainBody(res);
    if (res.status >= 200 && res.status < 400) {
      checks.push(...evaluateSecurityHeaders(res.headers, isHttps));
    } else {
      checks.push({
        id: 'endpoint.root',
        name: 'GET / (Security Headers)',
        ok: false,
        detail: `Unexpected HTTP ${res.status} on /`,
      });
    }
  } catch (err) {
    checks.push({
      id: 'endpoint.root',
      name: 'GET / (Security Headers)',
      ok: false,
      detail: `Request failed: ${err.message}`,
    });
  }

  // 3. GET /api/capabilities
  try {
    const res = await fetchWithTimeout(
      fetchImpl,
      `${cleanBase}/api/capabilities`,
      { method: 'GET', redirect: 'manual' },
      timeoutMs,
    );
    const ct = getHeader(res.headers, 'content-type');
    const rawText = await drainBody(res);
    let parsedJson = null;
    try {
      parsedJson = JSON.parse(rawText);
    } catch {
      parsedJson = null;
    }
    const ok =
      res.status === 200 &&
      ct.toLowerCase().includes('application/json') &&
      parsedJson?.ok === true &&
      typeof parsedJson?.allow_public_demo === 'boolean' &&
      parsedJson?.security?.csp_strict === true;
    checks.push({
      id: 'endpoint.capabilities',
      name: 'GET /api/capabilities (200 JSON)',
      ok,
      detail: ok
        ? `mode=${parsedJson.mode}, auth_mode=${parsedJson.security?.auth_mode}, allow_public_demo=${parsedJson.allow_public_demo}`
        : `HTTP ${res.status}, body=${rawText.slice(0, 120)}`,
    });
  } catch (err) {
    checks.push({
      id: 'endpoint.capabilities',
      name: 'GET /api/capabilities (200 JSON)',
      ok: false,
      detail: `Request failed: ${err.message}`,
    });
  }

  // 4. GET /auth/me
  let authMode = 'unknown';
  try {
    const res = await fetchWithTimeout(
      fetchImpl,
      `${cleanBase}/auth/me`,
      { method: 'GET', redirect: 'manual' },
      timeoutMs,
    );
    const ct = getHeader(res.headers, 'content-type');
    const cc = getHeader(res.headers, 'cache-control').toLowerCase();
    const rawText = await drainBody(res);
    let parsedJson = null;
    try {
      parsedJson = JSON.parse(rawText);
    } catch {
      parsedJson = null;
    }
    if (parsedJson && typeof parsedJson.mode === 'string') {
      authMode = parsedJson.mode;
    }
    const ok =
      res.status === 200 &&
      ct.toLowerCase().includes('application/json') &&
      cc.includes('no-store') &&
      typeof parsedJson?.authenticated === 'boolean' &&
      typeof parsedJson?.is_admin === 'boolean' &&
      typeof parsedJson?.allow_public_demo === 'boolean';
    checks.push({
      id: 'endpoint.auth_me',
      name: 'GET /auth/me (200 JSON, no-store)',
      ok,
      detail: ok
        ? `mode=${parsedJson.mode}, authenticated=${parsedJson.authenticated}, is_admin=${parsedJson.is_admin}, allow_public_demo=${parsedJson.allow_public_demo}`
        : `HTTP ${res.status}, cc=${cc || '<none>'}, body=${rawText.slice(0, 120)}`,
    });
  } catch (err) {
    checks.push({
      id: 'endpoint.auth_me',
      name: 'GET /auth/me (200 JSON, no-store)',
      ok: false,
      detail: `Request failed: ${err.message}`,
    });
  }

  // 5. GET /.well-known/security.txt (RFC 9116)
  try {
    const res = await fetchWithTimeout(
      fetchImpl,
      `${cleanBase}/.well-known/security.txt`,
      { method: 'GET', redirect: 'manual' },
      timeoutMs,
    );
    const ct = getHeader(res.headers, 'content-type').toLowerCase();
    const body = await drainBody(res);
    const hasFields =
      body.includes('Contact:') &&
      body.includes('Canonical:') &&
      body.includes('Policy:') &&
      body.includes('Expires:');
    const ok = res.status === 200 && ct.includes('text/plain') && hasFields;
    checks.push({
      id: 'endpoint.security_txt',
      name: 'GET /.well-known/security.txt (RFC 9116)',
      ok,
      detail: ok ? `HTTP 200 text/plain (${body.trim().replaceAll('\n', '; ')})` : `HTTP ${res.status}, ct=${ct}`,
    });
  } catch (err) {
    checks.push({
      id: 'endpoint.security_txt',
      name: 'GET /.well-known/security.txt (RFC 9116)',
      ok: false,
      detail: `Request failed: ${err.message}`,
    });
  }

  // 6. Cross-origin POST /api/crates -> 403
  try {
    const res = await fetchWithTimeout(
      fetchImpl,
      `${cleanBase}/api/crates`,
      {
        method: 'POST',
        redirect: 'manual',
        headers: {
          'Content-Type': 'application/json',
          Origin: EVIL_ORIGIN,
          'Sec-Fetch-Site': 'cross-site',
        },
        body: JSON.stringify({ name: 'audit-cross-origin' }),
      },
      timeoutMs,
    );
    await drainBody(res);
    const ok = res.status === 403;
    checks.push({
      id: 'csrf.cross_origin_post',
      name: 'Cross-Origin POST /api/crates (403 CSRF)',
      ok,
      detail: ok ? `Blocked ${EVIL_ORIGIN} with HTTP 403` : `Expected HTTP 403, got HTTP ${res.status}`,
    });
  } catch (err) {
    checks.push({
      id: 'csrf.cross_origin_post',
      name: 'Cross-Origin POST /api/crates (403 CSRF)',
      ok: false,
      detail: `Request failed: ${err.message}`,
    });
  }

  // 7. Unauthenticated same-origin admin route POST /api/library/scan -> 401 (or 403 if auth_mode=none)
  try {
    const res = await fetchWithTimeout(
      fetchImpl,
      `${cleanBase}/api/library/scan`,
      {
        method: 'POST',
        redirect: 'manual',
        headers: {
          'Content-Type': 'application/json',
          Origin: parsedBase.origin,
          'Sec-Fetch-Site': 'same-origin',
        },
        body: JSON.stringify({}),
      },
      timeoutMs,
    );
    await drainBody(res);
    const expected = authMode === 'none' ? 403 : 401;
    const ok = res.status === expected;
    checks.push({
      id: 'auth.unauthenticated_admin_route',
      name: `Unauthenticated POST /api/library/scan (${expected})`,
      ok,
      detail: ok
        ? `Rejected unauthenticated admin route with HTTP ${res.status}`
        : `Expected HTTP ${expected} (auth_mode=${authMode}), got HTTP ${res.status}`,
    });
  } catch (err) {
    checks.push({
      id: 'auth.unauthenticated_admin_route',
      name: 'Unauthenticated POST /api/library/scan (401)',
      ok: false,
      detail: `Request failed: ${err.message}`,
    });
  }

  // 8. Unauthenticated profile route GET /api/profile -> 401 (or 403 if auth_mode=none)
  try {
    const res = await fetchWithTimeout(
      fetchImpl,
      `${cleanBase}/api/profile`,
      { method: 'GET', redirect: 'manual' },
      timeoutMs,
    );
    await drainBody(res);
    const expected = authMode === 'none' ? 403 : 401;
    const ok = res.status === expected;
    checks.push({
      id: 'auth.unauthenticated_profile_route',
      name: `Unauthenticated GET /api/profile (${expected})`,
      ok,
      detail: ok
        ? `Rejected unauthenticated profile read with HTTP ${res.status}`
        : `Expected HTTP ${expected} (auth_mode=${authMode}), got HTTP ${res.status}`,
    });
  } catch (err) {
    checks.push({
      id: 'auth.unauthenticated_profile_route',
      name: 'Unauthenticated GET /api/profile (401)',
      ok: false,
      detail: `Request failed: ${err.message}`,
    });
  }

  const passed = checks.filter((c) => c.ok).length;
  const failed = checks.length - passed;
  return {
    baseUrl: cleanBase,
    healthPath: cleanHealthPath,
    timestamp: new Date().toISOString(),
    ok: failed === 0,
    summary: { total: checks.length, passed, failed },
    checks,
  };
}

export function formatMarkdown(report) {
  const lines = [
    '# DJayJay SoundHub Live Security Audit',
    '',
    `- **Target:** \`${report.baseUrl}\` (health: \`${report.healthPath}\`)`,
    `- **Status:** ${report.ok ? 'PASS' : 'FAIL'} (${report.summary.passed}/${report.summary.total} passed)`,
    `- **Timestamp:** ${report.timestamp}`,
    '',
    '| Check | Status | Detail |',
    '| --- | --- | --- |',
  ];
  for (const c of report.checks) {
    const safeDetail = String(c.detail).replaceAll('|', '\\|').replaceAll('\n', ' ');
    lines.push(`| ${c.name} | ${c.ok ? 'PASS' : 'FAIL'} | ${safeDetail} |`);
  }
  return `${lines.join('\n')}\n`;
}

export function formatText(report) {
  const lines = [
    `DJayJay SoundHub Live Security Audit - ${report.baseUrl} (health=${report.healthPath})`,
    `Status: ${report.ok ? 'PASS' : 'FAIL'} (${report.summary.passed}/${report.summary.total} passed)`,
  ];
  for (const c of report.checks) {
    lines.push(`  [${c.ok ? 'PASS' : 'FAIL'}] ${c.name}: ${c.detail}`);
  }
  return `${lines.join('\n')}\n`;
}

function usage() {
  return [
    'Usage: node scripts/audit_live_site.mjs --base-url <url> [options]',
    '',
    'Options:',
    '  --base-url <url>       Base URL to audit (e.g. https://djay.netdev.be)',
    '  --health-path <path>   Health endpoint path (default: /api/capabilities)',
    '  --json                 Output machine-readable JSON',
    '  --markdown             Output a Markdown summary table',
    '  --timeout-ms <ms>      Per-request timeout in ms (default: 10000)',
    '  -h, --help             Show this help message',
  ].join('\n');
}

async function main() {
  let opts;
  try {
    opts = parseArgs(process.argv.slice(2));
  } catch (err) {
    console.error(`Error: ${err.message}\n\n${usage()}`);
    process.exit(2);
  }

  if (opts.help) {
    console.log(usage());
    process.exit(0);
  }

  const report = await auditLiveSite(opts);
  if (opts.format === 'json') {
    process.stdout.write(`${JSON.stringify(report, null, 2)}\n`);
  } else if (opts.format === 'markdown') {
    process.stdout.write(formatMarkdown(report));
  } else {
    process.stdout.write(formatText(report));
  }
  process.exit(report.ok ? 0 : 1);
}

const isCLI =
  process.argv[1] &&
  import.meta.url === pathToFileURL(process.argv[1]).href;

if (isCLI) {
  main().catch((err) => {
    console.error(`Fatal error: ${err?.stack || err?.message || err}`);
    process.exit(1);
  });
}
