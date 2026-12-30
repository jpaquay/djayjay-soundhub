package security

import (
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSecurityHeadersAndWriteJSONError(t *testing.T) {
	h := SecurityHeadersMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}), true)

	req := httptest.NewRequest(http.MethodGet, "https://example.com/", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if got := rec.Header().Get("Content-Security-Policy"); got != CSPPolicy {
		t.Fatalf("CSP = %q, want %q", got, CSPPolicy)
	}
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q", got)
	}
	if got := rec.Header().Get("X-Frame-Options"); got != "DENY" {
		t.Fatalf("X-Frame-Options = %q", got)
	}
	if got := rec.Header().Get("Cross-Origin-Opener-Policy"); got != "same-origin-allow-popups" {
		t.Fatalf("Cross-Origin-Opener-Policy = %q", got)
	}
	if got := rec.Header().Get("Cross-Origin-Resource-Policy"); got != "same-origin" {
		t.Fatalf("Cross-Origin-Resource-Policy = %q", got)
	}
	if got := rec.Header().Get("Referrer-Policy"); got != "same-origin" {
		t.Fatalf("Referrer-Policy = %q", got)
	}
	if got := rec.Header().Get("Permissions-Policy"); got != "camera=(), microphone=(self), geolocation=(), midi=(self), speaker-selection=(self)" {
		t.Fatalf("Permissions-Policy = %q", got)
	}
	if got := rec.Header().Get("Strict-Transport-Security"); got != "max-age=63072000; includeSubDomains; preload" {
		t.Fatalf("HSTS = %q, want max-age=63072000; includeSubDomains; preload", got)
	}

	// WriteJSONError must include CSP, preserve HSTS from middleware, and redact secrets.
	errMW := SecurityHeadersMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		WriteJSONError(w, http.StatusForbidden, "bad Bearer secret_tok_12345")
	}), true)
	errRec := httptest.NewRecorder()
	errMW.ServeHTTP(errRec, httptest.NewRequest(http.MethodPost, "http://example.com/api/crates", nil))
	if errRec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", errRec.Code)
	}
	if errRec.Header().Get("Content-Security-Policy") != CSPPolicy {
		t.Fatal("WriteJSONError missing CSP header")
	}
	if errRec.Header().Get("Strict-Transport-Security") != "max-age=63072000; includeSubDomains; preload" {
		t.Fatalf("WriteJSONError lost HSTS header: %q", errRec.Header().Get("Strict-Transport-Security"))
	}
	if errRec.Header().Get("X-Frame-Options") != "DENY" {
		t.Fatalf("WriteJSONError missing X-Frame-Options: %q", errRec.Header().Get("X-Frame-Options"))
	}
	if strings.Contains(errRec.Body.String(), "secret_tok_12345") {
		t.Fatalf("WriteJSONError leaked token: %s", errRec.Body.String())
	}
}

func TestAnalyticsEstateHostAndScopedCSP(t *testing.T) {
	positive := []string{
		"https://dj.netdev.be",
		"djay.netdev.be:443",
		"netdev.be",
		"jerome.paquay.org",
	}
	for _, host := range positive {
		if !IsAnalyticsEstateHost(host) {
			t.Fatalf("IsAnalyticsEstateHost(%q) = false, want true", host)
		}
	}

	negative := []string{
		"",
		"localhost:8888",
		"127.0.0.1:8888",
		"evil-netdev.be",
		"example.com",
	}
	for _, host := range negative {
		if IsAnalyticsEstateHost(host) {
			t.Fatalf("IsAnalyticsEstateHost(%q) = true, want false", host)
		}
	}

	mw := SecurityHeadersMiddlewareWithOptions(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}), false, false)

	estateReq := httptest.NewRequest(http.MethodGet, "https://dj.netdev.be/", nil)
	estateRec := httptest.NewRecorder()
	mw.ServeHTTP(estateRec, estateReq)
	if got := estateRec.Header().Get("Content-Security-Policy"); got != CSPPolicyAnalytics {
		t.Fatalf("estate CSP = %q, want %q", got, CSPPolicyAnalytics)
	}

	localReq := httptest.NewRequest(http.MethodGet, "http://localhost:8888/", nil)
	localRec := httptest.NewRecorder()
	mw.ServeHTTP(localRec, localReq)
	if got := localRec.Header().Get("Content-Security-Policy"); got != CSPPolicy {
		t.Fatalf("local CSP = %q, want %q", got, CSPPolicy)
	}
}

func TestCSRFMiddleware(t *testing.T) {
	_, proxyNet, _ := net.ParseCIDR("127.0.0.1/32")
	mw := CSRFMiddleware([]*net.IPNet{proxyNet})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	cases := []struct {
		name     string
		method   string
		remote   string
		host     string
		headers  map[string]string
		cookie   bool
		wantCode int
	}{
		{
			name:     "get_allowed",
			method:   http.MethodGet,
			remote:   "192.0.2.50:1234",
			host:     "soundhub.example.com",
			wantCode: http.StatusNoContent,
		},
		{
			name:   "cross_site_blocked",
			method: http.MethodPost,
			remote: "192.0.2.50:1234",
			host:   "soundhub.example.com",
			headers: map[string]string{
				"Sec-Fetch-Site": "cross-site",
			},
			wantCode: http.StatusForbidden,
		},
		{
			name:   "same_origin_and_host_match_allowed",
			method: http.MethodPost,
			remote: "192.0.2.50:1234",
			host:   "soundhub.example.com",
			headers: map[string]string{
				"Sec-Fetch-Site": "same-origin",
				"Origin":         "http://soundhub.example.com",
			},
			cookie:   true,
			wantCode: http.StatusNoContent,
		},
		{
			name:   "origin_mismatch_blocked",
			method: http.MethodDelete,
			remote: "192.0.2.50:1234",
			host:   "soundhub.example.com",
			headers: map[string]string{
				"Sec-Fetch-Site": "same-origin",
				"Origin":         "https://evil.example.net",
			},
			wantCode: http.StatusForbidden,
		},
		{
			name:     "cookie_mutation_missing_headers_blocked",
			method:   http.MethodPost,
			remote:   "192.0.2.50:1234",
			host:     "soundhub.example.com",
			cookie:   true,
			wantCode: http.StatusForbidden,
		},
		{
			name:     "non_cookie_api_mutation_missing_headers_allowed",
			method:   http.MethodPost,
			remote:   "192.0.2.50:1234",
			host:     "soundhub.example.com",
			cookie:   false,
			wantCode: http.StatusNoContent,
		},
		{
			name:   "trusted_proxy_forwarded_https_honored",
			method: http.MethodPost,
			remote: "127.0.0.1:4567",
			host:   "127.0.0.1:8888",
			headers: map[string]string{
				"Sec-Fetch-Site":    "same-origin",
				"Origin":            "https://soundhub.example.com",
				"X-Forwarded-Proto": "https",
				"X-Forwarded-Host":  "soundhub.example.com",
			},
			cookie:   true,
			wantCode: http.StatusNoContent,
		},
		{
			name:   "untrusted_proxy_forwarded_headers_ignored",
			method: http.MethodPost,
			remote: "192.0.2.50:4567",
			host:   "127.0.0.1:8888",
			headers: map[string]string{
				"Sec-Fetch-Site":    "same-origin",
				"Origin":            "https://soundhub.example.com",
				"X-Forwarded-Proto": "https",
				"X-Forwarded-Host":  "soundhub.example.com",
			},
			cookie:   true,
			wantCode: http.StatusForbidden,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, "http://"+tc.host+"/api/crates", nil)
			req.RemoteAddr = tc.remote
			req.Host = tc.host
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			if tc.cookie {
				req.AddCookie(&http.Cookie{Name: "djayjay_session", Value: "abc"})
			}
			rec := httptest.NewRecorder()
			mw.ServeHTTP(rec, req)
			if rec.Code != tc.wantCode {
				t.Fatalf("status = %d, want %d (body=%s)", rec.Code, tc.wantCode, rec.Body.String())
			}
		})
	}
}

func TestCSRFMiddlewareWithBaseCloudRunGFE(t *testing.T) {
	_, loopbackNet, _ := net.ParseCIDR("127.0.0.1/32")
	mw := CSRFMiddlewareWithBase([]*net.IPNet{loopbackNet}, "https://djay.netdev.be")(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}),
	)

	cases := []struct {
		name     string
		origin   string
		host     string
		remote   string
		wantCode int
	}{
		{
			name:     "cloud_run_gfe_https_origin_allowed",
			origin:   "https://djay.netdev.be",
			host:     "djay.netdev.be",
			remote:   "169.254.1.2:44300",
			wantCode: http.StatusNoContent,
		},
		{
			name:     "cloud_run_gfe_http_downgrade_blocked",
			origin:   "http://djay.netdev.be",
			host:     "djay.netdev.be",
			remote:   "169.254.1.2:44300",
			wantCode: http.StatusForbidden,
		},
		{
			name:     "cloud_run_gfe_evil_origin_blocked",
			origin:   "https://evil.example.net",
			host:     "djay.netdev.be",
			remote:   "169.254.1.2:44300",
			wantCode: http.StatusForbidden,
		},
		{
			name:     "loopback_http_audit_allowed_even_with_https_public_base",
			origin:   "http://127.0.0.1:18889",
			host:     "127.0.0.1:18889",
			remote:   "127.0.0.1:54321",
			wantCode: http.StatusNoContent,
		},
		{
			name:     "localhost_http_audit_allowed_even_with_https_public_base",
			origin:   "http://localhost:8888",
			host:     "localhost:8888",
			remote:   "127.0.0.1:54321",
			wantCode: http.StatusNoContent,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "http://"+tc.host+"/api/crates", nil)
			req.TLS = nil
			req.RemoteAddr = tc.remote
			req.Host = tc.host
			req.Header.Set("Origin", tc.origin)
			req.Header.Set("Sec-Fetch-Site", "same-origin")
			if !strings.HasPrefix(tc.host, "127.0.0.1") && !strings.HasPrefix(tc.host, "localhost") {
				req.Header.Set("X-Forwarded-Proto", "https")
			}
			req.AddCookie(&http.Cookie{Name: "djayjay_session", Value: "abc"})
			rec := httptest.NewRecorder()
			mw.ServeHTTP(rec, req)
			if rec.Code != tc.wantCode {
				t.Fatalf("status = %d, want %d (body=%s)", rec.Code, tc.wantCode, rec.Body.String())
			}
		})
	}
}

func TestRateLimiterBoundsAndTTL(t *testing.T) {
	now := time.Unix(1000, 0)
	rl := NewRateLimiter(1, 2, 3, 10*time.Second, nil)
	rl.now = func() time.Time { return now }

	if !rl.Allow("192.0.2.1") || !rl.Allow("192.0.2.1") {
		t.Fatal("expected burst of 2 to succeed")
	}
	if rl.Allow("192.0.2.1") {
		t.Fatal("expected 3rd request in same second to be rate limited")
	}

	// Capacity bounded at maxEntries=3.
	rl.Allow("192.0.2.2")
	rl.Allow("192.0.2.3")
	rl.Allow("192.0.2.4")
	if rl.Len() != 3 {
		t.Fatalf("Len() = %d, want 3", rl.Len())
	}

	// Advance past TTL -> entries evicted on next Allow.
	now = now.Add(15 * time.Second)
	rl.Allow("192.0.2.5")
	if rl.Len() != 1 {
		t.Fatalf("Len() after TTL = %d, want 1", rl.Len())
	}
}

func TestRedactTokensAndSanitizeError(t *testing.T) {
	in := "Authorization: Bearer abcDEF123_456 jwt=eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjMifQ.sig123 " +
		"https://host/stream/track/tok98765/42.mp3 https://host/stream/live/livetok123.mp3 " +
		"https://host/cb?token=secret123&ok=1\n\t"
	out := RedactTokens(in)
	for _, secret := range []string{"abcDEF123_456", "eyJhbGciOiJIUzI1NiJ9", "tok98765", "livetok123", "secret123"} {
		if strings.Contains(out, secret) {
			t.Fatalf("RedactTokens left secret %q in %q", secret, out)
		}
	}
	if !strings.Contains(out, "/stream/track/[REDACTED]/42.mp3") {
		t.Fatalf("unexpected track redaction: %q", out)
	}
	if !strings.Contains(out, "/stream/live/[REDACTED].mp3") {
		t.Fatalf("unexpected live redaction: %q", out)
	}
	if !strings.Contains(out, "ok=1") {
		t.Fatalf("non-secret param lost: %q", out)
	}
	if RedactTokens(out) != out {
		t.Fatalf("RedactTokens not idempotent: %q vs %q", out, RedactTokens(out))
	}

	sanitized := SanitizeError(errors.New("fail\nBearer mysecret12345"), 20)
	if strings.Contains(sanitized, "\n") || strings.Contains(sanitized, "mysecret12345") || len(sanitized) > 20 {
		t.Fatalf("unexpected SanitizeError output: %q", sanitized)
	}
}

func TestSafeRelPathAndOpenRootRead(t *testing.T) {
	badPaths := []string{
		"",
		".",
		"..",
		"/etc/passwd",
		"../secret",
		"a/../../b",
		"a\\b",
		"a\x00b",
		"-rf",
		"dir/-option.mp3",
		"a//b",
		"a/",
		"C:foo",
	}
	for _, p := range badPaths {
		if _, err := SafeRelPath(p); err == nil {
			t.Fatalf("SafeRelPath(%q) succeeded, want error", p)
		}
	}

	good, err := SafeRelPath("Artist/Album/01 Track.mp3")
	if err != nil || good != "Artist/Album/01 Track.mp3" {
		t.Fatalf("SafeRelPath valid failed: %q, %v", good, err)
	}

	root := t.TempDir()
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "secret.txt")
	if err := os.WriteFile(outsideFile, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "sub", "song.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(root, "escape.txt")); err != nil {
		t.Fatal(err)
	}

	f, err := OpenRootRead(root, "sub/song.txt")
	if err != nil {
		t.Fatalf("OpenRootRead valid failed: %v", err)
	}
	b, _ := io.ReadAll(f)
	_ = f.Close()
	if string(b) != "hello" {
		t.Fatalf("read = %q, want hello", string(b))
	}

	if f, err := OpenRootRead(root, "escape.txt"); err == nil {
		_ = f.Close()
		t.Fatal("OpenRootRead allowed symlink escape outside root")
	}
}

func TestSSRFGuards(t *testing.T) {
	if IsPrivateLANIP(net.ParseIP("192.0.2.1")) {
		// 192.0.2.0/24 is TEST-NET, not RFC1918.
		t.Fatal("TEST-NET should not be RFC1918")
	}
	if !IsPrivateLANIP(net.ParseIP("10.20.30.40")) {
		t.Fatal("10/8 should be private LAN")
	}
	if !IsPrivateLANIP(net.ParseIP("172.16.5.4")) {
		t.Fatal("172.16/12 should be private LAN")
	}
	if IsPrivateLANIP(net.ParseIP("169.254.169.254")) {
		t.Fatal("cloud metadata 169.254.169.254 must return false")
	}
	if IsPrivateLANIP(net.ParseIP("127.0.0.1")) {
		t.Fatal("loopback must return false")
	}

	if err := ValidateDialAddress("169.254.169.254:80", true); err == nil {
		t.Fatal("metadata IP must be blocked even with allowLAN=true")
	}
	if err := ValidateDialAddress("127.0.0.1:8080", true); err == nil {
		t.Fatal("loopback must be blocked even with allowLAN=true")
	}
	if err := ValidateDialAddress("10.1.2.3:1400", false); err == nil {
		t.Fatal("private LAN IP must be blocked when allowLAN=false")
	}
	if err := ValidateDialAddress("10.1.2.3:1400", true); err != nil {
		t.Fatalf("private LAN IP should be allowed when allowLAN=true: %v", err)
	}
	if err := ValidateDialAddress("198.51.100.10:443", false); err != nil {
		t.Fatalf("public IP should be allowed when allowLAN=false: %v", err)
	}
}

func FuzzRedactTokens(f *testing.F) {
	f.Add("Bearer abcdefgh12345")
	f.Add("eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.sig")
	f.Add("https://example.com/stream/track/mysecrettok/123.mp3?token=abc")
	f.Add("https://example.com/stream/live/livetok.mp3")
	f.Add("Bearer [REDACTED] /stream/track/[REDACTED]/1.mp3 /stream/live/[REDACTED].mp3?token=[REDACTED_JWT]")
	f.Add("?access_token=abc&refresh_token=def&x-goog-signature=ghi#frag")
	f.Fuzz(func(t *testing.T, s string) {
		once := RedactTokens(s)
		twice := RedactTokens(once)
		if once != twice {
			t.Fatalf("RedactTokens not idempotent: input=%q once=%q twice=%q", s, once, twice)
		}
	})
}

func FuzzSafeRelPath(f *testing.F) {
	f.Add("artist/album/track.mp3")
	f.Add("../etc/passwd")
	f.Add("/abs/path")
	f.Add("a\\b")
	f.Add("-flag")
	f.Add("a\x00b")
	f.Add("a/b/../../c")
	f.Add("C:Windows/System32")
	f.Add("artist/track/")
	f.Fuzz(func(t *testing.T, p string) {
		clean, err := SafeRelPath(p)
		if err != nil {
			return
		}
		if clean == "" || clean == "." || clean == ".." || strings.HasPrefix(clean, "/") || strings.Contains(clean, "\\") || strings.HasPrefix(clean, "-") {
			t.Fatalf("SafeRelPath accepted unsafe path %q -> %q", p, clean)
		}
	})
}
