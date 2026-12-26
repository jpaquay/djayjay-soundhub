package security

import (
	"encoding/json"
	"net/http"
)

// CSPPolicy is the strict air-gapped Content-Security-Policy applied to all responses.
const CSPPolicy = "default-src 'self'; script-src 'self'; worker-src 'self'; style-src 'self'; style-src-attr 'none'; img-src 'self' data: blob:; media-src 'self' blob:; connect-src 'self'; font-src 'self'; object-src 'none'; base-uri 'self'; frame-ancestors 'none'; form-action 'self'"

// SetSecurityHeaders writes standard defensive HTTP headers onto w.
func SetSecurityHeaders(w http.ResponseWriter, isHTTPS bool) {
	h := w.Header()
	h.Set("Content-Security-Policy", CSPPolicy)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Cross-Origin-Opener-Policy", "same-origin-allow-popups")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Referrer-Policy", "same-origin")
	h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), midi=(self), speaker-selection=(self)")
	if isHTTPS {
		h.Set("Strict-Transport-Security", "max-age=63072000; includeSubDomains; preload")
	}
}

// SecurityHeadersMiddleware applies strict CSP and security headers to every response.
func SecurityHeadersMiddleware(next http.Handler, isHTTPS bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		SetSecurityHeaders(w, isHTTPS || r.TLS != nil)
		next.ServeHTTP(w, r)
	})
}

// WriteJSONError writes a JSON error payload with full security headers and token redaction.
func WriteJSONError(w http.ResponseWriter, status int, msg string) {
	SetSecurityHeaders(w, false)
	h := w.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{
		"error": sanitizeString(msg, 256),
	})
}
