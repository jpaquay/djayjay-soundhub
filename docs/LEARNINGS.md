# DJayJay SoundHub — Engineering Learnings (`docs/LEARNINGS.md`)

This document records durable technical lessons uncovered during real-world LAN deployment, cloud OAuth hardening, OSS hygiene audits, and local audio connect engineering.

## 1. LAN Hardware Output & Streaming Findings

### 1.1 Sonos S1 Requires Exact DIDL-Lite `protocolInfo` MIME Types
- **Symptom:** Sonos S1 speakers stalled or rejected direct track URIs when `BuildDIDLLite` emitted the wildcard `http-get:*:audio/*:*`.
- **Root Cause:** Older UPnP / Sonos S1 firmware validates `<res protocolInfo="http-get:*:<mime>:*">` strictly before issuing the HTTP range `GET` request.
- **Fix:** `internal/outputs/sonos.go` infers exact MIME types from the stream URI path (`audio/mpeg`, `audio/mp4`, `audio/aac`, `audio/flac`, `audio/wav`, `audio/ogg`, `audio/opus`, `audio/aiff`) and uses `audio/mpeg` (`x-rincon-mp3radio://...`) for live relays.

### 1.2 Discovery Bridge vs. Direct Cast v2 TLS Control (`port 8009`)
- **Symptom:** LAN mDNS discovery bridges expose `GET /api/state`, `POST /api/devices/rescan`, and `POST /api/devices/{id}/wake`, not per-device `/play`, `/stop`, or `/volume` REST endpoints.
- **Fix:** Implemented a pure-Go (`CGO_ENABLED=0`) Cast v2 protobuf + TLS client (`internal/outputs/castv2.go`) speaking `CONNECT`, `RECEIVER/LAUNCH` (`CC1AD845`), `MEDIA/LOAD`, `SET_VOLUME`, and foreign-media-aware `STOP` directly to allowlisted RFC1918 Cast targets on port `8009`.
- **Safety:** `Stop(ctx, id, false)` skips opening TCP sockets to idle/asleep TVs when no DJayJay session is active, and inspects `media.contentId` so unrelated household streams are never interrupted unless `force=true`.

### 1.3 Smart Routing (`Auto` vs `Direct` vs `Live Relay`) & Sample-Rate Resilience
- **Symptom:** Defaulting hardware speakers to `Direct Auto-Queue` caused failures whenever DJs loaded **Demo Synth** or **Browser Local Files** (which exist purely client-side and have no server catalog ID).
- **Fix:** `web/static/js/output-popover.js` defaults to **Smart Auto**, which inspects active decks/queue and automatically chooses **Live Relay Automix** when browser-local or Demo Synth tracks are active, and **Direct Auto-Queue** when server catalog tracks are loaded.
- **Hardware Sample Rates:** `internal/stream/relay.go` accepts `16000..96000` Hz `AudioContext` inputs and resamples inputs `> 48000` Hz down to `44100` Hz for `libmp3lame` so studio USB interfaces work seamlessly with Sonos S1 and Chromecast.

### 1.4 LAN Playback Auth Boundary (`DJAYJAY_ALLOW_LAN_PLAYBACK`) & Firewall NodePorts
- **Pattern:** Keep library ingestion (`POST /api/library/scan`) strictly admin-only (`RequireMutation`), while allowing `RequirePlaybackMutation` for hardware playback/volume/relay on trusted RFC1918/Tailnet CIDRs when `DJAYJAY_ALLOW_LAN_PLAYBACK=true` in `local` mode (fail-closed in `cloud` mode, with CSRF same-origin enforcement still active).
- **Network Plumb-Through:** Both control (`8888`) and isolated media (`8889` / advertised stream NodePort) must be reachable by speaker VLANs, and `DJAYJAY_STREAM_PUBLIC_BASE_URL` must reflect the LAN-routable host:port rather than `127.0.0.1`.

## 2. Browser Local Audio Connect & Privacy Invariants

### 2.1 Zero-Upload Local Files + IndexedDB Directory Persistence
- Browser local files (`showDirectoryPicker()`, `<input type="file">`, Drag & Drop) are decoded in-browser via Web Audio API and analyzed in a Web Worker — raw audio bytes never leave the device.
- `FileSystemDirectoryHandle` references are persisted read-only (`{ mode: 'read' }`) in IndexedDB (`dir_handles`), enabling one-click **Reconnect Folder** after reloads alongside pure-JS metadata extraction (`ID3v2`, `FLAC` Vorbis comments, `MP4` `ilst` atoms, and `TKEY`/`INITIALKEY` Camelot normalization).

### 2.2 Output Device Routing (`AudioContext.setSinkId()`) Under Strict Security Headers
- Strict `Permissions-Policy` headers block Web Audio output device switching unless `speaker-selection=(self)` is explicitly permitted alongside `midi=(self)`.
- `internal/security/headers.go` grants `speaker-selection=(self)`, allowing DJs in Chromium/Edge browsers to route Web Audio directly to Bluetooth speakers, headphones, or USB DACs from the Output Router popover without touching OS defaults.

## 3. Cloud Deployment & OSS Leak Hygiene

- **CSRF Loopback Rule:** When `DJAYJAY_PUBLIC_BASE_URL` is `https://djay.netdev.be` or `https://dj.netdev.be`, `CSRFMiddlewareWithBase` enforces HTTPS origins on public hosts while allowing loopback HTTP (`127.0.0.1` / `localhost`) for containerized local smoke tests (`scripts/audit_live_site.mjs`).
- **Hybrid `iap-oauth` + Public Demo Mode (Why Cloud Run Edge `--iap` Blocks Demos):** Enabling Cloud Run edge `--iap` intercepts 100% of HTTP requests at GFE before reaching the container, preventing unauthenticated Demo Mode on the same public URL. Running Cloud Run `--allow-unauthenticated` with `DJAYJAY_AUTH_MODE=iap-oauth` and `DJAYJAY_ALLOW_PUBLIC_DEMO=true` keeps the live booth open for anonymous demo visitors (`401` on `/api/profile*`, zero Firestore access), accepts verified `X-Goog-IAP-JWT-Assertion` assertions when fronted by IAP, and provides air-gapped CSP-compliant Google OAuth 2.0 Sign-In synced to Firestore (`djayjay_users/{uid}`) using Shelfbox's zero-trust server-mediated tenant model (`g_<google_sub>` unified across OAuth and IAP).
- **OSS Test Fixture Rule:** Never place real homelab hostnames or private deployment subnets inside Go tests or docs; use RFC1918 test ranges (`10.10.10.0/24`, `192.168.10.0/24`) and RFC2606 domains (`booth.example`, `evil.example`), enforced by `scripts/check_csp_a11y.py`.

## 4. Mobile Layout, Air-Gapped Beatbox Capture & Source Proxying

- **CSS Specificity Trap (`[data-density="party"] .console-grid`) & Geometric QA Assertions:** A `0,2,0` attribute selector in `console.css` silently overrode `0,1,0` `.console-grid` rules in `mobile.css` and `@media (pointer: coarse)` inflated `.mode-tab-btn` height inside a clamped `max-height` header. Adding programmatic bounding-box overlap, header-collision, and panel `scrollWidth <= clientWidth` checks to `scripts/qa_headless_browser.mjs` catches layout collisions that viewport `scrollWidth` checks alone miss.
- **Zero-`MediaRecorder` Microphone Capture Under Air-Gapped CSP:** Beatbox vocal sampling avoids `MediaRecorder` entirely by loading `web/static/js/worklets/mic-capture-processor.js` (`AudioWorkletProcessor` with `getUserMedia` noise/echo/AGC disabled when desired and `Permissions-Policy: microphone=(self)` on `:8888`) and normalizing PCM Float32 rings in IndexedDB.
- **Same-Origin SSRF-Hardened Source Proxies & Cloud-Mode Isolation:** `/api/sources/*` keeps third-party streaming (Audius), Spotify page/oEmbed matching, OpenSubsonic credentials, and `30s` fallback preview URLs opaque behind HMAC-signed server tokens (`SSRF` socket dial checks + `1 MiB` metadata body caps), while `DJAYJAY_MODE=cloud` forces SSDP/mDNS LAN discovery (`EnableLANDiscovery`), SSH/SFTP NAS mounting (`DJAYJAY_SFTP_*`), external catalog DB sync (`DJAYJAY_EXTERNAL_CATALOG_DB`), and OpenSubsonic endpoints fail-closed off.
- **Read-Only External SQLite Catalog & Pure-Go SSH Media Convergence:** Opening legacy external music catalogs with `mode=ro&immutable=1` avoids `-wal`/`-shm` creation failures on read-only container mounts and imports directly into the writable FTS5 store on startup without blocking `/healthz`, while pooling `golang.org/x/crypto/ssh` sessions with `knownhosts` strict verification and POSIX path confinement delivers zero-CGO NAS streaming without staging private keys in `/tmp`.
