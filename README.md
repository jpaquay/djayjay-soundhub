# DJayJay SoundHub (by netdev)

A static, single-binary **Go (`CGO_ENABLED=0`)** dual-deck Web Audio DJ console, lossless/transcoded streaming hub, and FTS5 music catalog engine — engineered for zero-setup instant browser mixing, mobile-first multi-touch performance, and fail-closed security from localhost to Google Cloud Run.

**License:** [CC BY-NC-SA 4.0](LICENSE.md) · **Author:** Jerome CG Paquay (`@jpaquay`)

---

## Screenshots

| Desktop Pro Console (Atmospheric Glass) | Desktop Daylight Studio |
| :---: | :---: |
| ![Desktop Pro Console](docs/screenshots/desktop-pro.png) | ![Desktop Daylight Studio](docs/screenshots/desktop-daylight.png) |

| Mobile Portrait Booth (`390x844`, Glass) | Mobile Portrait (`390x844`, Midnight OLED) |
| :---: | :---: |
| ![Mobile Portrait Booth](docs/screenshots/mobile-portrait.png) | ![Mobile Portrait Midnight OLED](docs/screenshots/mobile-oled.png) |

---

## Key Capabilities

- **Single Static Go Binary (`CGO_ENABLED=0`):** Built on Go 1.26+ with embedded `web/static` assets (boot-computed SHA-256 cache-busting manifest and pre-compressed gzip slices) and pure-Go `modernc.org/sqlite` WAL + FTS5 (`unicode61 remove_diacritics 2`) for sub-5 ms catalog search.
- **Instant Zero-Setup Playability:** Ships with a 6-track procedural Web Audio **Demo Synth** crate (`118–132 BPM`, Camelot `7A–10A`/`8B`) plus **Browser Local Folder / Drag-and-Drop** (`showDirectoryPicker` + IndexedDB cue/BPM persistence), so you can mix immediately without configuring a server library.
- **Pro Web Audio DSP Engine:**
  - Phase-coherent Linkwitz-Riley 4th-order (`LR4`) 3-band Kill EQ (`0.00000 dB` flat neutral unity) and Honest 4-Band Stem EQ (LR4 + lossless Mid/Side matrix).
  - Master dynamics compressor + post-compressor soft-clip `WaveShaperNode` safety ceiling (`-0.3 dBFS`) with live gain-reduction metering.
  - Clock-locked dual decks, Slip mode, 8 Hot Cues, Auto-Loop & momentary Loop Roll, Quantized Beat Jump, Key Lock, Crossfader Fusion (`Smooth | Filter | Echo | Cut`), 8-pad Sampler, Web MIDI Learn, Screen Wake Lock, and Media Session integration.
- **Mobile-First Multi-Touch Ergonomics:** Zero-scroll `100dvh` portrait booth with a sticky dual-waveform beat-phase strip, 6-way segmented stage (`Deck A | Mixer | Deck B | Pads | Crate | Auto`), persistent thumb-zone Mix Dock, dedicated landscape split booth, strict `pointerId` multi-touch locking, and 3 WCAG 2.2 AA themes (`Atmospheric Glass`, `Midnight OLED`, `Daylight Studio`).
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
