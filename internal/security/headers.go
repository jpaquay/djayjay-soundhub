package security

import (
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"strings"
)

// CSPPolicy is the strict air-gapped Content-Security-Policy applied to all local/self-hosted responses.
const CSPPolicy = "default-src 'self'; script-src 'self'; worker-src 'self'; style-src 'self'; style-src-attr 'none'; img-src 'self' data: blob:; media-src 'self' blob:; connect-src 'self'; font-src 'self'; object-src 'none'; base-uri 'self'; frame-ancestors 'none'; form-action 'self'"

// CSPPolicyAnalytics extends CSPPolicy strictly for first-party *.netdev.be / *.paquay.org GA4 beacons.
const CSPPolicyAnalytics = "default-src 'self'; script-src 'self' https://www.googletagmanager.com; worker-src 'self'; style-src 'self'; style-src-attr 'none'; img-src 'self' data: blob: https://www.google-analytics.com https://*.google-analytics.com https://*.googletagmanager.com; media-src 'self' blob:; connect-src 'self' https://www.google-analytics.com https://*.google-analytics.com https://analytics.google.com https://*.analytics.google.com https://www.googletagmanager.com https://*.googletagmanager.com; font-src 'self'; object-src 'none'; base-uri 'self'; frame-ancestors 'none'; form-action 'self'"

// IsAnalyticsEstateHost reports whether hostOrURL belongs to the netdev.be or paquay.org estate.
func IsAnalyticsEstateHost(hostOrURL string) bool {
	s := strings.TrimSpace(hostOrURL)
	if s == "" {
		return false
	}
	host := s
	if strings.Contains(s, "://") {
		u, err := url.Parse(s)
		if err != nil || u.Host == "" {
			return false
		}
		host = u.Host
	}
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	return host == "netdev.be" || strings.HasSuffix(host, ".netdev.be") ||
		host == "paquay.org" || strings.HasSuffix(host, ".paquay.org")
}

// SetSecurityHeadersWithOptions writes standard defensive HTTP headers onto w.
func SetSecurityHeadersWithOptions(w http.ResponseWriter, isHTTPS bool, allowAnalytics bool) {
	h := w.Header()
	if allowAnalytics {
		h.Set("Content-Security-Policy", CSPPolicyAnalytics)
	} else {
		h.Set("Content-Security-Policy", CSPPolicy)
	}
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Cross-Origin-Opener-Policy", "same-origin-allow-popups")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Referrer-Policy", "same-origin")
	h.Set("Permissions-Policy", "camera=(), microphone=(self), geolocation=(), midi=(self), speaker-selection=(self)")
	if isHTTPS {
		h.Set("Strict-Transport-Security", "max-age=63072000; includeSubDomains; preload")
	}
}

// SetSecurityHeaders writes strict air-gapped defensive HTTP headers onto w.
func SetSecurityHeaders(w http.ResponseWriter, isHTTPS bool) {
	SetSecurityHeadersWithOptions(w, isHTTPS, false)
}

// SecurityHeadersMiddlewareWithOptions applies strict CSP (plus scoped GA4 on estate hosts) and security headers.
func SecurityHeadersMiddlewareWithOptions(next http.Handler, isHTTPS bool, allowAnalytics bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		useAnalytics := allowAnalytics || IsAnalyticsEstateHost(r.Host)
		SetSecurityHeadersWithOptions(w, isHTTPS || r.TLS != nil, useAnalytics)
		next.ServeHTTP(w, r)
	})
}

// SecurityHeadersMiddleware applies strict air-gapped CSP and security headers to every response.
func SecurityHeadersMiddleware(next http.Handler, isHTTPS bool) http.Handler {
	return SecurityHeadersMiddlewareWithOptions(next, isHTTPS, false)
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
