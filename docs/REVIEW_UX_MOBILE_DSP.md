# DJayJay SoundHub — Mobile UX, DJ Musicality, DSP & Accessibility Review

**Reviewer:** Wave 1 UX, Musicality, DSP & A11y Audit (`@review-ux-dsp`)
**Baseline Audited:** `myshippedpy/music-studio` (`DESIGN.md`, `index.html`, `css/*.css`, `js/*.js`, `js/workers/*.js`, `js/worklets/*.js`)
**Target Repository:** `djayjay-soundhub` (by netdev)

---

## 1. Detailed UX, Mobile, DSP & Accessibility Audit (Baseline `music-studio`)

### 1.1 Viewport & Ergonomic Breakdown

| Viewport | Current Behavior (`music-studio`) | Concrete Weaknesses & Friction |
| :--- | :--- | :--- |
| **Mobile Portrait (`390x844`, `360x800`)** | `state.js:15-21` detects `window.innerWidth <= 1024 \|\| pointer: coarse` and forces `density: 'party'`. `console.css:768-770` collapses `.console-grid` to `1fr`. | 1. **Forced feature loss:** `party` mode (`dj-console.js:1221-1315`) hides jog wheels, 3-band EQ, 4-band Stem EQ, bipolar filter, FX XY pad, hot cues, and beat loops—leaving touch users unable to mix EQ/basslines without manually switching back to `Pro`.<br>2. **Crossfader & waveforms pushed off-screen:** In `Pro` mode at `390x844`, stacking `waveform-lane` -> `Deck A` -> `Mixer` -> `Deck B` creates a `~2,500 px` scroll column. Dual waveforms scroll away as soon as the user reaches the mixer (~`1,100 px` down), making beatmatching + crossfading impossible without constant scrolling.<br>3. **No persistent thumb-zone Mix Dock:** `#mini-transport` (`main.js:647-684`) is explicitly hidden on `activeTab === 'console'`, leaving zero pinned Play/Sync/Crossfader/Cue dock in the bottom thumb arc.<br>4. **2-column pad bloat & rotated faders:** `.pad-toolbar` drops to `repeat(2, minmax(0, 1fr))` at `<=768px` (`console.css:825-837`), expanding 8 cues + 8 loops into 8 vertical rows. Vertical channel faders use `transform: rotate(-90deg)` (`console.css:541-553`), whose touch hit-box frequently desyncs on mobile WebKit/Chromium.<br>5. **Header & toolbar crowding:** `.console-toolbar` wraps/scrolls horizontally (`console.css:772-805`) with hardcoded room-routing buttons consuming prime above-the-fold height. |
| **Mobile Landscape (`844x390`)** | No `@media (orientation: landscape) and (max-height: 540px)` rule exists in `console.css` or `library.css`. | With `--header-h: 56px`, `.console-toolbar` (`~96px`), and `.waveform-lane` (`~220px` for 2 zoomed + 2 overview canvases + headers), **all `390px` of vertical height are consumed before Deck A's transport buttons even appear**. |
| **Tablet (`768x1024`)** | `<=1024px` triggers `party` mode (`state.js:18`), hides `.quick-outputs` and `.kbd-hint` (`library.css:786-794`), and collapses `.console-grid` to `1fr`. | A `768x1024` portrait tablet can comfortably render a sticky dual-waveform header, compact split deck/mixer workspace, and persistent bottom dock—yet currently receives a single-column stacked phone layout. |
| **Desktop (`1440x900`)** | `1fr 264px 1fr` 3-column grid (`console.css:101`) with `waveform-lane` above. | 1. **Cramped mixer column (`264px`):** `.mixer-eq-grid` puts Deck A and B EQ channels side-by-side (`113px` each after padding/gap), leaving short horizontal range sliders for High/Mid/Low/Filter.<br>2. **Vertical fold pressure:** Header (`56px`) + toolbar (`54px`) + waveform lane (`~235px`) consume `~345px` before decks start, pushing Hot Cues, Beat Loops, and FX XY Pads below `900px`. |

### 1.2 Interaction, Multi-Touch, Theme & Onboarding Gaps

1. **Single-Pointer State (No Multi-Touch `pointerId` Tracking):**
   - `dj-console.js:559-579` (FX XY pad) uses a single boolean `xyDragging` without verifying `ev.pointerId === activePointerId`. Touching with a second finger or lifting one finger corrupts or prematurely ends the drag.
   - `viz-canvas.js:206-243` (`WaveformView`), `viz-canvas.js:440-470` (`OverviewStrip`), and `viz-canvas.js:615-670` (`JogWheelView`) similarly track `_dragging`, `_seeking`, and `_dragZone` as scalars without `activePointerId`. On touchscreens, simultaneous two-hand performance (e.g., holding Deck A jog wheel while fading Crossfader or tapping Deck B Hot Cue) requires strict per-control `pointerId` binding.
2. **Single Dark Theme Only:**
   - `tokens.css:1-44` and `index.html:6` (`<meta name="color-scheme" content="dark">`) provide only `Atmospheric Glass` (`#0b1326`). There is no true `#000000` **Midnight OLED** mode for dark DJ booths/battery conservation and no **Daylight Studio** high-contrast light mode for outdoor/sunlit sessions.
   - `dj-console.js:145-167` (`drawXyPad`) hardcodes `'rgba(148, 163, 184, 0.35)'` and `'#4fd1c5'`, and `viz-canvas.js:341-354` hardcodes `#fb7185` / `#f59e0b` for waveform bands and `#0b1326` for the vinyl platter (`viz-canvas.js:814`), bypassing CSS tokens and breaking light-mode contrast.
3. **Zero Instant First-Time Playability:**
   - New users without a populated NAS catalog or external bridge see empty decks (`No track loaded`), an unreachable weather pill, and empty `api/crate/search` results (`crate-dialog.js`).
   - There is no procedural Web Audio demo crate and no browser-native local folder / drag-and-drop loader (`showDirectoryPicker` / `<input type="file" multiple>`).
4. **Personal/Private UI Coupling:**
   - `index.html:23-29`, `dj-console.js:1388-1408`, `main.js:25-33`, and `output-popover.js:559-592` bake personal weather widgets, private room preset buttons, personal triage/scrobble tabs, and external personal URLs directly into primary navigation.

---

### 1.3 Web Audio DSP, Musicality & Canvas Audit

#### Mathematically Sound Core (Port Verbatim & Preserve)

| Module | What Works Well (Verified) |
| :--- | :--- |
| **`dsp-stem-eq.js` (LR4 3-Band Kill EQ)** | Cascaded RBJ biquads (`Q = Math.SQRT1_2`) at `250 Hz` and `2500 Hz` with a `250 Hz` 2nd-order allpass phase compensator on the `2.5 kHz` highpass branch (`lr4CrossoverCoeffs`, lines 84–129 & 158–193). Verified flat neutral unity (`max \|dev\| = 0.00000 dB < 0.2 dB`) across `20 Hz–18 kHz` at both `44.1 kHz` and `48 kHz`. |
| **`dsp-stem-eq.js` (Honest 4-Band Stem EQ)** | Complementary LR4 crossover (`200 Hz` / `3500 Hz` + `3500 Hz` allpass on Bass) + lossless Mid/Side matrix (`0.5*(L+R)` Vocals, `0.5*(L-R)`/`0.5*(R-L)` Harmonics) + optional `>1.0` `140 Hz` bandpass drum punch (lines 195–275). Zero hallucinated artifacts, exact neutral unity. |
| **`audio-engine.js` (Clock-Locked Playhead)** | Uses `ctx.getOutputTimestamp().contextTime` (fallback `ctx.currentTime`, lines 353–376) with rate re-anchoring on tempo/pitch-bend changes (lines 822–843), eliminating JS timer drift. |
| **`worklets/pcm-uplink-processor.js`** | Pre-allocated 80ms (`<= 4800` frames / `<= 19.2 KiB`) clamped Int16 s16le interleaved PCM transfer with zero-heap-churn buffer swap and drop-on-backpressure (`relayInFlight`, `audio-engine.js:1218`). |
| **`workers/audio-analyzer.js`** | Single `O(N)` pass for 3-band RGB peaks, 25ms RMS-smoothed onset flux autocorrelation (`60–185 BPM` + ~122 BPM prior + parabolic interpolation + beat-phase comb search), Goertzel chroma + Krumhansl-Schmuckler Camelot wheel (`1A..12B`), and BS.1770-style 400ms gated LUFS + headroom-capped ReplayGain (`-14 LUFS`, `-1.0 dBFS` ceiling). |
| **`sampler.js`** | Clean 8-pad synthesized Web Audio percussion/FX/chord one-shots (`kick`, `clap`, `hihat`, `riser`, `sub`, `rim`, `snare`, `stab`) with deterministic `onended` node disconnection. |

#### Concrete DSP Bugs & Musicality Gaps to Upgrade

1. **Crossfader Fusion State Leak (`audio-engine.js:999-1011`):**
   - When `crossfaderMode` is `'filter'` or `'echo'`, `#applyCrossfaderToAudio()` directly calls `deck.dsp.setFilter(...)` and `deck.dsp.setFX(...)`. Switching back to `'smooth'` or `'cut'` **never restores** the user's `deck.filterPos` or `deck.fxWet`, leaving an active filter sweep or echo tail stuck on the outgoing deck.
2. **Master Limiter Transient Overshoot (`audio-engine.js:272-278`):**
   - `DynamicsCompressorNode` (`attack: 0.001`, `ratio: 20`, `threshold: -1.0`) is not a zero-overshoot brickwall limiter; summed transients from Deck A + Deck B + Sampler can clip `0 dBFS` during the attack window.
   - **Upgrade:** Insert a post-compressor **soft-clip safety `WaveShaperNode`** (linear below `-1.5 dBFS` / `~0.841`, smooth `tanh` saturation ceiling at `-0.3 dBFS` / `~0.966`) plus expose `limiter.reduction` (gain reduction dB) to the Master meter UI.
3. **Inconsistent Key Lock (`preservesPitch`) Between Buffer & Element Modes (`audio-engine.js:500` vs `666`, `state.js:41`):**
   - `state.js:41` defines `keyLock: false`, `audio-engine.js:500-502` enables `preservesPitch = true` on `<audio>` (`element` mode), while `AudioBufferSourceNode` (`buffer` mode) shifts pitch linearly with `playbackRate`.
   - **Upgrade:** Wire explicit `setKeyLock(deckId, enabled)` into `AudioEngine` (controlling `preservesPitch` in element mode and a lightweight grain/WSOLA `AudioWorklet` or honest `Pitch-linked` vs `Key-locked` readout in buffer mode).
4. **Auto-Gain LUFS Target & Visual Feedback (`audio-engine.js:933-945`):**
   - `autoGainEnabled` defaults to `true` targeting `-14 LUFS`, but displays no applied trim offset (`+2.4 dB` / `-4.1 dB`) and offers no target switch (`-14 LUFS` Streaming/Club vs `-9 LUFS` Party).
5. **Missing Slip Mode, Loop Roll & Quantized Beat Jump:**
   - No ghost timeline (`slipActive`, `slipStartAudioTime`, `slipOffsetSec`) exists in `audio-engine.js`.
   - `dj-console.js:402-422` only has fixed 1-beat `Beat -` / `Beat +`. Need **Quantize** toggle (snapping cue jumps & loops to beatgrid), **Beat Jump selector** (`1/2, 1, 4, 8, 16` beats), and **Loop Roll** (momentary `pointerdown` -> loop + Slip -> `pointerup` -> exit loop at elapsed ghost playhead).
6. **Jog Wheel Physics & Beat-Phase Ring (`viz-canvas.js:559-885`):**
   - Vinyl scrub stops dead on `pointerup` (zero rotational inertia/spinback). Add angular velocity tracking (`rad/s`) + exponential decay (`0.90` per frame) for natural backspins and release glide.
   - Add an outer **4-beat phase ring / strobe arc** (`beatPhase = ((playheadSec - beatOffsetSec) / beatSec) % 4`) so visual beat-alignment is readable at a glance.
7. **Waveform Zoom & Phase Alignment (`viz-canvas.js:189-396`):**
   - Fixed `windowSec = 8`. Add `4s / 8s / 16s` zoom toggle and a synchronized **Beat-Phase Delta Strip** between Deck A and Deck B waveforms.
8. **Camelot Harmonic Highlighting in Crate (`crate-dialog.js:244`):**
   - `camelotRelation()` exists in `crate-dialog.js` and `dj-console.js` (duplicated—extract into a shared `camelot.js` helper!), but Crate lacks a one-tap **"Harmonic Match"** filter/sort chip (`=`, `±1`, `REL` + `±6%` BPM) and Explorer lacks harmonic compatibility badges.
9. **BPM Range Mismatch:**
   - `audio-engine.js:420` clamps manual BPM to `45..240`, while `audio-analyzer.js:230` clamps detected BPM to `60..185` (meaning fast DnB `174` works, but slow dub `58` or gabber `190` gets octave-folded). Align analyzer range to `55..195` or expose `/2` and `x2` octave chips prominently.

---

## 2. Concrete Redesign Blueprint for OSS DJayJay SoundHub (by netdev)

### 2.1 Zero-Scroll Mobile Portrait Booth (`<=768px`)

Replace the `~2,500 px` vertical scroll stack on phones with a **3-zone `100dvh` locked viewport** (`overflow: hidden` on `.booth-mobile-shell`, internal scroll strictly inside the active stage tab only when needed):

```text
+-------------------------------------------------------+
| Header (48px): DJayJay | Theme | Outputs | Crate | !  |
+-------------------------------------------------------+
| Sticky Top Dual-Waveform Beat-Phase Strip (~128px)    |
| [A] 124.0 8A | ====[RGB Waveform A]==== | -0:42 SYNC  |
|     Beat-Phase Delta Meter (|<-- aligned -->| )       |
| [B] 124.0 8A | ====[RGB Waveform B]==== | -1:18 SYNC  |
+-------------------------------------------------------+
| Segmented Stage Selector (44px):                      |
| [ Deck A ] [ Mixer ] [ Deck B ] [ Pads ] [Crate] [Auto]|
+-------------------------------------------------------+
|                                                       |
| Active Stage Viewport (flex: 1 1 auto, min-height: 0) |
| - Deck A/B: Jog + Tempo + Beat Jump + Filter/Loop     |
| - Mixer: 3-Band Kill EQ + 4-Band Stem EQ + Ch Faders  |
| - Pads: 8 Hot Cues + 8 Loop Rolls + 8 Sampler + XY    |
| - Crate: Inline Demo Synth + Local Folder + Library   |
| - Auto: Harmonic Set-Arc Sequencer + Live Automix     |
|                                                       |
+-------------------------------------------------------+
| Persistent Thumb-Zone Bottom Mix Dock (~96px + safe)  |
| [Play A] [Cue A]  [--- Crossfader + Fusion ---] [Play B] [Sync] |
+-------------------------------------------------------+
```

- **Sticky Top Dual-Waveform Beat-Phase Strip:** Always pinned at the top (`position: sticky` / flex header). Shows Deck A and B stacked 3-band RGB waveforms (`44px` each), live BPM, Camelot key pill, remaining time, and a centered **beat-phase delta bar** between A and B.
- **Segmented Stage (`role="tablist"` with 6 segments):** `Deck A | Mixer | Deck B | Pads | Crate | Auto`. Every control (including 3-band Kill EQ, 4-Band Stem EQ, FX XY pad, Hot Cues, Loop Rolls, Jog Wheel) remains 1-tap reachable in portrait without scrolling the waveforms or crossfader off-screen.
- **Persistent Thumb-Zone Bottom Mix Dock:** Always anchored at the bottom with `padding-bottom: calc(8px + env(safe-area-inset-bottom))`, featuring `>=48px` buttons for `Play/Pause A`, `Cue A`, full-width `Crossfader` + compact `Fusion` selector (`Smooth | Filter | Echo | Cut`), `Sync`, and `Play/Pause B`.

### 2.2 Landscape Mobile Split Booth (`@media (orientation: landscape) and (max-height: 540px)`)

When rotated on a phone (`844x390` / `932x430`):
- **Compact Chrome:** Collapse top header to `40px` (`--header-h: 40px`) and hide secondary labels, keeping only brand mark, theme toggle, crate search, outputs, and panic mute.
- **Dual-Column Split Booth:**
  - **Top Strip (`72px`):** Side-by-side compact Deck A (`50%`) and Deck B (`50%`) RGB waveforms + BPM/Key/Time readout.
  - **Main Split (`1fr 188px 1fr`):** Left = Deck A compact platter (`84px`) + Play/Cue/Sync/Loop; Center = Crossfader + A/B vertical gain faders + quick High/Low kill toggles; Right = Deck B compact platter + Play/Cue/Sync/Loop.
  - **Drawer Overlay:** Stems, Hot Cues, and Crate open as a slide-up sheet so the live dual-deck split stays `100dvh` zero-scroll.

### 2.3 Multi-Touch (`pointerId`) & Tactile Performance Controls

Create a shared `js/pointer-capture.js` utility used by Jog Wheels, Waveform Scrub, Overview Seek, FX XY Pad, Loop Roll momentary pads, and touch-enhanced Faders:
- **Strict `pointerId` Locking:** Each interactive control tracks `let activePointerId = null`. On `pointerdown`, ignore if `activePointerId !== null` (preventing palm/second-finger hijacking) or if `ev.button !== 0 && ev.pointerType === 'mouse'`. Capture with `el.setPointerCapture(ev.pointerId)`.
- **Independent Concurrent Surfaces:** Because `activePointerId` is scoped per control instance (Deck A jog, Deck B jog, Crossfader, FX XY pad, Loop Roll pad), two-handed touch mixing (e.g., Deck A Spinback + Crossfader cut + Sampler trigger) works concurrently with zero interference.
- **`touch-action: none` Scoping:** Applied exclusively to `.jog-surface`, `.xy-pad-surface`, `.waveform-canvas`, `.waveform-overview`, `.loop-roll-pad`, and `.range-touch`, never to stage scroll containers.
- **Horizontal vs Vertical Touch Fader Ergonomics:** Replace CSS `transform: rotate(-90deg)` on `.fader-vertical` on `pointer: coarse` devices with a dedicated pointer-tracked custom fader wrapper backed by a synchronized `<input type="range" aria-orientation="vertical">` (WCAG 2.5.7 / screen-reader parity) and `>=48px` wide touch channel.

### 2.4 Three WCAG 2.2 AA Curated Themes (Exact Verified Contrast Tokens)

Switchable via `<html data-theme="atmospheric-glass | midnight-oled | daylight-studio">` (persisted in `localStorage`, defaulting to `atmospheric-glass` or `prefers-color-scheme: light` -> `daylight-studio` when unset).

**All text and semantic accent colors below are mathematically verified `>= 4.5:1` contrast (normal text AA) against every surface (`L0` through `L3` composited) in their theme, and structural borders clear `>= 3.0:1` (WCAG 1.4.11):**

#### Theme 1: `atmospheric-glass` (Default — Deep Slate Studio)
- `meta[name="color-scheme"]`: `dark` | `backdrop-filter: blur(18px) saturate(135%)`

| Token | Hex / Value | Worst-Case Contrast Ratio | Role |
| :--- | :--- | :--- | :--- |
| `--surface-lowest` | `#060e20` | — | Waveform wells, jog housing, inputs (L0) |
| `--surface-canvas` | `#0b1326` | — | Root canvas (L0) |
| `--surface-low` | `rgba(19, 27, 46, 0.72)` (`#10182b` comp.) | — | Header, bottom mix dock (L1) |
| `--surface-base` | `rgba(23, 31, 51, 0.76)` (`#141c2f` comp.) | — | Deck panels, mixer, cards (L2) |
| `--surface-high` | `rgba(34, 42, 61, 0.84)` (`#1d2538` comp.) | — | Active controls, hover rows (L2) |
| `--surface-highest` | `#2d3449` | — | Dialogs, popovers, thumb caps (L3) |
| `--text-0` | `#f1f5f9` | `11.28:1` (vs L3) – `17.56:1` (vs L0) | Primary titles, BPM numerals |
| `--text-1` | `#cbd5e1` | `8.33:1` (vs L3) – `12.96:1` (vs L0) | Labels, artist names, table cells |
| `--text-2` | `#94a3b8` | `4.82:1` (vs L3) – `7.50:1` (vs L0) | Metadata, timestamps, units |
| `--deck-a` / `--accent` | `#4fd1c5` | `6.63:1` (vs L3) – `10.32:1` (vs L0) | Deck A & primary interactive accent |
| `--deck-b` | `#f59e0b` | `5.76:1` (vs L3) – `8.96:1` (vs L0) | Deck B accent |
| `--status-live` | `#34d399` | `6.43:1` (vs L3) – `10.01:1` (vs L0) | Live output, Camelot match, native track |
| `--status-info` | `#93c5fd` | `6.85:1` (vs L3) – `10.67:1` (vs L0) | Info badges, transcode, Cast route |
| `--status-alert` | `#fb7185` | `4.59:1` (vs L3) – `7.15:1` (vs L0) | Clipping, panic mute, key clash |
| `--border-strong` | `#6b82a6` | `3.16:1` (vs L3) – `4.92:1` (vs L0) | Panel & control outlines (`>=3:1`) |
| `--border-modal` | `#7890b5` | `3.80:1` (vs L3) – `5.91:1` (vs L0) | L3 dialog & active focus borders |

#### Theme 2: `midnight-oled` (`#000000` Pure Black Club Booth)
- `meta[name="color-scheme"]`: `dark` | Zero backdrop blur on `surface-lowest`/`canvas` for true OLED pixel-off power saving.

| Token | Hex / Value | Worst-Case Contrast Ratio | Role |
| :--- | :--- | :--- | :--- |
| `--surface-lowest` | `#000000` | — | Waveform wells, jog housing, inputs |
| `--surface-canvas` | `#000000` | — | Pure black OLED root canvas |
| `--surface-low` | `#05070b` | — | Header, bottom mix dock |
| `--surface-base` | `#0b0f17` | — | Deck panels, mixer column |
| `--surface-high` | `#141a26` | — | Hover rows, active tabs |
| `--surface-highest` | `#1f2737` | — | Dialogs, popovers, thumb caps |
| `--text-0` | `#f8fafc` | `14.30:1` (vs L3) – `20.07:1` (vs L0) | Primary titles, BPM numerals |
| `--text-1` | `#cbd5e1` | `10.08:1` (vs L3) – `14.14:1` (vs L0) | Labels, body text |
| `--text-2` | `#94a3b8` | `5.83:1` (vs L3) – `8.19:1` (vs L0) | Muted metadata |
| `--deck-a` / `--accent` | `#5eead4` | `10.11:1` (vs L3) – `14.20:1` (vs L0) | Deck A & primary accent |
| `--deck-b` | `#fbbf24` | `8.96:1` (vs L3) – `12.58:1` (vs L0) | Deck B accent |
| `--status-live` | `#34d399` | `7.78:1` (vs L3) – `10.92:1` (vs L0) | Harmonic match, live status |
| `--status-info` | `#93c5fd` | `8.30:1` (vs L3) – `11.65:1` (vs L0) | Info badges |
| `--status-alert` | `#fda4af` | `7.91:1` (vs L3) – `11.11:1` (vs L0) | Peak alert, panic mute |
| `--border-strong` | `#5f718d` | `3.02:1` (vs L3) – `4.23:1` (vs L0) | Panel & control outlines (`>=3:1`) |
| `--border-modal` | `#7185a3` | `3.98:1` (vs L3) – `5.59:1` (vs L0) | Modal & focus borders |

#### Theme 3: `daylight-studio` (Crisp High-Glare Light Mode)
- `meta[name="color-scheme"]`: `light` | High-legibility matte studio palette calibrated for outdoor/daylight readability.

| Token | Hex / Value | Worst-Case Contrast Ratio | Role |
| :--- | :--- | :--- | :--- |
| `--surface-lowest` | `#e2e8f0` | — | Waveform wells, jog housing, inputs |
| `--surface-canvas` | `#f8fafc` | — | Root studio canvas |
| `--surface-low` | `rgba(241, 245, 249, 0.90)` (`#f1f5f9` comp.) | — | Header, bottom mix dock |
| `--surface-base` | `#ffffff` | — | Deck panels, mixer cards |
| `--surface-high` | `#e8eef6` | — | Hover rows, active controls |
| `--surface-highest` | `#ffffff` | — | Dialogs, popovers, thumb caps |
| `--text-0` | `#0f172a` | `14.48:1` (vs L0) – `17.85:1` (vs L2) | Primary titles, BPM numerals |
| `--text-1` | `#334155` | `8.40:1` (vs L0) – `10.35:1` (vs L2) | Labels, artist names |
| `--text-2` | `#475569` | `6.15:1` (vs L0) – `7.58:1` (vs L2) | Muted metadata |
| `--deck-a` / `--accent` | `#0d6b63` | `5.16:1` (vs L0) – `6.36:1` (vs L2) | Deck A & primary accent |
| `--deck-b` | `#9a4406` | `5.32:1` (vs L0) – `6.56:1` (vs L2) | Deck B accent |
| `--status-live` | `#046c4e` | `5.23:1` (vs L0) – `6.44:1` (vs L2) | Harmonic match, live status |
| `--status-info` | `#1d4ed8` | `5.44:1` (vs L0) – `6.70:1` (vs L2) | Info badges |
| `--status-alert` | `#be123c` | `5.10:1` (vs L0) – `6.29:1` (vs L2) | Peak alert, panic mute |
| `--border-strong` | `#64748b` | `3.86:1` (vs L0) – `4.76:1` (vs L2) | Panel & control outlines (`>=3:1`) |
| `--border-modal` | `#475569` | `6.15:1` (vs L0) – `7.58:1` (vs L2) | Modal & focus borders |

**Canvas Tokenization Rule:** `WaveformView`, `OverviewStrip`, `JogWheelView`, and `drawXyPad` MUST read `--wave-low`, `--wave-mid`, `--wave-high`, `--platter-bg`, `--text-0`, `--surface-lowest`, and `--deck-a`/`--deck-b` from `getComputedStyle(el)` and re-render automatically on `themechange` events—zero hardcoded hex literals in canvas renderers.

### 2.5 Instant Zero-Setup Playability (`demo-synth.js` & `local-files.js`)

1. **6-Track Procedural Web Audio Demo Crate (`web/static/js/demo-synth.js`):**
   - Zero copyrighted audio files, zero external downloads, rendered locally in `<150 ms` via `OfflineAudioContext` into genuine stereo `AudioBuffer`s with real `Uint8Array` 3-band RGB waveforms, BPM, Camelot keys, mix-in/out markers, and pre-populated Hot Cues!
   - Designed specifically for instant harmonic A/B beatmatching and crossfading:
     1. *Solaris Pulse* — `124.0 BPM`, `8A` (A minor), `48 s` (Deep house kick, sub-bassline, warm pad chord stab, crisp hats).
     2. *Velocity Drift* — `124.0 BPM`, `9A` (E minor, `+1` Camelot match), `48 s` (Driving bass arpeggio, clap groove, filter riser).
     3. *Amber Horizon* — `126.0 BPM`, `8B` (C major, `REL` match), `48 s` (Melodic pluck, off-beat hat, breakdown sweep).
     4. *SubterraneanDub* — `128.0 BPM`, `7A` (D minor, `-1` from 8A), `48 s` (Dub chord echo, punchy rimshot, rolling sub).
     5. *Neon Break* — `132.0 BPM`, `10A` (B minor), `48 s` (Breakbeat syncopation, acid resonant sweep, snare roll).
     6. *Velvet Warmdown* — `118.0 BPM`, `8A` (A minor), `48 s` (Downtempo Rhodes-like FM chords, brushed percussion).
   - Auto-seeds `Demo Synth` into the Crate on first launch when the server library has 0 tracks (or via the `Demo Crate` source chip), and exposes a 1-tap **"Load Demo Mix (A + B)"** CTA on empty decks.

2. **Browser Local Folder & Drag-and-Drop (`web/static/js/local-files.js`):**
   - Primary: `window.showDirectoryPicker({ mode: 'read' })` (File System Access API) recursively scanning `.mp3`, `.flac`, `.wav`, `.ogg`, `.m4a`, `.aac`, `.opus` with user gesture, falling back cleanly to `<input type="file" webkitdirectory multiple>` and `<input type="file" multiple>` plus whole-window drag-and-drop overlay (`dropzone`).
   - Client-side **ID3v2 / Vorbis / MP4 atom header sniff + filename fallback parser** (`Artist - Title.ext`) without loading full multi-megabyte files into memory during crate scan.
   - Creates ephemeral `URL.createObjectURL(file)` / `File` streams loaded via `AudioEngine.loadLocalFile(deckId, fileRecord)` (reusing the `<=210s/360s` `AudioBuffer` + `MediaElement` adaptive split and `audio-analyzer.js` Web Worker!).
   - Persists analyzed BPM, `beat_offset_ms`, `key_camelot`, `lufs_integrated`, `replay_gain_db`, `mix_in_ms`, `mix_out_ms`, 8 `hotCues`, and compressed peak strips in **IndexedDB (`djayjay-local-v1`, keyed by `name + size + lastModified` hash)** so reloading a local folder recalls cue points and beatgrids instantaneously.

### 2.6 Strict CSP, Zero-XSS & A11y Guardrails

- **Content-Security-Policy Header:**
  `default-src 'self'; script-src 'self'; worker-src 'self'; style-src 'self'; style-src-attr 'none'; img-src 'self' data: blob:; media-src 'self' blob:; connect-src 'self'; font-src 'self'; object-src 'none'; base-uri 'self'; frame-ancestors 'none'; form-action 'self'` (note `blob:` in `media-src` for local files + `img-src` for embedded album art blobs; drop `frame-src https://open.spotify.com` unless explicitly enabled).
- **Zero-XSS DOM Discipline:** All UI built via `dom.js` `h()` (`createElement`/`textContent`), zero `innerHTML`/`outerHTML`/`insertAdjacentHTML`/`document.write`, zero `eval`/`new Function`, zero inline `<script>` or `on*=` attributes, zero `style=` attributes, zero `.style.*` CSSOM writes (continue discrete `.scale-0`..`.scale-20` + `<canvas>` + CSS classes).
- **Air-Gapped Typography & Icons:** System neo-grotesk stack (`system-ui, ...`) with `font-variant-numeric: tabular-nums`, `>=13px` minimum font size, sentence case only (zero `text-transform: uppercase`), zero external font/icon CDNs, zero raw Unicode emojis (monochrome 16px/18px `<svg>` icons only), zero em-dashes in UI copy.
- **Accessibility (WCAG 2.2 AA):**
  - `>=44x44px` hit targets everywhere (`>=48x48px` with `>=8px` gap under `@media (pointer: coarse)`).
  - Single-pointer button alternatives (`Beat -`, `Beat +`, `Jump +/-4`, `Cue`, `Sync`, `Seek`) paired with every jog wheel and draggable waveform (WCAG 2.5.7).
  - `aria-valuetext` throttled `<=1 Hz` on continuous sliders; `aria-live="off"` on VU/limiter meters; single `aria-live="polite"` announcer for discrete deck/cue/sync events.
  - Full `@media (prefers-reduced-motion: reduce)` (static paged waveforms & top-dead-center jog needle) and `@media (prefers-reduced-transparency: reduce)` (opaque surfaces, `backdrop-filter: none`).

### 2.7 Browser Platform Polish

1. **Web MIDI (`midi-controller.js`):** Add **MIDI Learn** mode (arm any fader/knob/pad, move physical MIDI CC/Note, persist map in `localStorage`), relative jog-wheel CC support (`63/65` & `127/1` twos-complement), and outbound LED feedback (`MIDIOutput.send`) for Play/Pause, Cue, Sync, and Hot Cues.
2. **Screen Wake Lock (`js/wake-lock.js`):** Automatically request `navigator.wakeLock.request('screen')` while either Deck A or Deck B is playing (or Live Automix is running); release when both decks pause or stop; re-acquire automatically on `document` `visibilitychange` when returning to the active booth.
3. **Media Session API (`js/media-session.js`):** Update `navigator.mediaSession.metadata` (`title`, `artist`, `album`, `artwork`) from the higher-crossfader/playing master deck and bind `play`, `pause`, `seekbackward`, `seekforward`, and `seekto` action handlers so hardware keys and mobile lock screens reflect live booth playback.
4. **Installable Air-Gapped PWA (`manifest.webmanifest` + `sw.js`):**
   - `manifest.webmanifest`: `"display": "standalone"`, `"start_url": "./"`, theme/background tokens matching `Atmospheric Glass`, local SVG/PNG app icons (`192x192`, `512x512`, `maskable`).
   - `sw.js`: Cache-first / stale-while-revalidate for static versioned shell (`index.html`, `css/*.css`, `js/**/*.js`, `icons/*.svg`) so **Demo Synth + Browser Local Folder** boots and performs 100% offline; strictly network-only pass-through for `/api/*`, `/stream/*`, and `Range` audio requests (never cache multi-megabyte media streams in CacheStorage).
