package auth

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jpaquay/djayjay-soundhub/internal/config"
	"github.com/jpaquay/djayjay-soundhub/internal/security"
)

const tokenSessionTTL = 24 * time.Hour

// Authenticator verifies incoming requests, protects read/mutation routes, and registers /auth/* endpoints.
type Authenticator interface {
	Mode() string
	Configured() bool
	Authenticate(r *http.Request) (*Principal, bool)
	RequireAuth(next http.Handler) http.Handler
	RequireUserMutation(next http.Handler) http.Handler
	RequirePlaybackMutation(next http.Handler) http.Handler
	RequireMutation(next http.Handler) http.Handler
	RegisterRoutes(mux *http.ServeMux)
}

type authenticator struct {
	cfg            *config.Config
	mode           string
	allowlist      emailAllowlist
	trustedProxies []*net.IPNet
	lanCIDRs       []*net.IPNet
	masterSecret   []byte
	sessionHMACKey []byte
	tokenDigest    [32]byte
	oauth          *GoogleOAuth
	iap            *IAPVerifier
	now            func() time.Time
}

// NewAuthenticator builds the configured Authenticator from cfg.
func NewAuthenticator(cfg *config.Config) (Authenticator, error) {
	if cfg == nil {
		return nil, errors.New("nil config")
	}
	cfg.Normalize()

	trustedProxies, err := config.ParseCIDRs(cfg.TrustedProxyCIDRs)
	if err != nil {
		return nil, fmt.Errorf("parse trusted proxies: %w", err)
	}
	lanCIDRs, err := config.ParseCIDRs(cfg.LANAllowedCIDRs)
	if err != nil {
		return nil, fmt.Errorf("parse lan CIDRs: %w", err)
	}
	masterSecret, err := resolveMasterSecret(cfg.SessionSecret)
	if err != nil {
		return nil, err
	}

	al := newEmailAllowlist(cfg.AllowedEmails, cfg.AllowedDomains)
	adminAl := newEmailAllowlist(cfg.AdminEmails, nil)
	a := &authenticator{
		cfg:            cfg,
		mode:           cfg.AuthMode,
		allowlist:      al,
		trustedProxies: trustedProxies,
		lanCIDRs:       lanCIDRs,
		masterSecret:   masterSecret,
		sessionHMACKey: DeriveSubkey(masterSecret, subkeyLabelSessionHMAC),
		now:            time.Now,
	}

	switch cfg.AuthMode {
	case "none":
		// No external auth components needed.
	case "token":
		if strings.TrimSpace(cfg.AuthToken) != "" {
			a.tokenDigest = sha256.Sum256([]byte(cfg.AuthToken))
		}
	case "google-oauth":
		oauth, err := NewGoogleOAuth(GoogleOAuthConfig{
			ClientID:        cfg.GoogleClientID,
			ClientSecret:    cfg.GoogleClientSecret,
			RedirectURL:     cfg.GoogleRedirectURL,
			PublicBaseURL:   cfg.PublicBaseURL,
			BasePath:        cfg.BasePath,
			AuthURL:         cfg.GoogleAuthURL,
			TokenURL:        cfg.GoogleTokenURL,
			UserInfoURL:     cfg.GoogleUserInfoURL,
			RevokeURL:       cfg.GoogleRevokeURL,
			MasterSecret:    masterSecret,
			Allowlist:       al,
			AdminAllowlist:  adminAl,
			AllowPublicDemo: cfg.AllowPublicDemo,
			TrustedProxies:  trustedProxies,
		})
		if err != nil {
			return nil, err
		}
		a.oauth = oauth
	case "iap":
		a.iap = NewIAPVerifier(IAPConfig{
			Audience:  cfg.IAPAudience,
			JWKsURL:   cfg.IAPJWKsURL,
			Allowlist: al,
		})
	case "tailscale":
		// Uses Tailscale-User-Login from trusted proxies + allowlist.
	default:
		return nil, fmt.Errorf("unsupported auth mode %q", cfg.AuthMode)
	}

	return a, nil
}

func (a *authenticator) Mode() string {
	return a.mode
}

func (a *authenticator) Configured() bool {
	switch a.mode {
	case "none":
		return config.IsLoopbackListenAddr(a.cfg.ListenAddr) || a.cfg.AllowPublicDemo
	case "token":
		return len(strings.TrimSpace(a.cfg.AuthToken)) >= 16
	case "google-oauth":
		return a.oauth != nil && a.oauth.Configured()
	case "iap":
		return a.iap != nil && a.iap.Configured()
	case "tailscale":
		return len(a.trustedProxies) > 0
	default:
		return false
	}
}

func (a *authenticator) Authenticate(r *http.Request) (*Principal, bool) {
	switch a.mode {
	case "none":
		if a.cfg.AllowPublicDemo {
			return &Principal{
				Subject:    "demo",
				Name:       "Public Demo",
				AuthMethod: "demo",
				IsAdmin:    false,
			}, true
		}
		if config.IsLoopbackListenAddr(a.cfg.ListenAddr) && a.cfg.Mode != "cloud" {
			return &Principal{
				Subject:    "local",
				Name:       "Local Booth",
				AuthMethod: "none",
				IsAdmin:    true,
			}, true
		}
		return nil, false

	case "token":
		return a.authenticateToken(r)

	case "google-oauth":
		if a.oauth == nil {
			return nil, false
		}
		return a.oauth.Authenticate(r)

	case "iap":
		if a.iap == nil {
			return nil, false
		}
		p, err := a.iap.VerifyRequest(r.Context(), r)
		if err != nil {
			return nil, false
		}
		return p, true

	case "tailscale":
		p, _ := a.authenticateTailscale(r)
		if p == nil {
			return nil, false
		}
		return p, true

	default:
		return nil, false
	}
}

// RequireAuth protects read endpoints. In AllowPublicDemo mode, unauthenticated reads
// receive a read-only demo Principal so the demo crate and catalog stay browsable.
func (a *authenticator) RequireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p, ok := a.Authenticate(r); ok {
			next.ServeHTTP(w, r.WithContext(ContextWithPrincipal(r.Context(), p)))
			return
		}
		if a.cfg.AllowPublicDemo {
			demo := &Principal{
				Subject:    "demo",
				Name:       "Public Demo",
				AuthMethod: "demo",
				IsAdmin:    false,
			}
			next.ServeHTTP(w, r.WithContext(ContextWithPrincipal(r.Context(), demo)))
			return
		}
		if a.mode == "iap" {
			if _, err := a.iap.VerifyRequest(r.Context(), r); errors.Is(err, ErrIAPUnauthorized) {
				security.WriteJSONError(w, http.StatusForbidden, "forbidden")
				return
			}
		}
		if a.mode == "tailscale" {
			if _, denied := a.authenticateTailscale(r); denied {
				security.WriteJSONError(w, http.StatusForbidden, "forbidden")
				return
			}
		}
		security.WriteJSONError(w, http.StatusUnauthorized, "authentication required")
	})
}

// RequireUserMutation protects user-scoped mutations (crates, analysis, peaks).
// Allows any authenticated non-demo user (or auth_mode=none on loopback when !AllowPublicDemo);
// rejects anonymous/demo visitors with 401 (or 403 in auth_mode=none).
func (a *authenticator) RequireUserMutation(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a.mode == "none" {
			if a.cfg.AllowPublicDemo {
				security.WriteJSONError(w, http.StatusForbidden, "public demo mode is read-only")
				return
			}
			if config.IsLoopbackListenAddr(a.cfg.ListenAddr) && a.cfg.Mode != "cloud" {
				p := &Principal{
					Subject:    "local",
					Name:       "Local Booth",
					AuthMethod: "none",
					IsAdmin:    true,
				}
				next.ServeHTTP(w, r.WithContext(ContextWithPrincipal(r.Context(), p)))
				return
			}
			security.WriteJSONError(w, http.StatusForbidden, "mutations disabled")
			return
		}

		p, ok := a.Authenticate(r)
		if !ok || p == nil || p.AuthMethod == "demo" || strings.TrimSpace(p.Subject) == "" {
			if a.mode == "iap" {
				if _, err := a.iap.VerifyRequest(r.Context(), r); errors.Is(err, ErrIAPUnauthorized) {
					security.WriteJSONError(w, http.StatusForbidden, "forbidden")
					return
				}
			}
			if a.mode == "tailscale" {
				if _, denied := a.authenticateTailscale(r); denied {
					security.WriteJSONError(w, http.StatusForbidden, "forbidden")
					return
				}
			}
			security.WriteJSONError(w, http.StatusUnauthorized, "authentication required for mutation")
			return
		}

		next.ServeHTTP(w, r.WithContext(ContextWithPrincipal(r.Context(), p)))
	})
}

// RequirePlaybackMutation protects playback/output routing endpoints (select, stop, volume,
// Sonos grouping, stream tokens, live relay). Allows authenticated admins, or — when
// DJAYJAY_ALLOW_LAN_PLAYBACK=true in non-cloud mode — trusted-proxy LAN/Tailnet callers
// (paired with server-level CSRF same-origin enforcement). Never grants admin privileges and
// fails closed (401/403) for public IPs, explicitly denied identities, or cloud mode.
func (a *authenticator) RequirePlaybackMutation(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, ok := a.Authenticate(r)
		if ok && p != nil && p.AuthMethod != "demo" && strings.TrimSpace(p.Subject) != "" {
			if p.IsAdmin || a.allowLANPlayback(r) {
				next.ServeHTTP(w, r.WithContext(ContextWithPrincipal(r.Context(), p)))
				return
			}
			security.WriteJSONError(w, http.StatusForbidden, "admin privileges required")
			return
		}

		// Respect explicit allowlist denials from IAP or Tailscale even on LAN.
		if a.mode == "iap" {
			if _, err := a.iap.VerifyRequest(r.Context(), r); errors.Is(err, ErrIAPUnauthorized) {
				security.WriteJSONError(w, http.StatusForbidden, "forbidden")
				return
			}
		}
		if a.mode == "tailscale" {
			if _, denied := a.authenticateTailscale(r); denied {
				security.WriteJSONError(w, http.StatusForbidden, "forbidden")
				return
			}
		}

		if a.allowLANPlayback(r) {
			lanPrincipal := &Principal{
				Subject:    "lan-booth",
				Name:       "LAN Booth",
				AuthMethod: "lan",
				IsAdmin:    false,
			}
			next.ServeHTTP(w, r.WithContext(ContextWithPrincipal(r.Context(), lanPrincipal)))
			return
		}

		if a.mode == "none" {
			if a.cfg.AllowPublicDemo {
				security.WriteJSONError(w, http.StatusForbidden, "public demo mode is read-only")
				return
			}
			security.WriteJSONError(w, http.StatusForbidden, "mutations disabled")
			return
		}
		security.WriteJSONError(w, http.StatusUnauthorized, "authentication required for mutation")
	})
}

func (a *authenticator) allowLANPlayback(r *http.Request) bool {
	return a.cfg.AllowLANPlayback && a.cfg.Mode != "cloud" && a.IsLANOrTailnet(r)
}

// RequireMutation protects server-admin state-changing endpoints (library scan).
// Requires p.IsAdmin == true; returns 403 for authenticated non-admin
// users and 401 for unauthenticated visitors.
func (a *authenticator) RequireMutation(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a.mode == "none" {
			if a.cfg.AllowPublicDemo {
				security.WriteJSONError(w, http.StatusForbidden, "public demo mode is read-only")
				return
			}
			if config.IsLoopbackListenAddr(a.cfg.ListenAddr) && a.cfg.Mode != "cloud" {
				p := &Principal{
					Subject:    "local",
					Name:       "Local Booth",
					AuthMethod: "none",
					IsAdmin:    true,
				}
				next.ServeHTTP(w, r.WithContext(ContextWithPrincipal(r.Context(), p)))
				return
			}
			security.WriteJSONError(w, http.StatusForbidden, "mutations disabled")
			return
		}

		p, ok := a.Authenticate(r)
		if !ok || p == nil || p.AuthMethod == "demo" {
			if a.mode == "iap" {
				if _, err := a.iap.VerifyRequest(r.Context(), r); errors.Is(err, ErrIAPUnauthorized) {
					security.WriteJSONError(w, http.StatusForbidden, "forbidden")
					return
				}
			}
			if a.mode == "tailscale" {
				if _, denied := a.authenticateTailscale(r); denied {
					security.WriteJSONError(w, http.StatusForbidden, "forbidden")
					return
				}
			}
			security.WriteJSONError(w, http.StatusUnauthorized, "authentication required for mutation")
			return
		}
		if !p.IsAdmin {
			security.WriteJSONError(w, http.StatusForbidden, "admin privileges required")
			return
		}

		next.ServeHTTP(w, r.WithContext(ContextWithPrincipal(r.Context(), p)))
	})
}

// RegisterRoutes always registers /auth/me, /auth/login, /auth/callback, and POST /auth/logout.
func (a *authenticator) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /auth/me", a.handleMe)
	mux.HandleFunc("GET /auth/login", a.handleLogin)
	if a.mode == "token" {
		mux.HandleFunc("POST /auth/login", a.handleTokenLogin)
	}
	mux.HandleFunc("GET /auth/callback", a.handleCallback)
	mux.HandleFunc("POST /auth/logout", a.handleLogout)
}

// ClassifyClientNetwork returns "loopback", "lan_tailnet", or "public" based on trusted-proxy client IP.
func (a *authenticator) ClassifyClientNetwork(r *http.Request) string {
	ipStr := security.ClientIP(r, a.trustedProxies)
	ip := net.ParseIP(ipStr)
	if ip == nil {
		return "public"
	}
	if ip.IsLoopback() {
		return "loopback"
	}
	for _, cidr := range a.lanCIDRs {
		if cidr != nil && cidr.Contains(ip) {
			return "lan_tailnet"
		}
	}
	return "public"
}

// IsLANOrTailnet reports whether the request originates from loopback, LAN, or Tailnet CIDRs.
func (a *authenticator) IsLANOrTailnet(r *http.Request) bool {
	cls := a.ClassifyClientNetwork(r)
	return cls == "loopback" || cls == "lan_tailnet"
}

func (a *authenticator) handleMe(w http.ResponseWriter, r *http.Request) {
	p, ok := a.Authenticate(r)
	authenticated := ok && p != nil && p.AuthMethod != "demo"
	if !ok && a.cfg.AllowPublicDemo {
		p = &Principal{
			Subject:    "demo",
			Name:       "Public Demo",
			AuthMethod: "demo",
			IsAdmin:    false,
		}
	}
	isAdmin := authenticated && p != nil && p.IsAdmin
	resp := map[string]any{
		"authenticated":      authenticated,
		"mode":               a.mode,
		"configured":         a.Configured(),
		"oauth_configured":   a.mode == "google-oauth" && a.Configured(),
		"is_admin":           isAdmin,
		"allow_public_demo":  a.cfg.AllowPublicDemo,
		"allow_lan_playback": a.cfg.AllowLANPlayback && a.cfg.Mode != "cloud",
		"lan_playback":       a.allowLANPlayback(r),
		"read_only":          a.cfg.AllowPublicDemo && !authenticated,
		"network":            a.ClassifyClientNetwork(r),
	}
	if p != nil {
		resp["principal"] = p
	}
	writeJSON(w, http.StatusOK, resp)
}

func (a *authenticator) handleLogin(w http.ResponseWriter, r *http.Request) {
	switch a.mode {
	case "google-oauth":
		a.oauth.HandleLogin(w, r)
	case "none", "iap", "tailscale":
		http.Redirect(w, r, sanitizeReturnTo(r.URL.Query().Get("return_to"), a.cfg.BasePath), http.StatusFound)
	case "token":
		writeJSON(w, http.StatusOK, map[string]any{
			"mode":    "token",
			"message": "POST /auth/login with JSON {\"token\":\"...\"} or send Authorization: Bearer",
		})
	default:
		security.WriteJSONError(w, http.StatusBadRequest, "unsupported auth mode")
	}
}

func (a *authenticator) handleTokenLogin(w http.ResponseWriter, r *http.Request) {
	if !a.Configured() {
		security.WriteJSONError(w, http.StatusServiceUnavailable, "token auth is not configured")
		return
	}
	var candidate string
	if authz := strings.TrimSpace(r.Header.Get("Authorization")); len(authz) > 7 && strings.EqualFold(authz[:7], "Bearer ") {
		candidate = strings.TrimSpace(authz[7:])
	} else {
		var body struct {
			Token string `json:"token"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body); err != nil {
			security.WriteJSONError(w, http.StatusBadRequest, "invalid JSON login payload")
			return
		}
		candidate = strings.TrimSpace(body.Token)
	}
	if !a.verifyRawToken(candidate) {
		security.WriteJSONError(w, http.StatusUnauthorized, "invalid token")
		return
	}
	cookieVal := a.signTokenCookie(tokenSessionTTL)
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    cookieVal,
		Path:     "/",
		MaxAge:   int(tokenSessionTTL.Seconds()),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   isRequestHTTPS(r, a.trustedProxies, a.cfg.PublicBaseURL),
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"authenticated": true,
		"mode":          "token",
	})
}

func (a *authenticator) handleCallback(w http.ResponseWriter, r *http.Request) {
	if a.mode == "google-oauth" && a.oauth != nil {
		a.oauth.HandleCallback(w, r)
		return
	}
	security.WriteJSONError(w, http.StatusBadRequest, "oauth callback is only available in google-oauth mode")
}

func (a *authenticator) handleLogout(w http.ResponseWriter, r *http.Request) {
	if a.mode == "google-oauth" && a.oauth != nil {
		a.oauth.HandleLogout(w, r)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   isRequestHTTPS(r, a.trustedProxies, a.cfg.PublicBaseURL),
	})
	writeJSON(w, http.StatusOK, map[string]any{"authenticated": false})
}

func (a *authenticator) authenticateToken(r *http.Request) (*Principal, bool) {
	if !a.Configured() {
		return nil, false
	}
	if authz := strings.TrimSpace(r.Header.Get("Authorization")); len(authz) > 7 && strings.EqualFold(authz[:7], "Bearer ") {
		tok := strings.TrimSpace(authz[7:])
		if a.verifyRawToken(tok) {
			return &Principal{
				Subject:    "token-user",
				Name:       "Operator",
				AuthMethod: "token",
				IsAdmin:    true,
			}, true
		}
		return nil, false
	}
	c, err := r.Cookie(SessionCookieName)
	if err != nil || strings.TrimSpace(c.Value) == "" {
		return nil, false
	}
	if a.verifyTokenCookie(c.Value) {
		return &Principal{
			Subject:    "token-user",
			Name:       "Operator",
			AuthMethod: "token",
			IsAdmin:    true,
		}, true
	}
	return nil, false
}

func (a *authenticator) verifyRawToken(candidate string) bool {
	if strings.TrimSpace(candidate) == "" || len(strings.TrimSpace(a.cfg.AuthToken)) < 16 {
		return false
	}
	got := sha256.Sum256([]byte(candidate))
	return subtle.ConstantTimeCompare(got[:], a.tokenDigest[:]) == 1
}

func (a *authenticator) signTokenCookie(ttl time.Duration) string {
	exp := a.now().UTC().Add(ttl).Unix()
	keyHint := hex.EncodeToString(a.tokenDigest[:8])
	payload := "tok|" + keyHint + "|" + strconv.FormatInt(exp, 10)
	return payload + "|" + macHex(a.sessionHMACKey, payload)
}

func (a *authenticator) verifyTokenCookie(raw string) bool {
	parts := strings.Split(strings.TrimSpace(raw), "|")
	if len(parts) != 4 || parts[0] != "tok" {
		return false
	}
	expectedHint := hex.EncodeToString(a.tokenDigest[:8])
	if subtle.ConstantTimeCompare([]byte(parts[1]), []byte(expectedHint)) != 1 {
		return false
	}
	exp, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil || exp <= a.now().UTC().Unix() {
		return false
	}
	payload := parts[0] + "|" + parts[1] + "|" + parts[2]
	return verifyMACHex(a.sessionHMACKey, payload, parts[3])
}

func (a *authenticator) authenticateTailscale(r *http.Request) (*Principal, bool) {
	if !security.IsTrustedProxy(r.RemoteAddr, a.trustedProxies) {
		return nil, false
	}
	login := strings.ToLower(strings.TrimSpace(r.Header.Get("Tailscale-User-Login")))
	if login == "" {
		return nil, false
	}
	if !a.allowlist.allowed(login) {
		return nil, true
	}
	name := strings.TrimSpace(r.Header.Get("Tailscale-User-Name"))
	if name == "" {
		name = login
	}
	pic := strings.TrimSpace(r.Header.Get("Tailscale-User-Profile-Pic"))
	return &Principal{
		Subject:    login,
		Email:      login,
		Name:       name,
		Picture:    pic,
		AuthMethod: "tailscale",
		IsAdmin:    true,
	}, false
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
