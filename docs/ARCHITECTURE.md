# Architecture — DJayJay SoundHub (by netdev)

**DJayJay SoundHub** is a static, single-binary Go (`CGO_ENABLED=0`) dual-deck Web Audio DJ console, lossless/transcoded streaming hub, and FTS5 music catalog engine.

---

## 1. High-Level System Topology

```mermaid
flowchart TB
  Browser["Browser DJ Console (Web Audio + Canvas + Workers)"]
  Control["Control Plane :8888 (internal/api + web.StaticFS)"]
  Stream["Stream Plane :8889 (internal/stream, optional)"]
  Auth["internal/auth + internal/security"]
  Catalog["internal/catalog (modernc.org/sqlite WAL + FTS5)"]
  Scanner["internal/scanner (Pure-Go ID3/MP4/FLAC/OGG/WAV)"]
  Planner["internal/setplanner (Camelot + Energy Arc)"]
  Media["internal/media (Local / SFTP SSH / GCS + LRUCache)"]
  Outputs["internal/outputs (Browser / Sonos UPnP / Cast)"]
  Events["internal/events (SSE Bus <= 2 Hz)"]

  Browser <-->|"HTTP + Range 206 + SSE + PCM Uplink"| Control
  Control --> Auth
  Control --> Catalog
  Control --> Scanner
  Control --> Planner
  Control --> Media
  Control --> Outputs
  Control --> Sources["internal/sources (Audius / Spotify / Subsonic / LAN)"]
  Control --> Events
  Outputs -->|"Tokenized Capability URLs"| Stream
  Stream --> Media
  Stream -->|"HTTP/1.1 Range / Live ICY MP3"| Speakers["LAN Sonos / Cast Receivers"]
```

---

## 2. Package Architecture

| Package | Purpose & Key Mechanisms |
| :--- | :--- |
| `internal/config` | Parses `DJAYJAY_*` environment variables and CLI flags (`--mode`, `--listen`, `--stream-listen`, `--auth-mode`, `--media-source`, `--sftp-*`, `--external-catalog-db`, `--music-dirs`, `--data-dir`, `--subsonic-url`, `--disable-audius`, `--enable-lan-discovery`). Enforces fail-closed startup whenever listening on non-loopback addresses with `AuthMode=none` and `AllowPublicDemo=false`, and disables LAN discovery, SFTP, external catalog sync, and personal OpenSubsonic servers in `cloud` mode. |
| `internal/security` | Enforces air-gapped CSP (`style-src-attr 'none'`, `script-src 'self'`) and `Permissions-Policy: microphone=(self)` on every `:8888` response including errors, strict `Sec-Fetch-Site` + `Origin`/`Host` CSRF validation, bounded per-IP `rate.Limiter`, regex token/JWT redaction, lexical path validation + `os.OpenRoot`, and `net.Dialer.Control` SSRF IP guards. |
| `internal/sources` | Same-origin, SSRF-hardened external & LAN source gateway powering `/api/sources/*`: zero-login Audius trending/search/playlist/stream proxy, Spotify link & playlist metadata auto-matcher (matching Local Library -> OpenSubsonic -> Audius -> opaque HMAC-signed preview tokens), OpenSubsonic/Navidrome client & proxy, and `local`-mode plug-and-play LAN discovery (SSDP UPnP/DLNA MediaServers + mDNS `_subsonic._tcp.local.` + local Navidrome probe). |
| `internal/auth` | Unified `Authenticator` supporting `none` (loopback or read-only public demo), `token`, `google-oauth` (PKCE S256 + 7-day AES-256-GCM cookies via HKDF subkeys + revocation hooks), `iap` (ES256 JWT + 1h/60s JWK cache + admin allowlist), `iap-oauth` (hybrid Cloud IAP JWT + Google OAuth Sign-In + Demo Mode fallback), and `tailscale` (trusted proxy header). |
| `internal/profile` | Multi-tenant user profile store (`SQLiteStore` local default + `FirestoreStore` with Shelfbox-style zero-trust server-only isolation under `djayjay_users/{uid}`, bounded 60s/512-entry cache, `singleflight` coalescing, cloud crates, per-track hot cues, and cross-instance session revocation). |
| `internal/catalog` | Pure-Go `modernc.org/sqlite` WAL store (`tracks`, `tracks_fts` with `unicode61 remove_diacritics 2`, `dj_analysis`, `dj_peaks`, `crates`, `crate_tracks`, `catalog_meta`). Supports read-only immutable external SQLite catalog sync (`ImportExternalCatalog`) alongside canonical `ClassifyFormat` (blocking `.m4p` and MP4 `drms`/`sinf` DRM) and `CamelotCompatibility`. |
| `internal/scanner` | Concurrent pure-Go metadata and cover-art extractor (ID3v1/v2.2/v2.3/v2.4, MP4 atoms, FLAC `STREAMINFO`/`VORBIS_COMMENT`/`PICTURE`, OGG/Opus, WAV/AIFF) with symlink-confinement checks, `(size, mtime)` incremental skips, and content-addressed art caching. |
| `internal/setplanner` | Filters out `drm_m4p` / `unsupported` tracks and optimizes set order using Camelot harmonic distance, half/double-time BPM bridging, and energy-arc curves (`warm_up`, `peak`, `cooldown`, `harmonic`). |
| `internal/media` | `CompositeProvider` routing `local` (`os.OpenRoot`), pure-Go `sftp` (`golang.org/x/crypto/ssh` + fail-closed `known_hosts` verification + POSIX root confinement), and `gcs` (`cloud.google.com/go/storage`) sources through an `O(1)` pinned `LRUCache` (`singleflight` deduplication) and optional `Semaphore(2)` FFmpeg transcoder. |
| `internal/stream` | Optional isolated `:8889` `StreamOnlyHandler` serving strictly token-gated `GET|HEAD /stream/track/{tok}/{id}.{ext}` (`206` Range, `Cache-Control: private, no-store`) and `/stream/live/{tok}.mp3` (`Semaphore(1)` FFmpeg `s16le` -> CBR 192k MP3 ICY relay with `16 KiB` pre-roll and `30s` watchdog), returning `404` on all control-plane routes. |
| `internal/outputs` | Mutually-exclusive `browser | sonos | cast` router using an optimistic transition generation counter outside the mutex so Panic Mute never blocks on slow speaker SOAP/HTTP calls. |
| `internal/events` | Multiplexed SSE bus emitting monotonically numbered `id:` frames with `15s` keepalive pings and `http.NewResponseController(w).SetWriteDeadline(time.Time{})`. |
| `internal/api` | Wires all packages, `internal/sources` (`/api/sources/*` routes), and `web.StaticFS`. Computes boot-time SHA-256 asset hashes (`?v=<hash>`), pre-compresses gzip responses in memory, enforces `http.Server` Slowloris timeouts, and handles graceful `SIGINT`/`SIGTERM` shutdown. |

---

## 3. Frontend Web Audio DSP & UX Architecture

- **Boot-Hashed Embedded Assets:** `web.StaticFS` embeds `web/static` directly into the Go binary. At boot, `internal/api` hashes every file (`sha256[:8]`), rewrites `__ASSET_V__` in `index.html` and `sw.js`, serves versioned assets with `public, max-age=31536000, immutable`, and serves `index.html`/`sw.js` with `no-cache`.
- **Instant Zero-Setup Playability & Beatbox Studio:** First-time visitors immediately access Party Mode (Auto-Cue, Auto-Gain, Auto-Sync, 1-tap Fade), a 6-track procedural Web Audio Demo Crate (`demo-synth.js`, `118–132 BPM`, Camelot `7A–10A`/`8B`), Unified Crate (`/api/sources/*` Audius, Spotify matcher, OpenSubsonic/DLNA + local folders via `local-files.js`), and Beatbox Studio (`beatbox-engine.js` + `mic-capture-processor.js` `AudioWorklet` + IndexedDB 16-pad sampler and 16-step sequencer).
- **Phase-Coherent DSP:** Cascaded Linkwitz-Riley 4th-order (`LR4`) 3-band Kill EQ (`0.00000 dB` flat neutral unity), Honest 4-Band Stem EQ (LR4 + lossless Mid/Side matrix), post-compressor soft-clip `WaveShaperNode` (`-1.5 dBFS` knee to `-0.3 dBFS` ceiling), Auto-Cue first-beat detector, Slip mode, Loop Roll, Quantized Beat Jump, and clock-locked `AudioWorklet` `s16le` PCM uplink.
- **Responsive Multi-Touch Modes:** Beginner-first **Party Mode** (default on mobile phones `< 1024px` with zero-scroll `100dvh` portrait booth, sticky dual-waveform strip, 1-tap fades, thumb-zone Mix Dock, and compact landscape split booth), **Pro Mode** (`>= 1024px` desktop/large tablets with jog wheels, 3-band/Stem EQ, Hot Cues, and Loops), **Beatbox Studio**, Interactive `?` Quick Tour (`quick-tour.js`), strict `pointerId` touch capture, and 3 WCAG 2.2 AA themes (`Atmospheric Glass`, `Midnight OLED`, `Daylight Studio`).
