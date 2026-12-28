# DJayJay SoundHub (by netdev)

A static, single-binary **Go (`CGO_ENABLED=0`)** dual-deck Web Audio DJ console, lossless/transcoded streaming hub, and FTS5 music catalog engine — engineered for zero-setup instant browser mixing, mobile-first multi-touch performance, and fail-closed security from localhost to Google Cloud Run.

**License:** [CC BY-NC-SA 4.0](LICENSE.md) · **Author:** Jerome CG Paquay (`@jpaquay`)

---

## Screenshots

| Desktop Party Mode (Atmospheric Glass) | Desktop Pro Console (Atmospheric Glass) |
| :---: | :---: |
| ![Desktop Party Mode](docs/screenshots/desktop-party.png) | ![Desktop Pro Console](docs/screenshots/desktop-pro.png) |

| Desktop Beatbox Studio | Desktop Daylight Studio |
| :---: | :---: |
| ![Desktop Beatbox Studio](docs/screenshots/desktop-beatbox.png) | ![Desktop Daylight Studio](docs/screenshots/desktop-daylight.png) |

| Mobile Portrait Booth (`390x844`, Glass) | Mobile Portrait (`390x844`, Midnight OLED) |
| :---: | :---: |
| ![Mobile Portrait Booth](docs/screenshots/mobile-portrait.png) | ![Mobile Portrait Midnight OLED](docs/screenshots/mobile-oled.png) |

---

## 60-Second Beginner Walkthrough

New to DJing? Start directly in **Party Mode** (default on phones) and click the `?` **Guide** button in the top bar for the interactive step-by-step spotlight tour, or watch the narrated 60-second beginner video at [`docs/tutorials/djayjay-quickstart.mp4`](docs/tutorials/djayjay-quickstart.mp4).

---

## Key Capabilities

- **Single Static Go Binary (`CGO_ENABLED=0`):** Built on Go 1.26+ with embedded `web/static` assets (boot-computed SHA-256 cache-busting manifest and pre-compressed gzip slices) and pure-Go `modernc.org/sqlite` WAL + FTS5 (`unicode61 remove_diacritics 2`) for sub-5 ms catalog search.
- **Instant Zero-Setup Playability & Unified Crate:** Open **Crate** (`Cmd+K`) to mix immediately from:
  - **Server Library (Local / NAS SFTP / GCS):** Auto-selected in local mode when tracks exist, supporting pure-Go SSH/SFTP NAS streaming (`DJAYJAY_SFTP_*`) with strict `known_hosts` verification and read-only external SQLite catalog sync (`DJAYJAY_EXTERNAL_CATALOG_DB`).
  - **Stream (Zero-Login Audius):** Instant full-length trending electronic/DJ tracks and playlists proxied through same-origin Go endpoints.
  - **Spotify Link Auto-Matcher:** Paste any Spotify track, album, or playlist URL/URI to extract metadata and auto-match playable audio across Local Library -> OpenSubsonic -> Audius -> 30s fallback preview.
  - **Personal Media Server & LAN Plug-and-Play:** Connect OpenSubsonic / Navidrome servers, or in `--mode=local` automatically discover Wi-Fi SSDP UPnP/DLNA MediaServers, mDNS `_subsonic._tcp.local.` servers, local Navidrome (`127.0.0.1:4533`), and local `~/Music`.
  - **Demo Synth & Local Browser Files:** 6-track procedural Web Audio **Demo Mix** (`118–132 BPM`) plus zero-upload local audio files/folders (`showDirectoryPicker` + Drag-and-Drop + IndexedDB persistence).
- **Party Mode, Pro Mode (`>= 1024px`) & Beatbox Studio:**
  - **Party Mode:** Beginner-first two-deck booth (default on mobile phones) with Auto-Cue (first-beat transient detector), Auto-Gain loudness trim, Auto-Sync, Tone Filter sweep, and 1-tap `Fade A` / `Fade B` automated transitions.
  - **Pro Mode (Desktop & Large Tablets):** Full jog wheels, phase-coherent Linkwitz-Riley 4th-order (`LR4`) 3-band Kill EQ (`0.00000 dB` neutral unity), Honest 4-Band Stem EQ (LR4 + lossless Mid/Side matrix), 8 Hot Cues, Auto-Loop & momentary Loop Roll, Beat Jump, Key Lock, Slip, Crossfader Fusion (`Smooth | Filter | Echo | Cut`), and Web MIDI Learn.
  - **Beatbox Studio:** Dedicated 8-pad x 2-bank drum/vocal workstation with a 16-step Web Audio lookahead sequencer, zero-`MediaRecorder` `AudioWorklet` hold-to-record mic capture (`mic-capture-processor.js`), live 4-beat sampling from Deck A/B, and Crate track slicing persisted in IndexedDB.
  - **Master Safety & Tactile Hardware Outputs:** Master dynamics compressor + post-compressor soft-clip `WaveShaperNode` ceiling (`-0.3 dBFS`), Screen Wake Lock, and Media Session integration.
- **Mobile-First Multi-Touch Ergonomics:** Zero-scroll `100dvh` portrait Party booth with a sticky dual-waveform beat-phase strip, 1-tap helpers, persistent thumb-zone Mix Dock, compact landscape split booth (`844x390`), `>= 44px` (`>= 48px` coarse) hit targets, strict `pointerId` touch capture, and 3 WCAG 2.2 AA themes (`Atmospheric Glass`, `Midnight OLED`, `Daylight Studio`).
- **Pure-Go Audio Scanner & Harmonic Set Planner:** Concurrent tag & cover-art extractor (ID3v1/v2, MP4, FLAC, OGG/Opus, WAV/AIFF) with `.m4p` / `drms` / `sinf` DRM blocking and Camelot + BPM energy-arc set planning.
- **Hardened Security & Output Isolation:** Fail-closed non-loopback startup guard (`none` loopback/demo, `token`, `google-oauth` PKCE S256 + 7-day AES-256-GCM cookies, Cloud IAP ES256 JWT, hybrid `iap-oauth` with unauthenticated public demo fallback, trusted-proxy Tailscale), optional Shelfbox-style zero-trust **Firestore** or local SQLite user profiles/crates/hot-cues (`internal/profile`), air-gapped CSP (`style-src-attr 'none'`), strict CSRF, `os.OpenRoot` path confinement, SSRF socket guards, and optional `:8889` stream-only port isolation with live `AudioWorklet` PCM-to-MP3 ICY relay for Sonos/Cast speakers.

---

## Quick Start

### 1. Run Locally from Source

```bash
git clone https://github.com/jpaquay/djayjay-soundhub.git
cd djayjay-soundhub
make run-local
```

Open `http://127.0.0.1:8888`. To index a local music library:

```bash
make build
./dist/djayjay --mode=local --listen=127.0.0.1:8888 --music-dirs=/path/to/music --data-dir=./data
```

### 2. Run with Docker Compose

```bash
mkdir -p music
docker compose up --build
```

### 3. Deploy to Cloud Run or Kubernetes

See [`docs/DEPLOY_LOCAL_AND_CLOUD.md`](docs/DEPLOY_LOCAL_AND_CLOUD.md) for `deploy/cloudrun/service.yaml` (`europe-west1`, Secret Manager `sm://`, Google OAuth + GCS) and hardened `k8s/` manifests (`readOnlyRootFilesystem: true`, `USER 65532:65532`).

---

## Documentation

- [`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md) — System topology, Go package contracts, and Web Audio DSP design
- [`docs/DEPLOY_LOCAL_AND_CLOUD.md`](docs/DEPLOY_LOCAL_AND_CLOUD.md) — Local, Docker Compose, Cloud Run, and Kubernetes deployment
- [`docs/REVIEW_ARCH_SEC_PERF.md`](docs/REVIEW_ARCH_SEC_PERF.md) — Architecture, security threat model, and performance baseline
- [`docs/REVIEW_UX_MOBILE_DSP.md`](docs/REVIEW_UX_MOBILE_DSP.md) — Mobile UX, DSP, and WCAG 2.2 AA design blueprint
- [`SECURITY.md`](SECURITY.md) — Security guardrails and vulnerability reporting
- [`CONTRIBUTING.md`](CONTRIBUTING.md) — Development setup, quality gates, and PR checklist

---

## License

Licensed under the **Creative Commons Attribution-NonCommercial-ShareAlike 4.0 International (CC BY-NC-SA 4.0)** license. See [`LICENSE.md`](LICENSE.md) for full terms.
