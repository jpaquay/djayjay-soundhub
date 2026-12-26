# Contributing to DJayJay SoundHub (by netdev)

Thank you for contributing to **DJayJay SoundHub**! All contributions are licensed under **CC BY-NC-SA 4.0** (see [`LICENSE.md`](LICENSE.md)) and attributed appropriately.

---

## Development Prerequisites

- **Go 1.26+** (`CGO_ENABLED=0` static builds; `CGO_ENABLED=1` optional for `-race` testing)
- **Node.js 22+** (for frontend module syntax & DSP crossover verification)
- **Python 3.11+** (for CSP & WCAG 2.2 AA contrast verification)
- Optional: **FFmpeg** (only needed when testing transcoding for WMA/OGG/AIFF or live MP3 relay)
- Optional: **Docker** (for building `cloud` and `full` container images)

---

## Repository Structure

| Path | Responsibility |
| :--- | :--- |
| `cmd/djayjay/` | Single-binary entrypoint, CLI flags, HTTP servers, graceful shutdown |
| `internal/config/` | Environment/flag parsing & fail-closed validation |
| `internal/security/` | CSP, CSRF, rate limiter, token redaction, `os.OpenRoot`, SSRF dialer |
| `internal/auth/` | `none`, `token`, `google-oauth`, `iap`, `tailscale` authenticators |
| `internal/events/` | Multiplexed SSE event bus with `Last-Event-ID` & 15s keepalive |
| `internal/catalog/` | SQLite (`modernc.org/sqlite`) WAL + FTS5 store, analysis, peaks, crates |
| `internal/scanner/` | Pure-Go audio tag & embedded cover-art scanner |
| `internal/setplanner/` | Harmonic Camelot + BPM energy-arc set planner |
| `internal/media/` | Local/GCS media provider, `LRUCache`, `singleflight`, FFmpeg transcode |
| `internal/stream/` | Dual-port stream-only server, SHA-256 token store, live PCM->MP3 relay |
| `internal/outputs/` | Mutually-exclusive output router (`browser`, `sonos`, `cast`) |
| `internal/api/` | HTTP router, static asset manifest/gzip cache, API handlers |
| `web/static/` | Air-gapped ES module UI, Web Audio DSP engine, AudioWorklets & Workers |
| `deploy/cloudrun/` & `k8s/` | Cloud Run (`europe-west1`) & Kubernetes manifests |

---

## Local Quality Gates

Run all checks before opening a pull request:

```bash
make lint
make test
make fuzz
make build-all
```

---

## Pull Request Guidelines

1. **Zero Private Infrastructure or Secrets:** Never commit `.env`, API keys, private hostnames, cluster names, or RFC1918 lab IP addresses.
2. **Pure-Go `CGO_ENABLED=0` Compatibility:** Do not introduce CGO dependencies; all cross-compiled binaries (`linux/amd64`, `linux/arm64`, `darwin/arm64`) must build cleanly with `CGO_ENABLED=0`.
3. **Strict Frontend CSP & A11y:**
   - Zero `innerHTML`, `outerHTML`, `insertAdjacentHTML`, `eval`, `new Function`, inline `<script>`, inline `style=`, or `.style.*` mutations.
   - Zero external CDNs or raw emojis (use monochrome SVGs in `web/static/js/icons.js`).
   - Preserve `>= 4.5:1` WCAG 2.2 AA contrast across all 3 themes (`Atmospheric Glass`, `Midnight OLED`, `Daylight Studio`).
4. **Tests Required:** Add unit tests (and fuzz seeds where parsing untrusted input) for every behavioral change.
