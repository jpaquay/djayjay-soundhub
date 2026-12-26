# Security Policy

We take the security of **DJayJay SoundHub (by netdev)** seriously. This document describes the security architecture, supported versions, and how to report vulnerabilities responsibly.

---

## Supported Versions

| Branch / Version | Supported |
| :--- | :---: |
| `main` (latest) | Yes |
| Older commits / tags | No |

---

## Security Baseline & Guardrails

- **Fail-Closed Authentication:** Binding to a non-loopback address with `DJAYJAY_AUTH_MODE=none` is rejected at startup unless `DJAYJAY_ALLOW_PUBLIC_DEMO=true` (strict read-only demo mode) is explicitly set. Production deployments support Google OAuth 2.0 (PKCE S256 + AES-256-GCM encrypted `HttpOnly; SameSite=Lax` cookies), Cloud IAP (ES256 JWT verification with cached JWKs), Bearer tokens, and trusted-proxy Tailscale headers.
- **Strict Air-Gapped CSP & Zero-XSS UI:** Every HTTP response—including error payloads—emits `default-src 'self'; script-src 'self'; worker-src 'self'; style-src 'self'; style-src-attr 'none'; img-src 'self' data: blob:; media-src 'self' blob:; connect-src 'self'; font-src 'self'; object-src 'none'; base-uri 'self'; frame-ancestors 'none'; form-action 'self'`. The frontend contains zero `innerHTML`, `eval`, inline scripts, or inline `style` attributes.
- **CSRF & Trusted-Proxy Isolation:** Mutating endpoints enforce `Sec-Fetch-Site` and `Origin`/`Host` parity; `X-Forwarded-*` headers are accepted strictly from CIDRs listed in `DJAYJAY_TRUSTED_PROXIES`.
- **Root-Confined Media & SSRF Guards:** Local media and artwork paths are validated lexically and opened via Go `os.OpenRoot` (`openat2` / component-wise confinement). Optional Sonos/Cast outbound dialing validates private-LAN allowlists at socket creation (`net.Dialer.Control`) and blocks cloud metadata / loopback targets.
- **Dual-Port Stream Isolation:** When enabled (`DJAYJAY_STREAM_PORT=8889`), hardware speakers receive only short-lived CSPRNG-signed capability URLs (`/stream/track/{token}/...`, `/stream/live/{token}.mp3`) and receive `404` on every control-plane route.
- **Container Hardening:** Multi-stage `scratch` and `alpine` images run as non-root `65532:65532` with `readOnlyRootFilesystem: true` and `capabilities.drop: ["ALL"]`.

---

## Reporting a Vulnerability

If you discover a security vulnerability in this repository:

1. **Do NOT open a public GitHub issue.**
2. Report it privately using GitHub Private Vulnerability Reporting:  
   https://github.com/jpaquay/djayjay-soundhub/security/advisories/new
3. Alternatively, contact **Jerome CG Paquay (`@jpaquay`)** via [web3.netdev.be](https://web3.netdev.be/).
4. Include:
   - Description of the vulnerability and potential impact.
   - Minimal reproduction steps or Proof-of-Concept (PoC).
   - Suggested remediation, if known.

---

## Disclosure Policy

- **Acknowledgement:** Within **48 hours**.
- **Remediation:** Confirmed vulnerabilities are prioritized and fixed on `main`.
- **Coordination:** Please allow reasonable time for remediation before public disclosure.
