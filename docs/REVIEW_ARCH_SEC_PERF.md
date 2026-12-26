# DJayJay SoundHub — Wave 1 Architecture, Security, Performance & OSS Hygiene Review

> **Scope:** Independent baseline audit of `myshippedpy/music-studio` (v2/v3) and Netdev Go reference implementations (`sheetquiz/internal/auth`, `shelfbox`), defining the target architecture, strip inventory, security threat model, performance blueprint, and HTTP contract refinements for **DJayJay SoundHub** (`github.com/jpaquay/djayjay-soundhub`).

---

## 1. Executive Scorecard of Musicv2/v3 (`myshippedpy/music-studio`)

### 1.1 Concrete Strengths Worth Porting Verbatim (Design & Semantics)

| Domain | Observed Pattern in `music-studio` | Why Port to Go SoundHub |
| :--- | :--- | :--- |
| **Dual-Port Isolation** | `stream_server.py` (`StreamOnlyHandler` on `:8889`) serves strictly token-gated `GET\|HEAD /stream/track/{tok}/{id}.{ext}` and `/stream/live/{tok}.mp3`; returns `404` on `/`, `/api/*`, `/healthz`, `405` on mutating verbs, `403`/`410` on invalid/revoked/expired tokens (`token_store.py`). | Prevents LAN hardware speakers (Sonos/Chromecast) or malicious LAN peers from reaching the control plane or APIs when dual-port LAN streaming is enabled. |
| **Strict Air-Gapped CSP** | `security.py` (`CSP_POLICY`): `default-src 'self'; script-src 'self'; worker-src 'self'; style-src 'self'; style-src-attr 'none'; img-src 'self' data:; media-src 'self' blob:; connect-src 'self'; font-src 'self'; object-src 'none'; base-uri 'self'; frame-ancestors 'none'; form-action 'self'`, plus `sandbox` CSP on cleanup script export. | Eliminates inline script/style XSS, third-party CDN leaks, clickjacking, and DOM injection while running cleanly offline. |
| **Boot-Hashed Static Assets** | `server.py` (`_get_asset_manifest`, `_inject_asset_versions`) computes `sha256[:8]` per asset, injects `<meta name="asset-v">` and `?v=<hash>`, and serves `public, max-age=31536000, immutable` on versioned hits and `no-cache` + `ETag` on `index.html`. | Guarantees atomic cache busting across JS ES modules, Web Workers, and AudioWorklets with zero stale-worker bugs. |
| **Derived FTS5 Search** | `fts_index.py` (`unicode61 remove_diacritics 2`, `content=''`, sanitized `"tok"*` prefix AND queries, `search_page()` `O(limit)` pagination) reduced 89k-track search from `520–636 ms` (`LIKE`) to `~5 ms`. | Preserves instant sub-5ms diacritic-insensitive search at 100k+ tracks inside a pure-Go `CGO_ENABLED=0` binary via `modernc.org/sqlite`. |
| **WAL Sidecar Stores** | `analysis_store.py`: separate `dj_analysis.sqlite` (`<=64 MiB`) and `peaks.sqlite` (`<=128 MiB` LRU) with strict numeric/Camelot/cue validation (`slots 0..7`, `<=1536 B`) and `get_many()` bulk lookups. | Prevents N+1 queries during catalog browsing while bounding disk usage and isolating mutable user/DJ state from read-only media catalogs. |
| **Live PCM->MP3 ICY Relay** | `relay.py`: `Semaphore(1)` hardened FFmpeg (`-protocol_whitelist pipe,file -max_alloc 134217728 -threads 1 -write_xing 0`), `16 KiB` pre-roll ring, silence underrun fill (`<10s`), `30s` idle watchdog, `X-Relay-Seq` ordering, omitting `Content-Length`/`Accept-Ranges` for Sonos S1 radio. | Proven reliable across Sonos S1 and Chromecast receivers without wedging FFmpeg or stalling listeners. |
| **Mutually-Exclusive Output Router** | `output_router.py`: `browser \| sonos \| cast` mutual exclusion, safe stop checking `CurrentURI`/`content_id` before halting foreign media, `xml.sax.saxutils.escape` on SOAP XML, `ip_drift_warning`, Path A auto-queue + cache prewarm + active-deck pinning. | Eliminates multi-output echo, avoids interrupting unrelated household playback, and handles speakers cleanly when browser tabs sleep. |
| **Multiplexed SSE Bus** | `events.py`: single `GET /api/events` stream (`<=8` clients, `<=2 Hz` change-only coalescing, `15s` keepalive) paired with `visibilitychange`/`pagehide` teardown in `api.js`. | Replaces polling storms with deterministic push updates while respecting mobile battery and connection limits. |
| **Harmonic Set Planner & Codec Gate** | `set_planner.py`: Camelot cost matrix (`=`, `+1`, `-1`, `REL`, `+2`, `CLASH`), half/double-time BPM matching, energy-arc curves (`auto/warmup/build/peak/winddown`), and canonical `playable_reason` DRM `.m4p` `422` gate. | Delivers immediate musical utility with zero external API keys required. |
| **Token & Error Sanitization** | `security.py` (`redact_tokens`, `sanitize_error`) and `token_store.py` (`redact_token` `4-char + ...`) scrub Bearer tokens, JWTs, query params, and stream URLs from logs and JSON errors. | Prevents credential leakage in container logs and client error payloads. |

### 1.2 Structural, Coupling, Security & Performance Weaknesses

1. **Monolithic God-Module & Python Runtime Overhead (`server.py` = 3,088 lines):** Single-file HTTP router mixes static file serving, SQLite queries, SSE streaming, Spotify/Last.fm BFF orchestration, relay ingress, and hardware routing. Python 3.12's GIL, `ThreadingHTTPServer` unbounded thread-per-connection model, `pychromecast` + `openssh-client` + `pip` Alpine layers bloat the container image and cold-start latency.
2. **Missing HTTP Server Timeouts (Slowloris Exposure):** `ThreadingHTTPServer` in `server.py` and `stream_server.py` sets no `ReadHeaderTimeout`, `ReadTimeout`, `WriteTimeout`, or `IdleTimeout` — a single slow client holding sockets open can exhaust worker threads or FDs.
3. **Fail-Open Default & Absent User Auth for Public/Cloud Deployments:** `REQUIRE_TAILSCALE_USER` defaults to `"false"` (`server.py:153`). Read endpoints (`/api/status`, `/api/search`, `/api/crate/search`, `/api/outputs`, `/api/audio/{id}`, `/api/events`, `/api/catalog`) carry zero auth gates, and `/api/export-cleanup` skips `_authorize_mutation()` whenever `REQUIRE_TAILSCALE_USER` is false (`server.py:2771`). There is no Google OAuth, Cloud IAP ES256 JWT, or Bearer token mode for Cloud Run or multi-user OSS deployments.
4. **CSRF Check Permits Headerless Requests:** `check_same_origin()` (`security.py:322`) returns `True` if *both* `Sec-Fetch-Site` and `Origin` are missing. While harmless for localhost CLI calls, combining headerless bypass with cookie-based or IP-allowlisted (`ALLOW_LAN_PLAYBACK=true`) state mutations weakens browser CSRF guarantees.
5. **No Rate Limiting or Connection Caps on API/Stream/Relay Endpoints:** Only `/api/events` caps clients (`<=8`). Unauthenticated or LAN clients can flood `/api/search`, `/api/audio/{id}` (triggering SSH/transcode work), `/api/relay/start`, or `/stream/*`.
6. **Hardcoded Private Homelab Coupling Throughout Core Code & Manifests:** Private NAS hostnames/IPs, internal cluster domains, personal emails, GCP project numbers, and personal tabs are baked into defaults (`server.py`, `synack_source.py`, `k8s/*`, `static/js/*`), making the repo unusable out-of-the-box for OSS contributors or first-time Cloud Run visitors.
7. **Coarse Locking & Connection Churn in `AnalysisStore` and `OutputRouter`:**
   - `analysis_store.py` opens and closes a new SQLite file handle on *every* read/write while holding a single `threading.Lock()`, and performs a synchronous `UPDATE dj_peaks SET last_accessed_at = ?` on every `GET /api/dj/peaks/{id}`.
   - `output_router.py` holds `self._lock` across blocking network I/O (`relay.start`, `sonos.play_uri` SOAP, `cast.play_uri`) in `select()` (`live_relay` mode) and `_advance_auto_queue_if_needed()`, risking UI/Panic-Mute stalls if a speaker hangs.
8. **Unbounded Fallback SQL & Redundant ~200 MiB In-Memory Catalog Mirror:** `_LfmCatalogCache._build_nas_index()` (`catalog_bridge.py:766`) loads the entire 89k-track SQLite table into multiple Python dicts on heap, while `server.py:2566` executes `SELECT * FROM tracks {where_sql}` **without a `LIMIT`** when `fts_ids is None` and `need_python_lfm` is true.
9. **`O(N)` Disk Walk on Every Audio Cache Miss & Naive Gzip Allocation:** `synack_source.py` calls `iterdir()` + `stat()` across the entire cache directory on eviction checks instead of tracking an in-memory LRU index; `server.py` gzip-compresses JSON dynamically per request and lacks `os.O_NOFOLLOW` / `os.Root` symlink confinement on local override reads.
10. **Contract Divergences Across Modules:**
    - `events.py` `EVENT_TYPES` (`warmup, outputs, relay, cache, error`) disagrees with `api.js` `SSE_EVENT_NAMES` (`status, outputs, relay, lfm, sky, warmup, ip_drift, ping`).
    - `synack_source.py` treats `MP4` as `native` and checks `.m4p` on `rel_path`, whereas `catalog_bridge.py` omits `MP4` from `_NATIVE_FORMATS` (classifying it `transcode_mp3`) and ignores `rel_path` extension when `fmt` is set.

---

## 2. Exact Private/Homelab Coupling Inventory to Strip

Every private hostname, RFC1918 lab IP, personal account, internal cluster service, and personal legacy tab found in `myshippedpy/music-studio/` is cataloged below strictly as **items to strip**, paired with its OSS-clean replacement in **DJayJay SoundHub**.

### 2.1 Private Infrastructure, Hostnames, IPs, Identities & GCP Bindings Removed

| Stripped Identifier / Pattern | Exact Files in `music-studio/` | OSS Replacement in `DJayJay SoundHub` |
| :--- | :--- | :--- |
| **`synack`** (`synack-music-studio`, `synack-music-stream`, `synack-music-bridge-config`, `synack-ssh-key`, `synack-music-ssh-key`, `synack.sock`, `synack_source.py`, `synack_music_clean_plan.sh`, `synack-yr-grad`) | `app/server.py`, `app/synack_source.py`, `app/stream_server.py`, `app/art_proxy.py`, `app/catalog_bridge.py`, `app/output_router.py`, `app/test_server.py`, `app/tests/*.py`, `app/static/js/tab-analytics.js`, `app/static/js/tab-duplicates.js`, `k8s/*.yaml`, `DESIGN.md`, `docs/*.md` | Brand as **DJayJay SoundHub** (`djayjay-soundhub`). Replace `synack_source.py` with `internal/media` supporting `DJAYJAY_MEDIA_SOURCE=local\|gcs\|sftp` (disabled by default unless configured; SFTP host/user/key/known_hosts purely from env). |
| **`/volume1/music`** & `_Duplicates_Quarantine` & `@eaDir` | `app/synack_source.py:49,74,98,396`, `app/server.py:2784,2792-2793`, `app/test_server.py`, `app/tests/test_wave1_v3.py`, `app/static/js/tab-duplicates.js:305-310`, `app/static/js/tab-lacie.js:191` | Replace with configurable `DJAYJAY_MEDIA_ROOT=./music` (local) or `DJAYJAY_SFTP_ROOT=/music` (SFTP). Never emit `/volume1/...` shell paths in UI or API. |
| **`home.alex`** / `/music` Traefik Ingress & `/music/` hardcoding | `k8s/ingress.yaml:13,25`, `k8s/middleware.yaml`, `DESIGN.md:1,5`, `docs/*.md`, `app/server.py:1621` (`/music/api/audio/...`), `app/static/js/api.js:21-24` | Generic Ingress (`soundhub.example.com` placeholder) + configurable `DJAYJAY_PUBLIC_BASE_URL` and relative `./api/...` paths so app mounts cleanly at `/` or any subpath. |
| **`192.168.86.*`** lab subnet & static device IPs (`.185` NAS, `.195` NodePort, `.200` stream host, `.202` cast host, `.247/.215/.141/.232/.104/.194` Sonos, `.183/.223/.35/.201` Cast, `.99`/`.42`) and **`100.66.14.16`** | `app/server.py:108-127`, `app/synack_source.py:157`, `app/security.py:25`, `k8s/configmap.yaml:16-26`, `k8s/networkpolicy.yaml:29,61-89,105-107`, `k8s/middleware.yaml:10`, `app/tests/*.py`, `docs/*.md` | Zero RFC1918 lab IPs in source, defaults, or manifests. `DJAYJAY_SONOS_SEED_IPS`, `DJAYJAY_SONOS_ALLOWLIST_IPS`, `DJAYJAY_CAST_ALLOWLIST_IPS`, and `DJAYJAY_STREAM_BASE_URL` default to empty/loopback (`http://127.0.0.1:8889`). `DJAYJAY_LAN_ALLOWED_CIDRS` uses standard RFC1918/CGNAT ranges only when explicitly enabled. |
| **`sweetsixty6`**, **`cralex`**, **`cralex-mbp.gannet-justitia.ts.net`**, **`argolis-gke`**, **`control-tower`**, **`aether-k3s`**, **`localhost:32500`** | `k8s/deployment.yaml:30,44,117`, `app/test_server.py:515-516`, `docs/RUNBOOK.md`, `docs/LIVE-QA-REPORT.md`, `docs/V3-SWARM-REPORT.md`, `docs/DESIGN_BOARD_MUSIC_HUB_DJAY.md` | Remove all nodeSelectors, local registries, Scion broker names, and Tailnet hostnames. Provide generic `deploy/cloudrun/` and neutral `k8s/` manifests with placeholder `REGISTRY/IMAGE:TAG`. |
| **`aether-cast`** (`http://aether-cast.fleet.svc.cluster.local`, `fleet/aether-cast`) | `k8s/configmap.yaml:19`, `k8s/networkpolicy.yaml:103`, `app/cast_client.py:1,78,214,227,442,447`, `app/server.py:109`, `app/static/js/output-popover.js:462,547`, `app/tests/test_outputs.py`, `app/tests/validate_k8s.py` | Rename to generic optional `DJAYJAY_CAST_BRIDGE_URL` (disabled when empty; browser Web Audio + optional Sonos UPnP work standalone without any Cast sidecar). |
| **`barogroove`**, **`bg.netdev.be`**, **`barogroove-bridge-*.a.run.app`**, **`netdev-firebase`**, **`565491848800`** | `k8s/configmap.yaml:10-12`, `k8s/deployment.yaml:117`, `app/catalog_bridge.py`, `app/server.py`, `app/static/js/tab-lastfm.js:156,221,226,679`, `app/static/js/output-popover.js:571-589`, `docs/*.md` | Remove all WIF bridge URLs, project numbers, and external service links. Optional metadata/AI integrations use user-supplied `DJAYJAY_SPOTIFY_CLIENT_ID`, `DJAYJAY_LASTFM_API_KEY`, or `DJAYJAY_GEMINI_API_KEY` directly (or remain offline). |
| **`jerome@netdev.be`**, **`jpaquay@gmail.com`**, `/home/jerome/dev/software-factory/...` | `k8s/configmap.yaml:13`, `app/test_server.py`, `app/tests/test_security_boundaries.py`, `app/tests/test_wave1_v3.py`, `docs/RUNBOOK.md:20,23` | Remove personal allowlist emails and workstation paths from code and k8s defaults; tests use `@example.com` fixtures (`alice@example.com`, `bob@example.com`). |
| **`lacie`** (`is_lacie_import`, `/api/lacie`, `tab-lacie.js`) | `app/server.py:1180,2456,2686-2701`, `app/test_server.py`, `app/tests/test_wave1_v3.py`, `app/static/index.html:71`, `app/static/js/main.js:16,26,282,306-309`, `app/static/js/state.js:6`, `app/static/js/tab-explorer.js:26`, `app/static/js/tab-lacie.js` | Strip `is_lacie_import` schema column, `/api/lacie`, and `LaCie Triage` view entirely. |

### 2.2 Legacy Personal Tabs -> OSS-Clean Feature Replacements

| Stripped Legacy Tab / Feature | Why Stripped | OSS-Clean Replacement in `DJayJay SoundHub` |
| :--- | :--- | :--- |
| **`Last.fm History`** (`tab-lastfm.js`, `/api/lfm/*`, `barogroove-bridge` scrobble index) | Coupled to a single user's 161k BigQuery scrobble dump and private WIF bridge. | **Browser Local Folder + Demo Synth + User Crates:** Instant 6-track procedural Web Audio Demo Crate (`demo-synth.js`) on first load + Browser Local Folder / Drag-and-Drop (`local-files.js` via `showDirectoryPicker` / `<input type="file" multiple>`, client ID3 parser, IndexedDB cues/BPM) + persistent SQLite **User Crates** (`GET/POST/DELETE /api/crates`, M3U8 export). |
| **`LaCie Triage`** (`tab-lacie.js`, `/api/lacie`, `is_lacie_import`) | Personal external hard-drive import cleanup workflow. | **Local / GCS / SFTP Library Scanner (`internal/scanner`):** Incremental pure-Go tag scanner indexing user-configured `DJAYJAY_MEDIA_ROOT` or `DJAYJAY_GCS_BUCKET` into SQLite + FTS5, plus generic codec/quality filter (`FLAC`, `MP3`, `M4A`, `Needs Transcode`, `DRM Blocked`). |
| **`Sky Forge`** (`tab-forge.js`, `/api/sky`, `/api/forge`, Belgian geocache barometer) | Tied to Belgian Open-Meteo geocache service on `barogroove-bridge`. | **Harmonic Set Planner (`internal/setplanner`):** Deterministic Camelot wheel + BPM half/double-time + Energy-Arc planner (`POST /api/dj/set-plan`) working over any crate/selection, with optional mood presets (`Warmup`, `Build`, `Peak`, `Winddown`) and optional BYO `DJAYJAY_GEMINI_API_KEY` natural-language crate curation. |

---

## 3. Security Threat Model & Hardening Checklist (`DJayJay SoundHub`)

### 3.1 Threat Actors & Trust Boundaries

1. **Unauthenticated Internet / Public Cloud Run Visitor:** Reaches `:8888` when deployed publicly. Must be blocked fail-closed unless an auth mode (`google-oauth`, `iap`, `token`) succeeds or `DJAYJAY_ALLOW_PUBLIC_DEMO=true` (read-only demo mode).
2. **Untrusted LAN Peer / Guest Wi-Fi Device:** Can reach `:8889` (if dual-port LAN streaming is enabled) and possibly `:8888`. Must never spoof `X-Forwarded-For`, `X-Forwarded-Host`, or `Tailscale-User-Login`, and must never access control-plane APIs via `:8889`.
3. **Cross-Site Attacker (Malicious Web Tab):** Attempts CSRF `POST`/`PUT`/`DELETE` against `http://localhost:8888` or LAN IP, or exploits DOM/CSS XSS via crafted ID3 tags (`title`, `artist`, `album`), filenames, or query parameters.
4. **Malformed Media / Path Traversal / SSRF Inputs:** Crafted filenames (`../../etc/passwd`, `-option`, NUL bytes, symlinks escaping `DJAYJAY_MEDIA_ROOT`), malformed ID3/MP4/FLAC headers targeting the scanner, or crafted URLs/IPs targeting Sonos/Cast/art proxy.

### 3.2 Authentication Modes & Fail-Closed Startup Guard

Port the battle-tested `sheetquiz/internal/auth` cryptography (`google_oauth.go`, `iap.go`, `session.go`) with HKDF-SHA256 subkey derivation (`DeriveSubkey(masterSecret, label)`):

| Auth Mode (`DJAYJAY_AUTH_MODE`) | Verification Mechanism (Adapted from `sheetquiz/internal/auth`) | Fail-Closed Rules |
| :--- | :--- | :--- |
| **`none`** | No user auth. | **Strictly loopback-only** (`127.0.0.1` / `[::1]` / `localhost`). If listening on a non-loopback address (`0.0.0.0`, LAN IP, or `DJAYJAY_ENV != local`), server **refuses to start** (`log.Fatal`) **unless `DJAYJAY_ALLOW_PUBLIC_DEMO=true`**. When `DJAYJAY_ALLOW_PUBLIC_DEMO=true`, server enters **read-only Public Demo mode**: Demo Synth + read-only catalog/audio stream only; all writes (`PUT /api/dj/*`, `POST /api/crates/*`, `POST /api/outputs/*`, `POST /api/relay/*`, `POST /api/scanner/rescan`, `GET /api/export-cleanup`) return `403`. |
| **`token`** | Operator `DJAYJAY_AUTH_TOKEN` verified via `subtle.ConstantTimeCompare` over SHA-256 digests (`Authorization: Bearer ...` or HMAC-signed `HttpOnly; SameSite=Lax` session cookie). | Rejects startup if `DJAYJAY_AUTH_TOKEN` is empty or `< 16` bytes. |
| **`google-oauth`** | Adapted from `sheetquiz/internal/auth/google_oauth.go`: Authorization Code + **PKCE S256** (`32`-byte CSPRNG `code_verifier`), `state` (`24`-byte CSPRNG + `subtle.ConstantTimeCompare`), `nonce`, `10m` state TTL, **AES-256-GCM** encrypted cookies with domain-separated AAD (`djayjay_oauth_state`, `djayjay_oauth_sess`), `EmailVerified == true` check, `HandleDisconnect` revocation. | **Allowlist mandatory (`AllowedEmails` + `AllowedDomains` via `DJAYJAY_ALLOWED_USERS`):** fail closed (reject login `403`) if allowlist is empty unless explicit `DJAYJAY_ALLOW_ANY_GOOGLE_USER=true` is set for public personal-crate deployments. `sanitizeReturnTo` restricts post-login redirect to `/` (never open-redirect). |
| **`iap`** | Adapted from `sheetquiz/internal/auth/iap.go`: verifies `X-Goog-IAP-JWT-Assertion` **ES256** signature against Google's JWK set (`https://www.gstatic.com/iap/verify/public_key-jwk`), `iss == "https://cloud.google.com/iap"`, `aud == DJAYJAY_IAP_AUDIENCE`, `exp`/`iat`/`nbf` (`+-30s` skew), P-256 `IsOnCurve`, **singleflight 1h JWK cache + 60s refresh cooldown** (prevents unknown-`kid` outbound fetch DoS). | Fails closed when `DJAYJAY_IAP_AUDIENCE` is empty or `DJAYJAY_ALLOWED_USERS` allowlist is empty. |
| **`tailscale`** | Accepts `Tailscale-User-Login` header **only** when TCP `r.RemoteAddr` is inside `DJAYJAY_TRUSTED_PROXIES` and user matches `DJAYJAY_ALLOWED_USERS`. | Fails closed if `DJAYJAY_TRUSTED_PROXIES` or `DJAYJAY_ALLOWED_USERS` is empty. |

> **Key Improvement over `sheetquiz/internal/auth/session.go`:** In `session.go:183`, `IsHTTPS(r)` unconditionally trusts `X-Forwarded-Proto`. In SoundHub, trust `X-Forwarded-Proto`, `X-Forwarded-Host`, and `X-Forwarded-For` **exclusively** when `netip.ParseAddrPort(r.RemoteAddr).Addr()` belongs to parsed `DJAYJAY_TRUSTED_PROXIES` CIDRs (default `127.0.0.1/32,::1/128`).

### 3.3 Hardening Checklist for the Go Single Binary

- [ ] **Strict Air-Gapped CSP on Every `:8888` Response (Including Errors):**
  `Content-Security-Policy: default-src 'self'; script-src 'self'; worker-src 'self'; style-src 'self'; style-src-attr 'none'; img-src 'self' data:; media-src 'self' blob:; connect-src 'self'; font-src 'self'; object-src 'none'; base-uri 'self'; frame-ancestors 'none'; form-action 'self'` (add `frame-src 'none'` by default; only allow `open.spotify.com` if Spotify opt-in is enabled). Plus `X-Content-Type-Options: nosniff`, `Referrer-Policy: same-origin`, `Permissions-Policy: camera=(), microphone=(), geolocation=(), midi=(self)`.
- [ ] **CSRF Defense-in-Depth (`POST`/`PUT`/`PATCH`/`DELETE`):**
  1. Check `Sec-Fetch-Site`: allow only `"same-origin"` or `"none"`; reject `"cross-site"` / `"same-site"` with `403`.
  2. Check `Origin` vs expected host/scheme (stripping default `:80`/`:443`), using `X-Forwarded-Host`/`X-Forwarded-Proto` **only** from `DJAYJAY_TRUSTED_PROXIES`.
  3. **Browser-cookie refinement:** When a request carries a session cookie (`google-oauth` or `session`) and has **neither** `Sec-Fetch-Site` **nor** `Origin`, reject `403` (closing the `security.py` headerless bypass).
- [ ] **Per-IP Token-Bucket Rate Limiter (`golang.org/x/time/rate`):**
  Keyed by trusted-proxy-resolved client IP with an idle-evicting LRU map (capped at e.g. `10,000` entries to prevent memory exhaustion):
  - Auth/OAuth callbacks & `/api/stream/token` & `/api/relay/start`: `5 req/s`, burst `10`.
  - General API (`/api/*`): `30 req/s`, burst `60`.
  - Live PCM relay ingress (`/api/relay/{sid}/chunk`): `25 req/s`, burst `50` (`64 KiB` max body via `http.MaxBytesReader`).
  - Stream plane (`/stream/*`): `20 req/s`, burst `40`.
- [ ] **Secret & Token Redaction (`internal/security`):**
  Compile-time regex + structured `log/slog` `ReplaceAttr` scrubber covering `Bearer <tok>`, `eyJ...` JWTs, `?token=`/`?secret=`/`?key=`/`?X-Goog-Signature=`, `/stream/(track|live)/<tok>`, JSON secret fields, and startup env dump suppression. Never log raw `DJAYJAY_*` secrets or `stream_token`.
- [ ] **Path Confinement & Symlink-Escape Prevention:**
  - Validate relative paths lexically (reject empty, NUL/control bytes `<0x20`/`0x7F`, `\`, leading `/`, `.` or `..` segments, leading `-` segments).
  - Use Go 1.24+ **`os.OpenRoot(mediaRoot)`** (`*os.Root`) for all local filesystem media reads and cache writes, which enforces kernel-level `openat2` / component-wise traversal checks immune to TOCTOU symlink races and escapes outside `DJAYJAY_MEDIA_ROOT` / `DJAYJAY_CACHE_DIR`.
  - For SFTP (`DJAYJAY_MEDIA_SOURCE=sftp`), enforce strict POSIX `path.Clean` + `strings.HasPrefix(full, sftpRoot+"/")`, `StrictHostKeyChecking` via mandatory `DJAYJAY_SFTP_KNOWN_HOSTS` (fail closed if missing), and `sftp` subsystem rather than shell `cat --` where supported.
  - For GCS (`DJAYJAY_MEDIA_SOURCE=gcs`), canonicalize object keys and enforce `strings.HasPrefix(objKey, gcsPrefix)`.
- [ ] **SSRF LAN-Only Guards (Sonos, Cast, Art Proxy):**
  - Sonos (`:1400`) & Cast (`:8008-8009`, dynamic group ports) targets must match explicit `DJAYJAY_SONOS_ALLOWLIST_IPS` / `DJAYJAY_CAST_ALLOWLIST_IPS`; reject loopback (`127.0.0.0/8`, `::1`), link-local/cloud metadata (`169.254.0.0/16`, `fe80::/10`), multicast, and unspecified (`0.0.0.0`, `::`).
  - `net.Dialer{Control: ...}` socket-level validation on `CastBridgeURL` and `ArtProxy` (`https://is1-ssl.mzstatic.com:443` only, `CheckRedirect` returning error) so DNS rebinding cannot pivot to metadata or unintended internal IPs.
- [ ] **Mandatory Go Native Fuzz Targets (`go test -fuzz`):**
  1. `FuzzRedactTokens(f *testing.F)` — guarantees no panic, idempotency, and zero leakage of injected synthetic Bearer/JWT/query/stream tokens.
  2. `FuzzSafePath(f *testing.F)` — tests `SafeRelPath` + `os.Root` resolution against traversal, URL-encoded dots, backslashes, NUL bytes, leading `-`, and symlink targets outside root.
  3. `FuzzParseAudioTags(f *testing.F)` — feeds arbitrary bytes to the pure-Go ID3v1/v2, MP4 `moov/udta/meta`, FLAC `METADATA_BLOCK`, OGG Vorbis, and WAV RIFF tag parser; guarantees bounded allocations (`<=1 MiB` tag frames), zero integer overflows on synchsafe/atom lengths, and zero panics.

### 3.4 Optional Dual-Port Stream Isolation & `FROM scratch` Cloud Run Container

- **Dual-Port Mode (Home/LAN with Sonos/Cast):**
  - `:8888` (`DJAYJAY_PORT`): Full UI + API + SSE + auth + CSP + CSRF.
  - `:8889` (`DJAYJAY_STREAM_PORT`): `StreamOnlyHandler` serving **strictly** token-gated `GET|HEAD /stream/track/{token}/{track_id}.{ext}` and `GET|HEAD /stream/live/{token}.mp3`; `404` on everything else.
  - **Single-Port / Cloud Run Mode:** When `DJAYJAY_STREAM_PORT=0` (or Cloud Run `$PORT` single-ingress), `:8889` is cleanly disabled and hardware LAN outputs report unavailable while browser Web Audio + Demo Synth + Local Folder + GCS library operate at full fidelity.
- **`FROM scratch` Multi-Stage Container (Adapted from `shelfbox/Dockerfile`):**
  - Builder stage: `golang:1.26-alpine` (`CGO_ENABLED=0 GOOS=linux GOARCH=${TARGETARCH} go build -trimpath -ldflags="-s -w"`).
  - Runtime stage (pure browser/native-codec mode): `FROM scratch` with `/etc/ssl/certs/ca-certificates.crt`, `/usr/share/zoneinfo`, `/app/djayjay`, `--chown=65532:65532 /data /cache /tmp`, `USER 65532:65532` (Cloud Run & K8s `readOnlyRootFilesystem: true` ready; image `< 35 MB`).
  - Transcode-enabled variant (optional `transcode` image flavor for WMA/OGG/AIFF or live MP3 relay): `gcr.io/distroless/static-debian12:nonroot` or minimal `alpine` copying static `ffmpeg` binary (`65532:65532`), failing gracefully to native-only mode if `DJAYJAY_FFMPEG_BIN` is absent.

---

## 4. Performance Architecture (`CGO_ENABLED=0` Go Single Binary)

| Layer | `music-studio` (Python 3.12) | `DJayJay SoundHub` (Go 1.26 Target) | Target Gain |
| :--- | :--- | :--- | :--- |
| **Binary & Startup** | Python 3.12 + `pip` (`pychromecast`) + `server.py` preloading summary & LFM index | Static `CGO_ENABLED=0` Go binary (`~25–35 MB`); `<15 ms` cold start for Cloud Run scale-to-zero; explicit `http.Server` timeouts (`ReadHeaderTimeout: 5s`, `IdleTimeout: 120s`). | **>20× smaller image**, instant cold start, Slowloris immunity. |
| **Embedded Static Assets** | Runtime `rglob()` hashing + per-request `gzip.compress(level=4)` for JSON | `//go:embed web/static` hashed **once at boot** (`sha256[:8]` manifest + `<meta name="asset-v">`), gzip-compressed **once at boot** into immutable byte slices (`>1 KiB`), served with zero allocations + `ETag` `304` + `max-age=31536000, immutable`. | **Zero disk I/O** and **zero gzip CPU** on static serving. |
| **SQLite WAL + FTS5** | Separate `music_catalog.sqlite` (RO) + `catalog_search.sqlite` (FTS5) + `dj_analysis.sqlite` + `peaks.sqlite` + ~200 MiB Python RAM dicts | Unified `modernc.org/sqlite` (`v1.64.0`) WAL DBs (`PRAGMA journal_mode=WAL; synchronous=NORMAL; busy_timeout=5000; mmap_size=67108864; cache_size=-32000`): dedicated read pool (`SetMaxOpenConns(NumCPU)`) + serialized writer pool (`SetMaxOpenConns(1)`). FTS5 `unicode61 remove_diacritics 2` joined directly in SQL with BPM/Camelot/playable filters. | **`<5 ms` search** at 100k+ tracks, **zero `SQLITE_BUSY`**, **~200 MiB RAM saved**. |
| **Zero-Copy Range `206` Streaming** | Python `open()` + 64 KiB `read`/`wfile.write` loop | `http.ServeContent(w, r, name, modTime, file)` backed by `*os.File` from `os.Root`: handles `Range`, `If-Range`, `416`, `ETag`, `HEAD`, and OS `sendfile(2)` zero-copy transfer. | Kernel-space socket transfer, minimal Go heap pressure. |
| **Concurrent Audio Tag Scanner** | Offline external Python pre-builder (`music_catalog.sqlite` baked out-of-band) | `internal/scanner`: bounded `errgroup` worker pool (`NumCPU`) walking `DJAYJAY_MEDIA_ROOT` (or GCS prefix), skipping unchanged files via `(size, mtime_ns)`, pure-Go tag parser (ID3v1/v2, MP4 atoms, FLAC Vorbis, OGG, WAV), batched 500-row SQLite transactions + incremental FTS5 sync. | Self-contained 100k-track scan in seconds without external `ffprobe` spawns. |
| **Bounded LRU Disk Cache** | `iterdir()` + `stat()` directory scan on every cache miss/eviction (`synack_source.py`) | In-memory `O(1)` doubly-linked list + map initialized once at boot from `DJAYJAY_CACHE_DIR`, **`singleflight.Group`** (`golang.org/x/sync/singleflight`) deduplicating concurrent track fetches/transcodes, active-deck/output pinning (`deck_a`, `deck_b`, `sonos`, `cast`), `syscall.Statfs` `DJAYJAY_CACHE_MIN_FREE_GIB` returning `507`. | `O(1)` eviction, zero duplicate SSH/GCS/FFmpeg stampedes. |

---

## 5. Recommended Refinements to the Go / HTTP Shared Interface Contract

While auditing `music-studio/`, the following concrete edge cases and contract mismatches were observed and should be resolved in SoundHub's shared Go/HTTP contract:

1. **Unify SSE Event Names & Initial Replay IDs (`events.py` vs `api.js`):**
   - *Observed defect:* `events.py` restricts `EVENT_TYPES` to `{"warmup", "outputs", "relay", "cache", "error"}`, whereas `api.js` listens to `['status', 'outputs', 'relay', 'lfm', 'sky', 'warmup', 'ip_drift', 'ping']`. Initial snapshot replay on connect also omits `id:`.
   - *Refinement:* Standardize on `EVENT_TYPES = {warmup, scan, outputs, relay, cache, ip_drift, error}`, emit monotonically increasing `id:` on all frames (including initial snapshot), and support `Last-Event-ID` cleanly.
2. **Eliminate Hardcoded `/music/` URL Prefix (`server.py:1621`, `api.js:21`):**
   - *Observed defect:* `_handle_track_stream_info` returns `f"/music/api/audio/{track_id}?transcode=..."`, and `api.js` hardcodes `/music/` detection.
   - *Refinement:* Return relative or `DJAYJAY_BASE_PATH`-prefixed paths (`./api/audio/{id}?transcode=...`) and inject `<meta name="base-path" content="/">` at boot so reverse proxies at `/`, `/dj/`, or `/soundhub/` work identically.
3. **Never Hold Router Mutex Across Network I/O (`output_router.py:455,530`):**
   - *Observed defect:* `OutputRouter.select()` (`live_relay`) and `_advance_auto_queue_if_needed()` hold `self._lock` while calling `relay.start()`, `sonos.play_uri()` SOAP, and `cast.play_uri()` TCP. A slow/offline speaker stalls `GET /api/outputs` and Panic Mute `POST /api/outputs/stop`.
   - *Refinement:* Use an optimistic transition generation counter in Go `outputs.Router`: capture state & release lock before SOAP/Cast network I/O, re-acquire lock to commit only if generation matches (if `stop(panic=true)` incremented generation mid-flight, abort/stop the late speaker).
4. **Canonicalize `ClassifyFormat` Single Source of Truth (`synack_source.py` vs `catalog_bridge.py`):**
   - *Observed defect:* `synack_source.py` classifies `MP4` as `native` and checks `.m4p` on `rel_path`, whereas `catalog_bridge.py` omits `MP4` from `_NATIVE_FORMATS` (routing it to `transcode_mp3`) and ignores `rel_path` suffix when `format` is populated.
   - *Refinement:* Define a single `media.ClassifyFormat(format, relPath)` function returning `native | transcode_mp3 | drm_m4p | missing` (`MP3, M4A, MP4, AAC, WAV, FLAC -> native`; `WMA, OGG, AIFF, AIF -> transcode_mp3`; `M4P or *.m4p -> drm_m4p`) shared by scanner, catalog API, stream server, and set planner.
5. **Typed Error Mapping & Strict `X-Relay-Seq` (`server.py:2376`, `relay.py:224`):**
   - *Observed defect:* `server.py` guesses `404` vs `409` from `"session" in str(exc).lower()`, and `relay.py` silently returns `0` (`204`) on stale `seq <= last_seq`.
   - *Refinement:* Use Go sentinel errors (`ErrRelayNotFound` -> `404`, `ErrRelaySeqStale` -> `409`, `ErrRelayTooLarge` -> `413`, `ErrDRMBlocked` -> `422`, `ErrDiskFull` -> `507`) and enforce monotonic `X-Relay-Seq`.
6. **Prevent `AnalysisStore` Write-on-GET Amplification (`analysis_store.py:390`):**
   - *Observed defect:* `GET /api/dj/peaks/{id}` executes a synchronous SQLite `UPDATE` + `commit()` on every waveform read while holding a global lock.
   - *Refinement:* Buffer peak LRU access timestamps in memory and flush periodically (e.g., every 30s or on shutdown) so `GET /api/dj/peaks/{id}` executes purely on the read-only SQLite pool.
7. **Tokenized Track Streams Should Use `Cache-Control: private, no-store` (`stream_server.py:272`):**
   - *Observed defect:* `stream_server.py` sends `Cache-Control: private, max-age=3600` on `/stream/track/{token}/...` (which exposes a capability token in URLs).
   - *Refinement:* Send `Cache-Control: private, no-store` on tokenized `/stream/*` URLs (while keeping `ETag` + `Accept-Ranges: bytes` for Range seeks) so intermediate caches never retain capability-URL responses.
8. **Cap All Catalog Queries in SQL & Replace Legacy `/api/lacie` / `/api/lfm/*`:**
   - *Observed defect:* `server.py:2566` executes an unbounded `SELECT * FROM tracks` when LFM filters are active.
   - *Refinement:* Execute FTS5 + BPM + Camelot + Crate + Playable filters in a single bounded SQL query (`LIMIT`/`OFFSET` inside SQLite), drop `/api/lacie` & `/api/lfm/*` endpoints, and expose clean OSS `/api/crates`, `/api/crates/{id}/tracks`, `/api/scanner/status`, and `/api/scanner/rescan` routes.
9. **Require Non-Empty `Origin` or `Sec-Fetch-Site` for Cookie-Authenticated Mutations (`security.py:322`):**
   - *Observed defect:* `check_same_origin` allows `POST`/`PUT`/`DELETE` when both headers are omitted.
   - *Refinement:* Enforce `Sec-Fetch-Site` (`same-origin`/`none`) OR matching `Origin` on all mutations authenticated via cookies (or `none` mode in browser); exempt only explicit `Authorization: Bearer` API clients.
10. **Graceful Single-Port Cloud Run Mode (`DJAYJAY_STREAM_PORT=0`):**
    - *Refinement:* Allow disabling the `:8889` stream listener cleanly (`DJAYJAY_STREAM_PORT=0` or Cloud Run `$PORT` single-port mode) and return `"stream_server_enabled": false` on `/healthz` instead of `null`.
