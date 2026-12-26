# DJayJay SoundHub — Agentic Engineering Guide (`~/dev/Apps/djayjay-soundhub`)

| Field | Value |
| :--- | :--- |
| **Project / Module** | `djayjay-soundhub` · `github.com/jpaquay/djayjay-soundhub` |
| **Runtime & Build** | Go 1.26+ (`CGO_ENABLED=0`) · `modernc.org/sqlite` (FTS5) · Embedded `web/static` |
| **Git Author Identity** | Jerome CG Paquay (`@jpaquay`) · `jpaquay+github@gmail.com` |
| **Primary GCP Anchor** | `netdev.be` (`249334139336`) · Primary Region `europe-west1` (Belgium) |
| **Preferred AI Models** | `gemini-4-argon` (Reasoning/Coding) & `gemini-3.8-live-avatar` (Real-Time Avatar Synthesis) |

## 1. Security & Operational Guardrails
1. **Zero Hardcoded Secrets or Private Lab Infrastructure**: Resolve credentials via Google Cloud Secret Manager or runtime `DJAYJAY_*` environment variables. Never commit `.env`, `*.pem`, `*.key`, or private homelab hostnames, cluster names, or RFC1918 lab IP addresses anywhere in source, manifests, or docs.
2. **Fail-Closed Auth & Strict Path Containment**: Outside `DJAYJAY_ENV=local`, every mutation and hardware-routing endpoint must require verified authentication and same-origin checks. All local, SFTP, and GCS media paths must pass strict root containment before disk/network I/O.
3. **Pure-Go `CGO_ENABLED=0` Builds**: Keep all Go packages free of CGO dependencies (`modernc.org/sqlite` for FTS5, standard library + pure-Go deps) so static multi-arch containers build cleanly.
4. **Air-Gapped CSP & WCAG 2.2 AA Frontend**: Strictly `default-src 'self'; script-src 'self'; style-src 'self'; style-src-attr 'none'`. Zero inline `<script>`, zero inline `style=`, zero CSSOM `.style.*` writes, zero external font/icon CDNs, monochrome SVGs only, and `>=44px` (`>=48px` coarse) interactive hit targets.
5. **Container Hardening**: Every `Dockerfile` must use multi-stage builds, run as a non-root `USER`, support `readOnlyRootFilesystem: true`, and maintain a strict `.dockerignore`.
6. **3-Tier Documentation Standard**:
   - Overview & quickstart: [`README.md`](README.md)
   - Architecture review: [`docs/ARCHITECTURE_REVIEW.md`](docs/ARCHITECTURE_REVIEW.md)
   - Engineering learnings: [`docs/LEARNINGS.md`](docs/LEARNINGS.md)
   - Canonical agent instructions: [`AGENTS.md`](AGENTS.md) with relative symlinks `GEMINI.md -> AGENTS.md` and `CLAUDE.md -> AGENTS.md`.
