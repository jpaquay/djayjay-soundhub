package security

import (
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
)

// CSRFMiddleware enforces Sec-Fetch-Site and Origin/Host parity on mutating HTTP requests.
// X-Forwarded-* headers are trusted strictly when r.RemoteAddr matches trustedProxies.
// For cookie-authenticated mutations, if BOTH Sec-Fetch-Site and Origin are absent, the request is rejected.
func CSRFMiddleware(trustedProxies []*net.IPNet) func(http.Handler) http.Handler {
	return CSRFMiddlewareWithBase(trustedProxies, "")
}

// CSRFMiddlewareWithBase behaves like CSRFMiddleware and additionally treats publicBaseURL
// starting with "https://" as an HTTPS origin expectation even when r.TLS == nil behind an
// external frontend such as Cloud Run GFE.
func CSRFMiddlewareWithBase(trustedProxies []*net.IPNet, publicBaseURL string) func(http.Handler) http.Handler {
	baseIsHTTPS := strings.HasPrefix(strings.ToLower(strings.TrimSpace(publicBaseURL)), "https://")
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if isSafeMethod(r.Method) {
				next.ServeHTTP(w, r)
				return
			}

			secFetchSite := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")))
			origin := strings.TrimSpace(r.Header.Get("Origin"))

			if secFetchSite != "" {
				if secFetchSite != "same-origin" && secFetchSite != "none" {
					WriteJSONError(w, http.StatusForbidden, "cross-site request blocked")
					return
				}
			}

			if origin != "" {
				if !originMatchesRequestWithBase(r, origin, trustedProxies, baseIsHTTPS) {
					WriteJSONError(w, http.StatusForbidden, "origin mismatch")
					return
				}
			}

			if secFetchSite == "" && origin == "" && hasCookieHeader(r) {
				WriteJSONError(w, http.StatusForbidden, "missing origin or sec-fetch-site header")
				return
			}

			next.ServeHTTP(w, r)
		})
	}
}

// IsTrustedProxy reports whether remoteAddr belongs to one of trustedProxies.
func IsTrustedProxy(remoteAddr string, trustedProxies []*net.IPNet) bool {
	if len(trustedProxies) == 0 {
		return false
	}
	ip := parseRemoteIP(remoteAddr)
	if ip == nil {
		return false
	}
	for _, cidr := range trustedProxies {
		if cidr != nil && cidr.Contains(ip) {
			return true
		}
	}
	return false
}

// ClientIP resolves the client IP, honoring X-Forwarded-For only from trustedProxies.
func ClientIP(r *http.Request, trustedProxies []*net.IPNet) string {
	if IsTrustedProxy(r.RemoteAddr, trustedProxies) {
		if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
			parts := strings.Split(xff, ",")
			for i := len(parts) - 1; i >= 0; i-- {
				candidate := strings.TrimSpace(parts[i])
				if ip := net.ParseIP(candidate); ip != nil {
					if !ipInCIDRs(ip, trustedProxies) {
						return ip.String()
					}
				}
			}
			if first := net.ParseIP(strings.TrimSpace(parts[0])); first != nil {
				return first.String()
			}
		}
	}
	if ip := parseRemoteIP(r.RemoteAddr); ip != nil {
		return ip.String()
	}
	return "unknown"
}

// IsRequestHTTPS reports whether the request arrived over TLS or via HTTPS on a trusted proxy.
func IsRequestHTTPS(r *http.Request, trustedProxies []*net.IPNet) bool {
	if r.TLS != nil {
		return true
	}
	if !IsTrustedProxy(r.RemoteAddr, trustedProxies) {
		return false
	}
	proto := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto"))
	if idx := strings.Index(proto, ","); idx != -1 {
		proto = strings.TrimSpace(proto[:idx])
	}
	return strings.EqualFold(proto, "https")
}

func isSafeMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace:
		return true
	default:
		return false
	}
}

func hasCookieHeader(r *http.Request) bool {
	return len(r.Cookies()) > 0 || strings.TrimSpace(r.Header.Get("Cookie")) != ""
}

func originMatchesRequest(r *http.Request, rawOrigin string, trustedProxies []*net.IPNet) bool {
	return originMatchesRequestWithBase(r, rawOrigin, trustedProxies, false)
}

func originMatchesRequestWithBase(r *http.Request, rawOrigin string, trustedProxies []*net.IPNet, baseIsHTTPS bool) bool {
	if strings.EqualFold(rawOrigin, "null") {
		return false
	}
	u, err := url.Parse(rawOrigin)
	if err != nil || u.Host == "" {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return false
	}

	expectedHost := SanitizeHostHeader(r.Host)
	if IsTrustedProxy(r.RemoteAddr, trustedProxies) {
		if fwdHost := SanitizeHostHeader(r.Header.Get("X-Forwarded-Host")); fwdHost != "" {
			expectedHost = fwdHost
		}
	}
	if expectedHost == "" {
		return false
	}

	expectedScheme := "http"
	if IsRequestHTTPS(r, trustedProxies) || (baseIsHTTPS && !isLoopbackHost(expectedHost)) {
		expectedScheme = "https"
	}
	if scheme != expectedScheme {
		return false
	}

	return strings.EqualFold(normalizeHostPort(u.Host, scheme), normalizeHostPort(expectedHost, expectedScheme))
}

func isLoopbackHost(hostPort string) bool {
	host := strings.TrimSpace(hostPort)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// SanitizeHostHeader validates and returns the first host token from a Host or X-Forwarded-Host value.
func SanitizeHostHeader(raw string) string {
	clean := strings.TrimSpace(raw)
	if idx := strings.Index(clean, ","); idx != -1 {
		clean = strings.TrimSpace(clean[:idx])
	}
	if clean == "" || strings.ContainsAny(clean, " \t\r\n/@\\?#") {
		return ""
	}
	u, err := url.Parse("https://" + clean)
	if err != nil || u.Host != clean || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return ""
	}
	return clean
}

func normalizeHostPort(hostPort, scheme string) string {
	if h, p, err := net.SplitHostPort(hostPort); err == nil {
		if (scheme == "http" && p == "80") || (scheme == "https" && p == "443") {
			if strings.Contains(h, ":") {
				return "[" + h + "]"
			}
			return h
		}
		if strings.Contains(h, ":") {
			return "[" + h + "]:" + p
		}
		return h + ":" + p
	}
	return hostPort
}

func parseRemoteIP(remoteAddr string) net.IP {
	raw := strings.TrimSpace(remoteAddr)
	if raw == "" {
		return nil
	}
	if ap, err := netip.ParseAddrPort(raw); err == nil {
		return ap.Addr().Unmap().AsSlice()
	}
	if host, _, err := net.SplitHostPort(raw); err == nil {
		raw = host
	}
	raw = strings.Trim(raw, "[]")
	if addr, err := netip.ParseAddr(raw); err == nil {
		return addr.Unmap().AsSlice()
	}
	return net.ParseIP(raw)
}

func ipInCIDRs(ip net.IP, cidrs []*net.IPNet) bool {
	for _, cidr := range cidrs {
		if cidr != nil && cidr.Contains(ip) {
			return true
		}
	}
	return false
}
