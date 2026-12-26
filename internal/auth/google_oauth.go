package auth

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jpaquay/djayjay-soundhub/internal/security"
)

const (
	oauthStateTTL          = 10 * time.Minute
	DefaultSessionTTL      = 7 * 24 * time.Hour
	oauthAADState          = "djayjay_oauth_state"
	oauthAADSession        = "djayjay_oauth_session"
	DefaultGoogleAuthURL   = "https://accounts.google.com/o/oauth2/v2/auth"
	DefaultGoogleTokenURL  = "https://oauth2.googleapis.com/token"
	DefaultGoogleUserURL   = "https://openidconnect.googleapis.com/v1/userinfo"
	DefaultGoogleRevokeURL = "https://oauth2.googleapis.com/revoke"
	GoogleLoginScope       = "openid email profile"
)

// GoogleOAuthConfig configures Authorization Code + PKCE S256 login.
type GoogleOAuthConfig struct {
	ClientID         string
	ClientSecret     string
	RedirectURL      string
	PublicBaseURL    string
	BasePath         string
	AuthURL          string
	TokenURL         string
	UserInfoURL      string
	RevokeURL        string
	MasterSecret     []byte
	SessionTTL       time.Duration
	Allowlist        emailAllowlist
	AdminAllowlist   emailAllowlist
	AllowPublicDemo  bool
	TrustedProxies   []*net.IPNet
	IsSessionRevoked func(ctx context.Context, p *Principal, issuedAtNano int64) bool
	OnLogout         func(ctx context.Context, p *Principal, revokedAtNano int64)
}

// GoogleOAuthSession holds the encrypted user session stored in the cookie.
type GoogleOAuthSession struct {
	Subject      string `json:"sub"`
	Email        string `json:"email"`
	Name         string `json:"name"`
	Picture      string `json:"picture,omitempty"`
	AccessToken  string `json:"access_token"`
	ExpiresAt    int64  `json:"expires_at"`
	IssuedAtNano int64  `json:"iat_ns,omitempty"`
}

type oauthStatePayload struct {
	State        string `json:"state"`
	Nonce        string `json:"nonce"`
	CodeVerifier string `json:"code_verifier"`
	ReturnTo     string `json:"return_to"`
	ExpiresAt    int64  `json:"expires_at"`
}

// GoogleOAuth handles PKCE S256 Google OAuth 2.0 login and AES-256-GCM cookie sessions.
type GoogleOAuth struct {
	cfg        GoogleOAuthConfig
	stateAEAD  cipher.AEAD
	sessAEAD   cipher.AEAD
	httpClient *http.Client
	now        func() time.Time
}

// NewGoogleOAuth constructs a GoogleOAuth manager with HKDF-SHA256 derived AES-256-GCM keys.
func NewGoogleOAuth(cfg GoogleOAuthConfig) (*GoogleOAuth, error) {
	if strings.TrimSpace(cfg.AuthURL) == "" {
		cfg.AuthURL = DefaultGoogleAuthURL
	}
	if strings.TrimSpace(cfg.TokenURL) == "" {
		cfg.TokenURL = DefaultGoogleTokenURL
	}
	if strings.TrimSpace(cfg.UserInfoURL) == "" {
		cfg.UserInfoURL = DefaultGoogleUserURL
	}
	if strings.TrimSpace(cfg.RevokeURL) == "" {
		cfg.RevokeURL = DefaultGoogleRevokeURL
	}
	if cfg.BasePath == "" {
		cfg.BasePath = "/"
	}
	if cfg.SessionTTL <= 0 {
		cfg.SessionTTL = DefaultSessionTTL
	}

	master := cfg.MasterSecret
	if len(master) == 0 {
		master = make([]byte, 32)
		if _, err := rand.Read(master); err != nil {
			return nil, fmt.Errorf("generate oauth master key: %w", err)
		}
	}

	stateBlock, err := aes.NewCipher(DeriveSubkey(master, subkeyLabelStateAESGCM))
	if err != nil {
		return nil, err
	}
	stateAEAD, err := cipher.NewGCM(stateBlock)
	if err != nil {
		return nil, err
	}

	sessBlock, err := aes.NewCipher(DeriveSubkey(master, subkeyLabelOAuthAESGCM))
	if err != nil {
		return nil, err
	}
	sessAEAD, err := cipher.NewGCM(sessBlock)
	if err != nil {
		return nil, err
	}

	transport := &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		TLSHandshakeTimeout: 5 * time.Second,
	}
	// Apply SSRF dialer on production Google endpoints; custom endpoints (e.g. mock test servers)
	// may run on loopback during automated tests.
	if cfg.TokenURL == DefaultGoogleTokenURL && cfg.UserInfoURL == DefaultGoogleUserURL && cfg.RevokeURL == DefaultGoogleRevokeURL {
		transport.DialContext = security.SafeOutboundDialer(false).DialContext
	}

	client := &http.Client{
		Timeout:   10 * time.Second,
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	return &GoogleOAuth{
		cfg:        cfg,
		stateAEAD:  stateAEAD,
		sessAEAD:   sessAEAD,
		httpClient: client,
		now:        time.Now,
	}, nil
}

// Configured reports whether OAuth client credentials are present.
func (g *GoogleOAuth) Configured() bool {
	return strings.TrimSpace(g.cfg.ClientID) != "" && strings.TrimSpace(g.cfg.ClientSecret) != ""
}

// Authenticate extracts and validates the encrypted session cookie from r.
func (g *GoogleOAuth) Authenticate(r *http.Request) (*Principal, bool) {
	c, err := r.Cookie(SessionCookieName)
	if err != nil || strings.TrimSpace(c.Value) == "" {
		return nil, false
	}
	var sess GoogleOAuthSession
	if err := openJSONWithAAD(g.sessAEAD, c.Value, &sess, oauthAADSession); err != nil {
		return nil, false
	}
	if sess.AccessToken == "" || sess.ExpiresAt <= g.now().UTC().Unix()+30 {
		return nil, false
	}
	if !g.isEmailAllowed(sess.Email) {
		return nil, false
	}
	name := sess.Name
	if name == "" {
		name = sess.Email
	}
	sub := sess.Subject
	if sub == "" {
		sub = sess.Email
	}
	p := &Principal{
		Subject:    sub,
		Email:      sess.Email,
		Name:       name,
		Picture:    sess.Picture,
		AuthMethod: "google-oauth",
		IsAdmin:    g.isAdminEmail(sess.Email),
	}
	if g.cfg.IsSessionRevoked != nil && g.cfg.IsSessionRevoked(r.Context(), p, sess.IssuedAtNano) {
		return nil, false
	}
	return p, true
}

func (g *GoogleOAuth) isEmailAllowed(email string) bool {
	if !g.cfg.Allowlist.empty() {
		return g.cfg.Allowlist.allowed(email) || g.cfg.AdminAllowlist.allowed(email)
	}
	return g.cfg.AllowPublicDemo && strings.TrimSpace(email) != ""
}

func (g *GoogleOAuth) isAdminEmail(email string) bool {
	if !g.cfg.AdminAllowlist.empty() {
		return g.cfg.AdminAllowlist.allowed(email)
	}
	if g.cfg.AllowPublicDemo {
		return false
	}
	return true
}

// ClearSession deletes the encrypted OAuth session cookie.
func (g *GoogleOAuth) ClearSession(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   isRequestHTTPS(r, g.cfg.TrustedProxies, g.cfg.PublicBaseURL),
	})
}

// HandleLogin starts the PKCE S256 OAuth 2.0 Authorization Code flow.
func (g *GoogleOAuth) HandleLogin(w http.ResponseWriter, r *http.Request) {
	if !g.Configured() {
		security.WriteJSONError(w, http.StatusServiceUnavailable, "Google OAuth is not configured")
		return
	}

	stateTok, err := randomURLToken(24)
	if err != nil {
		security.WriteJSONError(w, http.StatusInternalServerError, "failed to generate oauth state")
		return
	}
	nonceTok, err := randomURLToken(24)
	if err != nil {
		security.WriteJSONError(w, http.StatusInternalServerError, "failed to generate oauth nonce")
		return
	}
	codeVerifier, err := randomURLToken(32)
	if err != nil {
		security.WriteJSONError(w, http.StatusInternalServerError, "failed to generate pkce verifier")
		return
	}
	sum := sha256.Sum256([]byte(codeVerifier))
	codeChallenge := base64.RawURLEncoding.EncodeToString(sum[:])

	returnTo := sanitizeReturnTo(r.URL.Query().Get("return_to"), g.cfg.BasePath)
	sealedState, err := sealJSONWithAAD(g.stateAEAD, oauthStatePayload{
		State:        stateTok,
		Nonce:        nonceTok,
		CodeVerifier: codeVerifier,
		ReturnTo:     returnTo,
		ExpiresAt:    g.now().UTC().Add(oauthStateTTL).Unix(),
	}, oauthAADState)
	if err != nil {
		security.WriteJSONError(w, http.StatusInternalServerError, "failed to seal oauth state")
		return
	}

	secure := isRequestHTTPS(r, g.cfg.TrustedProxies, g.cfg.PublicBaseURL)
	http.SetCookie(w, &http.Cookie{
		Name:     OAuthStateCookieName,
		Value:    sealedState,
		Path:     "/",
		MaxAge:   int(oauthStateTTL.Seconds()),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   secure,
	})

	u, err := url.Parse(g.cfg.AuthURL)
	if err != nil {
		security.WriteJSONError(w, http.StatusInternalServerError, "invalid oauth authorization url")
		return
	}
	q := u.Query()
	q.Set("client_id", g.cfg.ClientID)
	q.Set("redirect_uri", g.redirectURL(r))
	q.Set("response_type", "code")
	q.Set("scope", GoogleLoginScope)
	q.Set("state", stateTok)
	q.Set("nonce", nonceTok)
	q.Set("code_challenge", codeChallenge)
	q.Set("code_challenge_method", "S256")
	q.Set("prompt", "select_account")
	u.RawQuery = q.Encode()

	http.Redirect(w, r, u.String(), http.StatusFound)
}

// HandleCallback validates state + PKCE, fetches userinfo, checks allowlist, and sets the session cookie.
func (g *GoogleOAuth) HandleCallback(w http.ResponseWriter, r *http.Request) {
	if !g.Configured() {
		security.WriteJSONError(w, http.StatusServiceUnavailable, "Google OAuth is not configured")
		return
	}

	secure := isRequestHTTPS(r, g.cfg.TrustedProxies, g.cfg.PublicBaseURL)
	stateCookie, err := r.Cookie(OAuthStateCookieName)
	http.SetCookie(w, &http.Cookie{
		Name:     OAuthStateCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   secure,
	})
	fallbackReturn := sanitizeReturnTo("", g.cfg.BasePath)
	if err != nil {
		http.Redirect(w, r, appendQueryParam(fallbackReturn, "oauth_error", "missing_state"), http.StatusFound)
		return
	}

	var savedState oauthStatePayload
	if err := openJSONWithAAD(g.stateAEAD, stateCookie.Value, &savedState, oauthAADState); err != nil {
		http.Redirect(w, r, appendQueryParam(fallbackReturn, "oauth_error", "invalid_state"), http.StatusFound)
		return
	}
	returnTo := sanitizeReturnTo(savedState.ReturnTo, g.cfg.BasePath)

	if savedState.ExpiresAt <= g.now().UTC().Unix() {
		http.Redirect(w, r, appendQueryParam(returnTo, "oauth_error", "state_expired"), http.StatusFound)
		return
	}
	if strings.TrimSpace(savedState.CodeVerifier) == "" || strings.TrimSpace(savedState.Nonce) == "" {
		http.Redirect(w, r, appendQueryParam(returnTo, "oauth_error", "invalid_state"), http.StatusFound)
		return
	}

	if errParam := strings.TrimSpace(r.URL.Query().Get("error")); errParam != "" {
		http.Redirect(w, r, appendQueryParam(returnTo, "oauth_error", sanitizeOAuthError(errParam)), http.StatusFound)
		return
	}

	gotState := strings.TrimSpace(r.URL.Query().Get("state"))
	if gotState == "" || subtle.ConstantTimeCompare([]byte(gotState), []byte(savedState.State)) != 1 {
		http.Redirect(w, r, appendQueryParam(returnTo, "oauth_error", "state_mismatch"), http.StatusFound)
		return
	}

	code := strings.TrimSpace(r.URL.Query().Get("code"))
	if code == "" {
		http.Redirect(w, r, appendQueryParam(returnTo, "oauth_error", "missing_code"), http.StatusFound)
		return
	}

	tok, err := g.exchangeCode(r.Context(), code, g.redirectURL(r), savedState.CodeVerifier)
	if err != nil {
		http.Redirect(w, r, appendQueryParam(returnTo, "oauth_error", "token_exchange_failed"), http.StatusFound)
		return
	}

	info, err := g.fetchUserInfo(r.Context(), tok.AccessToken)
	if err != nil || info.Email == "" {
		http.Redirect(w, r, appendQueryParam(returnTo, "oauth_error", "userinfo_failed"), http.StatusFound)
		return
	}

	if !g.isEmailAllowed(info.Email) {
		security.WriteJSONError(w, http.StatusForbidden, "email not permitted")
		return
	}

	sessTTL := g.cfg.SessionTTL
	if sessTTL <= 0 {
		sessTTL = DefaultSessionTTL
	}
	nowUTC := g.now().UTC()
	expiresAt := nowUTC.Add(sessTTL).Unix()
	sealedSess, err := sealJSONWithAAD(g.sessAEAD, GoogleOAuthSession{
		Subject:      info.Sub,
		Email:        info.Email,
		Name:         info.Name,
		Picture:      info.Picture,
		AccessToken:  tok.AccessToken,
		ExpiresAt:    expiresAt,
		IssuedAtNano: nowUTC.UnixNano(),
	}, oauthAADSession)
	if err != nil {
		http.Redirect(w, r, appendQueryParam(returnTo, "oauth_error", "session_encrypt_failed"), http.StatusFound)
		return
	}

	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    sealedSess,
		Path:     "/",
		MaxAge:   int(sessTTL.Seconds()),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   secure,
	})
	http.Redirect(w, r, appendQueryParam(returnTo, "oauth", "connected"), http.StatusFound)
}

// HandleLogout revokes the access token (best-effort), runs the revocation hook, and clears the session cookie.
func (g *GoogleOAuth) HandleLogout(w http.ResponseWriter, r *http.Request) {
	var (
		accessToken string
		principal   *Principal
	)
	if c, err := r.Cookie(SessionCookieName); err == nil && strings.TrimSpace(c.Value) != "" {
		var sess GoogleOAuthSession
		if err := openJSONWithAAD(g.sessAEAD, c.Value, &sess, oauthAADSession); err == nil {
			accessToken = strings.TrimSpace(sess.AccessToken)
			sub := strings.TrimSpace(sess.Subject)
			if sub == "" {
				sub = strings.TrimSpace(sess.Email)
			}
			if sub != "" || sess.Email != "" {
				principal = &Principal{
					Subject:    sub,
					Email:      sess.Email,
					Name:       sess.Name,
					Picture:    sess.Picture,
					AuthMethod: "google-oauth",
					IsAdmin:    g.isAdminEmail(sess.Email),
				}
			}
		}
	}
	if principal != nil && g.cfg.OnLogout != nil {
		g.cfg.OnLogout(r.Context(), principal, g.now().UTC().UnixNano())
	}
	g.ClearSession(w, r)
	if accessToken != "" {
		revokeCtx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		_ = g.revokeToken(revokeCtx, accessToken)
		cancel()
	}
	writeJSON(w, http.StatusOK, map[string]any{"authenticated": false})
}

func (g *GoogleOAuth) revokeToken(ctx context.Context, token string) error {
	if strings.TrimSpace(token) == "" || strings.TrimSpace(g.cfg.RevokeURL) == "" {
		return nil
	}
	form := url.Values{}
	form.Set("token", token)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.cfg.RevokeURL, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := g.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("oauth revoke status %d", resp.StatusCode)
	}
	return nil
}

type oauthTokenResponse struct {
	AccessToken string `json:"access_token"`
	ExpiresIn   int    `json:"expires_in"`
	TokenType   string `json:"token_type"`
}

func (g *GoogleOAuth) exchangeCode(ctx context.Context, code, redirectURI, codeVerifier string) (oauthTokenResponse, error) {
	form := url.Values{}
	form.Set("code", code)
	form.Set("client_id", g.cfg.ClientID)
	form.Set("client_secret", g.cfg.ClientSecret)
	form.Set("redirect_uri", redirectURI)
	form.Set("grant_type", "authorization_code")
	form.Set("code_verifier", codeVerifier)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.cfg.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return oauthTokenResponse{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := g.httpClient.Do(req)
	if err != nil {
		return oauthTokenResponse{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return oauthTokenResponse{}, fmt.Errorf("oauth token status %d", resp.StatusCode)
	}
	var out oauthTokenResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil {
		return oauthTokenResponse{}, err
	}
	if out.AccessToken == "" {
		return oauthTokenResponse{}, errors.New("empty access token")
	}
	return out, nil
}

type oauthUserInfo struct {
	Sub           string `json:"sub"`
	Email         string `json:"email"`
	EmailVerified bool   `json:"email_verified"`
	Name          string `json:"name"`
	Picture       string `json:"picture"`
}

func (g *GoogleOAuth) fetchUserInfo(ctx context.Context, accessToken string) (oauthUserInfo, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.cfg.UserInfoURL, nil)
	if err != nil {
		return oauthUserInfo{}, err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)

	resp, err := g.httpClient.Do(req)
	if err != nil {
		return oauthUserInfo{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return oauthUserInfo{}, fmt.Errorf("userinfo status %d", resp.StatusCode)
	}
	var info oauthUserInfo
	if err := json.NewDecoder(io.LimitReader(resp.Body, 256<<10)).Decode(&info); err != nil {
		return oauthUserInfo{}, err
	}
	if !info.EmailVerified {
		return oauthUserInfo{}, errors.New("google account email is not verified")
	}
	info.Email = strings.ToLower(strings.TrimSpace(info.Email))
	return info, nil
}

func (g *GoogleOAuth) redirectURL(r *http.Request) string {
	if explicit := strings.TrimSpace(g.cfg.RedirectURL); explicit != "" {
		return explicit
	}
	callbackPath := joinBasePath(g.cfg.BasePath, "/auth/callback")
	if base := strings.TrimRight(strings.TrimSpace(g.cfg.PublicBaseURL), "/"); base != "" {
		return base + callbackPath
	}
	scheme := "http"
	if isRequestHTTPS(r, g.cfg.TrustedProxies, g.cfg.PublicBaseURL) {
		scheme = "https"
	}
	host := security.SanitizeHostHeader(r.Host)
	if security.IsTrustedProxy(r.RemoteAddr, g.cfg.TrustedProxies) {
		if fwd := security.SanitizeHostHeader(r.Header.Get("X-Forwarded-Host")); fwd != "" {
			host = fwd
		}
	}
	if host == "" {
		host = "localhost"
	}
	return scheme + "://" + host + callbackPath
}

func sanitizeOAuthError(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 64 {
		return "oauth_error"
	}
	for i := 0; i < len(trimmed); i++ {
		c := trimmed[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' || c == '.') {
			return "oauth_error"
		}
	}
	return trimmed
}

func sanitizeReturnTo(raw, basePath string) string {
	fallback := "/"
	if basePath != "" && basePath != "/" {
		fallback = basePath
	}
	clean := strings.TrimSpace(raw)
	if clean == "" || !strings.HasPrefix(clean, "/") {
		return fallback
	}
	if strings.HasPrefix(clean, "//") || strings.ContainsAny(clean, "\\\r\n") {
		return fallback
	}
	return clean
}

func joinBasePath(basePath, suffix string) string {
	if basePath == "" || basePath == "/" {
		return suffix
	}
	return strings.TrimRight(basePath, "/") + suffix
}

func appendQueryParam(rawURL, key, val string) string {
	sep := "?"
	if strings.Contains(rawURL, "?") {
		sep = "&"
	}
	return rawURL + sep + url.QueryEscape(key) + "=" + url.QueryEscape(val)
}

func randomURLToken(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func sealJSONWithAAD(aead cipher.AEAD, v any, aad string) (string, error) {
	plain, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := aead.Seal(nonce, nonce, plain, []byte(aad))
	return base64.RawURLEncoding.EncodeToString(sealed), nil
}

func openJSONWithAAD(aead cipher.AEAD, encoded string, dst any, aad string) error {
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return err
	}
	ns := aead.NonceSize()
	if len(raw) <= ns {
		return errors.New("ciphertext too short")
	}
	plain, err := aead.Open(nil, raw[:ns], raw[ns:], []byte(aad))
	if err != nil {
		return err
	}
	return json.Unmarshal(plain, dst)
}
