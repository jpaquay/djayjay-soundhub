package auth

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/djayjay-soundhub/internal/config"
)

func TestNoneAndPublicDemoMode(t *testing.T) {
	// Loopback none mode: reads and mutations allowed.
	authNone, err := NewAuthenticator(&config.Config{
		Mode:          "local",
		ListenAddr:    "127.0.0.1:8888",
		AuthMode:      "none",
		DisableFFmpeg: true,
	})
	if err != nil {
		t.Fatalf("NewAuthenticator(none) = %v", err)
	}
	mux := http.NewServeMux()
	authNone.RegisterRoutes(mux)
	mux.Handle("GET /read", authNone.RequireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})))
	mux.Handle("POST /mutate", authNone.RequireMutation(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})))

	for _, tc := range []struct {
		method string
		path   string
		want   int
	}{
		{http.MethodGet, "/read", http.StatusOK},
		{http.MethodPost, "/mutate", http.StatusOK},
		{http.MethodGet, "/auth/me", http.StatusOK},
		{http.MethodGet, "/auth/login", http.StatusFound},
		{http.MethodGet, "/auth/callback", http.StatusBadRequest},
		{http.MethodPost, "/auth/logout", http.StatusOK},
	} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
		if rec.Code != tc.want {
			t.Fatalf("%s %s = %d, want %d", tc.method, tc.path, rec.Code, tc.want)
		}
	}

	// AllowPublicDemo mode: reads allowed, mutations return 403.
	authDemo, err := NewAuthenticator(&config.Config{
		Mode:            "cloud",
		ListenAddr:      ":8080",
		AuthMode:        "none",
		AllowPublicDemo: true,
		DisableFFmpeg:   true,
	})
	if err != nil {
		t.Fatalf("NewAuthenticator(demo) = %v", err)
	}
	recRead := httptest.NewRecorder()
	authDemo.RequireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, ok := PrincipalFromContext(r.Context())
		if !ok || p.AuthMethod != "demo" || p.IsAdmin {
			t.Fatalf("unexpected demo principal: %+v, ok=%v", p, ok)
		}
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(recRead, httptest.NewRequest(http.MethodGet, "/read", nil))
	if recRead.Code != http.StatusOK {
		t.Fatalf("demo read = %d, want 200", recRead.Code)
	}

	recMut := httptest.NewRecorder()
	authDemo.RequireMutation(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("mutation handler must not run in public demo mode")
	})).ServeHTTP(recMut, httptest.NewRequest(http.MethodPost, "/mutate", nil))
	if recMut.Code != http.StatusForbidden {
		t.Fatalf("demo mutation = %d, want 403", recMut.Code)
	}
}

func TestTokenMode(t *testing.T) {
	a, err := NewAuthenticator(&config.Config{
		Mode:          "cloud",
		ListenAddr:    ":8080",
		AuthMode:      "token",
		AuthToken:     "super-secret-dj-token-1234",
		SessionSecret: "session-secret-material-xyz",
		DisableFFmpeg: true,
	})
	if err != nil {
		t.Fatalf("NewAuthenticator(token) = %v", err)
	}
	mux := http.NewServeMux()
	a.RegisterRoutes(mux)
	mux.Handle("POST /api/crates", a.RequireMutation(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
	})))

	// Unauthenticated blocked.
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/crates", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated = %d, want 401", rec.Code)
	}

	// Wrong token blocked.
	reqBad := httptest.NewRequest(http.MethodPost, "/api/crates", nil)
	reqBad.Header.Set("Authorization", "Bearer wrong-token-value-1234")
	recBad := httptest.NewRecorder()
	mux.ServeHTTP(recBad, reqBad)
	if recBad.Code != http.StatusUnauthorized {
		t.Fatalf("bad bearer = %d, want 401", recBad.Code)
	}

	// Valid Bearer token allowed.
	reqOK := httptest.NewRequest(http.MethodPost, "/api/crates", nil)
	reqOK.Header.Set("Authorization", "Bearer super-secret-dj-token-1234")
	recOK := httptest.NewRecorder()
	mux.ServeHTTP(recOK, reqOK)
	if recOK.Code != http.StatusCreated {
		t.Fatalf("valid bearer = %d, want 201", recOK.Code)
	}

	// Login via POST /auth/login issues signed HttpOnly cookie.
	loginReq := httptest.NewRequest(http.MethodPost, "/auth/login", strings.NewReader(`{"token":"super-secret-dj-token-1234"}`))
	loginRec := httptest.NewRecorder()
	mux.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("token login = %d, want 200", loginRec.Code)
	}
	cookies := loginRec.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatal("expected session cookie on token login")
	}

	cookieReq := httptest.NewRequest(http.MethodPost, "/api/crates", nil)
	cookieReq.AddCookie(cookies[0])
	cookieRec := httptest.NewRecorder()
	mux.ServeHTTP(cookieRec, cookieReq)
	if cookieRec.Code != http.StatusCreated {
		t.Fatalf("cookie mutation = %d, want 201", cookieRec.Code)
	}
}

func TestGoogleOAuthMockIdPFlow(t *testing.T) {
	var (
		mu            sync.Mutex
		nextUserEmail = "alice@example.com"
		revokedTokens []string
		issuedCodes   = make(map[string]string) // code -> code_challenge
	)

	idp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			if err := r.ParseForm(); err != nil {
				http.Error(w, "bad form", http.StatusBadRequest)
				return
			}
			if r.Form.Get("client_id") != "test-client-id" || r.Form.Get("client_secret") != "test-client-secret" {
				http.Error(w, "bad client", http.StatusUnauthorized)
				return
			}
			code := r.Form.Get("code")
			verifier := r.Form.Get("code_verifier")
			mu.Lock()
			challenge := issuedCodes[code]
			mu.Unlock()
			sum := sha256.Sum256([]byte(verifier))
			gotChallenge := base64.RawURLEncoding.EncodeToString(sum[:])
			if challenge == "" || gotChallenge != challenge {
				http.Error(w, "pkce mismatch", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "mock-access-token-" + code,
				"expires_in":   3600,
				"token_type":   "Bearer",
			})

		case "/userinfo":
			authz := r.Header.Get("Authorization")
			if !strings.HasPrefix(authz, "Bearer mock-access-token-") {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			mu.Lock()
			email := nextUserEmail
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"sub":            "sub-" + email,
				"email":          email,
				"email_verified": true,
				"name":           "Test DJ",
			})

		case "/revoke":
			_ = r.ParseForm()
			mu.Lock()
			revokedTokens = append(revokedTokens, r.Form.Get("token"))
			mu.Unlock()
			w.WriteHeader(http.StatusOK)

		default:
			http.NotFound(w, r)
		}
	}))
	defer idp.Close()

	authImpl, err := NewAuthenticator(&config.Config{
		Mode:               "cloud",
		ListenAddr:         ":8080",
		AuthMode:           "google-oauth",
		SessionSecret:      "test-master-secret-32-bytes-long",
		GoogleClientID:     "test-client-id",
		GoogleClientSecret: "test-client-secret",
		GoogleAuthURL:      idp.URL + "/auth",
		GoogleTokenURL:     idp.URL + "/token",
		GoogleUserInfoURL:  idp.URL + "/userinfo",
		GoogleRevokeURL:    idp.URL + "/revoke",
		AllowedEmails:      []string{"alice@example.com"},
		AllowedDomains:     []string{"example.org"},
		DisableFFmpeg:      true,
	})
	if err != nil {
		t.Fatalf("NewAuthenticator(google-oauth) = %v", err)
	}

	mux := http.NewServeMux()
	authImpl.RegisterRoutes(mux)
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.Handle("POST /api/crates", authImpl.RequireMutation(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, _ := PrincipalFromContext(r.Context())
		_ = json.NewEncoder(w).Encode(p)
	})))

	appSrv := httptest.NewServer(mux)
	defer appSrv.Close()

	jar, _ := cookiejar.New(nil)
	client := &http.Client{
		Jar: jar,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	// 1. Allowed user login -> PKCE challenge -> callback -> authenticated session.
	respLogin, err := client.Get(appSrv.URL + "/auth/login")
	if err != nil {
		t.Fatalf("GET /auth/login error = %v", err)
	}
	respLogin.Body.Close()
	if respLogin.StatusCode != http.StatusFound {
		t.Fatalf("login status = %d, want 302", respLogin.StatusCode)
	}
	loc, err := url.Parse(respLogin.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	q := loc.Query()
	if q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" || q.Get("nonce") == "" {
		t.Fatalf("missing PKCE/nonce params in %s", loc.String())
	}

	mu.Lock()
	issuedCodes["code-allow"] = q.Get("code_challenge")
	nextUserEmail = "alice@example.com"
	mu.Unlock()

	cbURL := appSrv.URL + "/auth/callback?code=code-allow&state=" + url.QueryEscape(q.Get("state"))
	respCB, err := client.Get(cbURL)
	if err != nil {
		t.Fatalf("GET /auth/callback error = %v", err)
	}
	respCB.Body.Close()
	if respCB.StatusCode != http.StatusFound {
		t.Fatalf("callback status = %d, want 302", respCB.StatusCode)
	}

	respMe, err := client.Get(appSrv.URL + "/auth/me")
	if err != nil {
		t.Fatal(err)
	}
	var meBody struct {
		Authenticated bool      `json:"authenticated"`
		Principal     Principal `json:"principal"`
	}
	_ = json.NewDecoder(respMe.Body).Decode(&meBody)
	respMe.Body.Close()
	if !meBody.Authenticated || meBody.Principal.Email != "alice@example.com" {
		t.Fatalf("unexpected /auth/me: %+v", meBody)
	}

	respMut, err := client.Post(appSrv.URL+"/api/crates", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	respMut.Body.Close()
	if respMut.StatusCode != http.StatusOK {
		t.Fatalf("authenticated mutation = %d, want 200", respMut.StatusCode)
	}

	// 2. Logout triggers best-effort revoke and clears session.
	respLogout, err := client.Post(appSrv.URL+"/auth/logout", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	respLogout.Body.Close()
	if respLogout.StatusCode != http.StatusOK {
		t.Fatalf("logout status = %d, want 200", respLogout.StatusCode)
	}
	mu.Lock()
	revCount := len(revokedTokens)
	mu.Unlock()
	if revCount != 1 || revokedTokens[0] != "mock-access-token-code-allow" {
		t.Fatalf("expected token revocation, got %v", revokedTokens)
	}

	respMeAfter, _ := client.Get(appSrv.URL + "/auth/me")
	var meAfter struct {
		Authenticated bool `json:"authenticated"`
	}
	_ = json.NewDecoder(respMeAfter.Body).Decode(&meAfter)
	respMeAfter.Body.Close()
	if meAfter.Authenticated {
		t.Fatal("expected unauthenticated after logout")
	}

	// 3. Denied email receives 403 and no session cookie.
	respLogin2, err := client.Get(appSrv.URL + "/auth/login")
	if err != nil {
		t.Fatal(err)
	}
	respLogin2.Body.Close()
	loc2, _ := url.Parse(respLogin2.Header.Get("Location"))
	q2 := loc2.Query()
	mu.Lock()
	issuedCodes["code-deny"] = q2.Get("code_challenge")
	nextUserEmail = "intruder@denied.test"
	mu.Unlock()

	cbDenied := appSrv.URL + "/auth/callback?code=code-deny&state=" + url.QueryEscape(q2.Get("state"))
	respDenied, err := client.Get(cbDenied)
	if err != nil {
		t.Fatal(err)
	}
	respDenied.Body.Close()
	if respDenied.StatusCode != http.StatusForbidden {
		t.Fatalf("denied email callback = %d, want 403", respDenied.StatusCode)
	}
}

func TestIAPES256JWT(t *testing.T) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	const kid = "test-kid-1"
	const audience = "/projects/123456/global/backendServices/789"

	jwkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		xBytes := make([]byte, 32)
		yBytes := make([]byte, 32)
		priv.PublicKey.X.FillBytes(xBytes)
		priv.PublicKey.Y.FillBytes(yBytes)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]any{{
				"kid": kid,
				"kty": "EC",
				"crv": "P-256",
				"x":   base64.RawURLEncoding.EncodeToString(xBytes),
				"y":   base64.RawURLEncoding.EncodeToString(yBytes),
			}},
		})
	}))
	defer jwkSrv.Close()

	signIAP := func(claims map[string]any) string {
		hdrJSON, _ := json.Marshal(map[string]string{"alg": "ES256", "kid": kid})
		payJSON, _ := json.Marshal(claims)
		signingInput := base64.RawURLEncoding.EncodeToString(hdrJSON) + "." + base64.RawURLEncoding.EncodeToString(payJSON)
		digest := sha256.Sum256([]byte(signingInput))
		rInt, sInt, err := ecdsa.Sign(rand.Reader, priv, digest[:])
		if err != nil {
			t.Fatal(err)
		}
		sig := make([]byte, 64)
		rInt.FillBytes(sig[:32])
		sInt.FillBytes(sig[32:])
		return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig)
	}

	authIAP, err := NewAuthenticator(&config.Config{
		Mode:           "cloud",
		ListenAddr:     ":8080",
		AuthMode:       "iap",
		IAPAudience:    audience,
		IAPJWKsURL:     jwkSrv.URL,
		AllowedDomains: []string{"example.com"},
		DisableFFmpeg:  true,
	})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().Unix()
	handler := authIAP.RequireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, _ := PrincipalFromContext(r.Context())
		if p.Email != "dj@example.com" || p.AuthMethod != "iap" {
			t.Fatalf("unexpected IAP principal: %+v", p)
		}
		w.WriteHeader(http.StatusOK)
	}))

	// Valid JWT.
	goodJWT := signIAP(map[string]any{
		"iss":   "https://cloud.google.com/iap",
		"aud":   audience,
		"sub":   "accounts.google.com:100",
		"email": "dj@example.com",
		"iat":   now - 10,
		"exp":   now + 300,
	})
	reqGood := httptest.NewRequest(http.MethodGet, "/api/tracks", nil)
	reqGood.Header.Set(IAPAssertionHeader, goodJWT)
	recGood := httptest.NewRecorder()
	handler.ServeHTTP(recGood, reqGood)
	if recGood.Code != http.StatusOK {
		t.Fatalf("valid IAP JWT = %d, want 200", recGood.Code)
	}

	// Disallowed email -> 403.
	deniedJWT := signIAP(map[string]any{
		"iss":   "https://cloud.google.com/iap",
		"aud":   audience,
		"sub":   "accounts.google.com:101",
		"email": "other@unauthorized.net",
		"iat":   now - 10,
		"exp":   now + 300,
	})
	reqDenied := httptest.NewRequest(http.MethodGet, "/api/tracks", nil)
	reqDenied.Header.Set(IAPAssertionHeader, deniedJWT)
	recDenied := httptest.NewRecorder()
	handler.ServeHTTP(recDenied, reqDenied)
	if recDenied.Code != http.StatusForbidden {
		t.Fatalf("unauthorized email IAP JWT = %d, want 403", recDenied.Code)
	}

	// Wrong audience -> 401.
	badAudJWT := signIAP(map[string]any{
		"iss":   "https://cloud.google.com/iap",
		"aud":   "/projects/other",
		"sub":   "accounts.google.com:100",
		"email": "dj@example.com",
		"iat":   now - 10,
		"exp":   now + 300,
	})
	reqBadAud := httptest.NewRequest(http.MethodGet, "/api/tracks", nil)
	reqBadAud.Header.Set(IAPAssertionHeader, badAudJWT)
	recBadAud := httptest.NewRecorder()
	handler.ServeHTTP(recBadAud, reqBadAud)
	if recBadAud.Code != http.StatusUnauthorized {
		t.Fatalf("wrong audience IAP JWT = %d, want 401", recBadAud.Code)
	}
}

func TestTailscaleTrustedProxyAndLANClassification(t *testing.T) {
	a, err := NewAuthenticator(&config.Config{
		Mode:              "local",
		ListenAddr:        "127.0.0.1:8888",
		AuthMode:          "tailscale",
		TrustedProxyCIDRs: []string{"127.0.0.1/32"},
		LANAllowedCIDRs:   []string{"100.64.0.0/10", "192.0.2.0/24"},
		AllowedEmails:     []string{"user@example.com"},
		DisableFFmpeg:     true,
	})
	if err != nil {
		t.Fatal(err)
	}
	tsAuth := a.(*authenticator)

	// Spoofed header from untrusted remote addr rejected.
	reqSpoof := httptest.NewRequest(http.MethodGet, "/auth/me", nil)
	reqSpoof.RemoteAddr = "198.51.100.5:1234"
	reqSpoof.Header.Set("Tailscale-User-Login", "user@example.com")
	if _, ok := a.Authenticate(reqSpoof); ok {
		t.Fatal("spoofed Tailscale header from untrusted IP must be rejected")
	}

	// Trusted proxy + Tailscale CGNAT forwarded IP -> accepted & classified lan_tailnet.
	reqValid := httptest.NewRequest(http.MethodGet, "/auth/me", nil)
	reqValid.RemoteAddr = "127.0.0.1:54321"
	reqValid.Header.Set("Tailscale-User-Login", "user@example.com")
	reqValid.Header.Set("X-Forwarded-For", "100.64.10.20")
	p, ok := a.Authenticate(reqValid)
	if !ok || p.Email != "user@example.com" || p.AuthMethod != "tailscale" {
		t.Fatalf("valid Tailscale auth failed: %+v, ok=%v", p, ok)
	}
	if got := tsAuth.ClassifyClientNetwork(reqValid); got != "lan_tailnet" {
		t.Fatalf("ClassifyClientNetwork = %q, want lan_tailnet", got)
	}
}

func TestRequireUserMutationAndAdminSplit(t *testing.T) {
	var (
		mu            sync.Mutex
		nextUserEmail = "dj@example.com"
		issuedCodes   = make(map[string]string)
	)

	idp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			_ = r.ParseForm()
			code := r.Form.Get("code")
			verifier := r.Form.Get("code_verifier")
			mu.Lock()
			challenge := issuedCodes[code]
			mu.Unlock()
			sum := sha256.Sum256([]byte(verifier))
			if challenge == "" || base64.RawURLEncoding.EncodeToString(sum[:]) != challenge {
				http.Error(w, "pkce mismatch", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "tok-" + code,
				"expires_in":   3600,
				"token_type":   "Bearer",
			})
		case "/userinfo":
			mu.Lock()
			email := nextUserEmail
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"sub":            "sub-" + email,
				"email":          email,
				"email_verified": true,
				"name":           email,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer idp.Close()

	authImpl, err := NewAuthenticator(&config.Config{
		Mode:               "cloud",
		ListenAddr:         ":8080",
		AuthMode:           "google-oauth",
		AllowPublicDemo:    true,
		SessionSecret:      "test-master-secret-32-bytes-long",
		GoogleClientID:     "test-client-id",
		GoogleClientSecret: "test-client-secret",
		GoogleAuthURL:      idp.URL + "/auth",
		GoogleTokenURL:     idp.URL + "/token",
		GoogleUserInfoURL:  idp.URL + "/userinfo",
		AdminEmails:        []string{"boss@example.com"},
		DisableFFmpeg:      true,
	})
	if err != nil {
		t.Fatalf("NewAuthenticator = %v", err)
	}

	mux := http.NewServeMux()
	authImpl.RegisterRoutes(mux)
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.Handle("POST /user-crate", authImpl.RequireUserMutation(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
	})))
	mux.Handle("POST /admin-scan", authImpl.RequireMutation(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})))

	appSrv := httptest.NewServer(mux)
	defer appSrv.Close()

	loginAs := func(email, code string) *http.Client {
		jar, _ := cookiejar.New(nil)
		cl := &http.Client{
			Jar: jar,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
		respLogin, err := cl.Get(appSrv.URL + "/auth/login")
		if err != nil {
			t.Fatal(err)
		}
		respLogin.Body.Close()
		loc, _ := url.Parse(respLogin.Header.Get("Location"))
		mu.Lock()
		issuedCodes[code] = loc.Query().Get("code_challenge")
		nextUserEmail = email
		mu.Unlock()
		respCB, err := cl.Get(appSrv.URL + "/auth/callback?code=" + code + "&state=" + url.QueryEscape(loc.Query().Get("state")))
		if err != nil {
			t.Fatal(err)
		}
		respCB.Body.Close()
		if respCB.StatusCode != http.StatusFound {
			t.Fatalf("callback for %s = %d", email, respCB.StatusCode)
		}
		return cl
	}

	// 1. Anonymous visitor: /auth/me shows allow_public_demo=true, is_admin=false; mutations -> 401.
	resMeAnon, _ := http.Get(appSrv.URL + "/auth/me")
	var meAnon struct {
		Authenticated   bool `json:"authenticated"`
		IsAdmin         bool `json:"is_admin"`
		AllowPublicDemo bool `json:"allow_public_demo"`
		OAuthConfigured bool `json:"oauth_configured"`
	}
	_ = json.NewDecoder(resMeAnon.Body).Decode(&meAnon)
	resMeAnon.Body.Close()
	if meAnon.Authenticated || meAnon.IsAdmin || !meAnon.AllowPublicDemo || !meAnon.OAuthConfigured {
		t.Fatalf("unexpected anon /auth/me: %+v", meAnon)
	}
	resAnonUser, _ := http.Post(appSrv.URL+"/user-crate", "application/json", nil)
	resAnonUser.Body.Close()
	if resAnonUser.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anon RequireUserMutation = %d, want 401", resAnonUser.StatusCode)
	}
	resAnonAdmin, _ := http.Post(appSrv.URL+"/admin-scan", "application/json", nil)
	resAnonAdmin.Body.Close()
	if resAnonAdmin.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anon RequireMutation = %d, want 401", resAnonAdmin.StatusCode)
	}

	// 2. Non-admin Google user: RequireUserMutation -> 201, RequireMutation -> 403, /auth/me is_admin=false.
	djClient := loginAs("dj@example.com", "code-dj")
	resMeDJ, _ := djClient.Get(appSrv.URL + "/auth/me")
	var meDJ struct {
		Authenticated bool `json:"authenticated"`
		IsAdmin       bool `json:"is_admin"`
	}
	_ = json.NewDecoder(resMeDJ.Body).Decode(&meDJ)
	resMeDJ.Body.Close()
	if !meDJ.Authenticated || meDJ.IsAdmin {
		t.Fatalf("unexpected non-admin /auth/me: %+v", meDJ)
	}
	resDJUser, _ := djClient.Post(appSrv.URL+"/user-crate", "application/json", nil)
	resDJUser.Body.Close()
	if resDJUser.StatusCode != http.StatusCreated {
		t.Fatalf("non-admin RequireUserMutation = %d, want 201", resDJUser.StatusCode)
	}
	resDJAdmin, _ := djClient.Post(appSrv.URL+"/admin-scan", "application/json", nil)
	resDJAdmin.Body.Close()
	if resDJAdmin.StatusCode != http.StatusForbidden {
		t.Fatalf("non-admin RequireMutation = %d, want 403", resDJAdmin.StatusCode)
	}

	// 3. Admin Google user: both RequireUserMutation (201) and RequireMutation (200) succeed.
	bossClient := loginAs("boss@example.com", "code-boss")
	resMeBoss, _ := bossClient.Get(appSrv.URL + "/auth/me")
	var meBoss struct {
		Authenticated bool `json:"authenticated"`
		IsAdmin       bool `json:"is_admin"`
	}
	_ = json.NewDecoder(resMeBoss.Body).Decode(&meBoss)
	resMeBoss.Body.Close()
	if !meBoss.Authenticated || !meBoss.IsAdmin {
		t.Fatalf("unexpected admin /auth/me: %+v", meBoss)
	}
	resBossUser, _ := bossClient.Post(appSrv.URL+"/user-crate", "application/json", nil)
	resBossUser.Body.Close()
	if resBossUser.StatusCode != http.StatusCreated {
		t.Fatalf("admin RequireUserMutation = %d, want 201", resBossUser.StatusCode)
	}
	resBossAdmin, _ := bossClient.Post(appSrv.URL+"/admin-scan", "application/json", nil)
	resBossAdmin.Body.Close()
	if resBossAdmin.StatusCode != http.StatusOK {
		t.Fatalf("admin RequireMutation = %d, want 200", resBossAdmin.StatusCode)
	}

	// 4. AllowPublicDemo=true with no AdminEmails -> authenticated user has IsAdmin=false.
	authNoAdmin, err := NewAuthenticator(&config.Config{
		Mode:               "cloud",
		ListenAddr:         ":8080",
		AuthMode:           "google-oauth",
		AllowPublicDemo:    true,
		SessionSecret:      "test-master-secret-32-bytes-long",
		GoogleClientID:     "test-client-id",
		GoogleClientSecret: "test-client-secret",
		GoogleAuthURL:      idp.URL + "/auth",
		GoogleTokenURL:     idp.URL + "/token",
		GoogleUserInfoURL:  idp.URL + "/userinfo",
		DisableFFmpeg:      true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if authNoAdmin.(*authenticator).oauth.isAdminEmail("anyone@example.com") {
		t.Fatal("expected IsAdmin=false when AllowPublicDemo=true and AdminEmails empty")
	}
}

func TestRequirePlaybackMutationLANBoundary(t *testing.T) {
	a, err := NewAuthenticator(&config.Config{
		Mode:              "local",
		ListenAddr:        ":8888",
		AuthMode:          "tailscale",
		AllowPublicDemo:   true,
		AllowLANPlayback:  true,
		TrustedProxyCIDRs: []string{"10.42.0.0/16", "127.0.0.1/32"},
		LANAllowedCIDRs:   []string{"192.168.10.0/24", "100.64.0.0/10", "127.0.0.1/32"},
		AllowedEmails:     []string{"owner@example.com"},
		DisableFFmpeg:     true,
	})
	if err != nil {
		t.Fatalf("NewAuthenticator = %v", err)
	}

	mux := http.NewServeMux()
	a.RegisterRoutes(mux)
	mux.Handle("POST /api/outputs/volume", a.RequirePlaybackMutation(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, ok := PrincipalFromContext(r.Context())
		if !ok || p == nil {
			t.Fatal("expected principal in context")
		}
		writeJSON(w, http.StatusOK, map[string]any{"auth_method": p.AuthMethod, "is_admin": p.IsAdmin})
	})))
	mux.Handle("POST /api/library/scan", a.RequireMutation(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})))

	// 1. Non-Tailscale LAN client via trusted proxy: playback allowed (IsAdmin=false), admin scan blocked (401).
	reqLAN := httptest.NewRequest(http.MethodPost, "/api/outputs/volume", nil)
	reqLAN.RemoteAddr = "10.42.0.5:41234"
	reqLAN.Header.Set("X-Forwarded-For", "192.168.10.42")
	recLAN := httptest.NewRecorder()
	mux.ServeHTTP(recLAN, reqLAN)
	if recLAN.Code != http.StatusOK {
		t.Fatalf("LAN playback = %d, want 200", recLAN.Code)
	}
	var lanBody struct {
		AuthMethod string `json:"auth_method"`
		IsAdmin    bool   `json:"is_admin"`
	}
	_ = json.NewDecoder(recLAN.Body).Decode(&lanBody)
	if lanBody.AuthMethod != "lan" || lanBody.IsAdmin {
		t.Fatalf("unexpected LAN principal: %+v", lanBody)
	}

	reqLANScan := httptest.NewRequest(http.MethodPost, "/api/library/scan", nil)
	reqLANScan.RemoteAddr = "10.42.0.5:41234"
	reqLANScan.Header.Set("X-Forwarded-For", "192.168.10.42")
	recLANScan := httptest.NewRecorder()
	mux.ServeHTTP(recLANScan, reqLANScan)
	if recLANScan.Code != http.StatusUnauthorized {
		t.Fatalf("LAN admin scan = %d, want 401", recLANScan.Code)
	}

	// 2. Public client via trusted proxy: playback blocked (401).
	reqPub := httptest.NewRequest(http.MethodPost, "/api/outputs/volume", nil)
	reqPub.RemoteAddr = "10.42.0.5:41234"
	reqPub.Header.Set("X-Forwarded-For", "203.0.113.10")
	recPub := httptest.NewRecorder()
	mux.ServeHTTP(recPub, reqPub)
	if recPub.Code != http.StatusUnauthorized {
		t.Fatalf("public IP playback = %d, want 401", recPub.Code)
	}

	// 3. Explicitly denied Tailscale identity on LAN: still blocked (403).
	reqDenied := httptest.NewRequest(http.MethodPost, "/api/outputs/volume", nil)
	reqDenied.RemoteAddr = "10.42.0.5:41234"
	reqDenied.Header.Set("X-Forwarded-For", "192.168.10.42")
	reqDenied.Header.Set("Tailscale-User-Login", "stranger@denied.test")
	recDenied := httptest.NewRecorder()
	mux.ServeHTTP(recDenied, reqDenied)
	if recDenied.Code != http.StatusForbidden {
		t.Fatalf("denied Tailscale user on LAN = %d, want 403", recDenied.Code)
	}

	// 4. Direct untrusted remote addr spoofing X-Forwarded-For: blocked (401).
	reqSpoof := httptest.NewRequest(http.MethodPost, "/api/outputs/volume", nil)
	reqSpoof.RemoteAddr = "198.51.100.20:41234"
	reqSpoof.Header.Set("X-Forwarded-For", "192.168.10.42")
	recSpoof := httptest.NewRecorder()
	mux.ServeHTTP(recSpoof, reqSpoof)
	if recSpoof.Code != http.StatusUnauthorized {
		t.Fatalf("spoofed XFF from untrusted remote = %d, want 401", recSpoof.Code)
	}

	// 5. Cloud mode ignores AllowLANPlayback even if struct constructed directly.
	aCloud, err := NewAuthenticator(&config.Config{
		Mode:              "cloud",
		ListenAddr:        ":8080",
		AuthMode:          "tailscale",
		AllowLANPlayback:  true,
		TrustedProxyCIDRs: []string{"10.42.0.0/16"},
		LANAllowedCIDRs:   []string{"192.168.10.0/24"},
		DisableFFmpeg:     true,
	})
	if err != nil {
		t.Fatalf("NewAuthenticator(cloud) = %v", err)
	}
	recCloud := httptest.NewRecorder()
	aCloud.RequirePlaybackMutation(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("cloud mode must never bypass auth via AllowLANPlayback")
	})).ServeHTTP(recCloud, reqLAN)
	if recCloud.Code != http.StatusUnauthorized {
		t.Fatalf("cloud mode LAN playback = %d, want 401", recCloud.Code)
	}
}

func TestHybridIAPOAuthMode(t *testing.T) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	const kid = "hybrid-iap-key"
	xB := priv.PublicKey.X.Bytes()
	yB := priv.PublicKey.Y.Bytes()
	pad32 := func(b []byte) string {
		buf := make([]byte, 32)
		copy(buf[32-len(b):], b)
		return base64.RawURLEncoding.EncodeToString(buf)
	}

	jwkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]any{{
				"kid": kid,
				"kty": "EC",
				"crv": "P-256",
				"x":   pad32(xB),
				"y":   pad32(yB),
			}},
		})
	}))
	defer jwkSrv.Close()

	signIAP := func(claims map[string]any) string {
		hdrB, _ := json.Marshal(map[string]string{"alg": "ES256", "kid": kid})
		payB, _ := json.Marshal(claims)
		signingInput := base64.RawURLEncoding.EncodeToString(hdrB) + "." + base64.RawURLEncoding.EncodeToString(payB)
		digest := sha256.Sum256([]byte(signingInput))
		rInt, sInt, signErr := ecdsa.Sign(rand.Reader, priv, digest[:])
		if signErr != nil {
			t.Fatal(signErr)
		}
		sig := make([]byte, 64)
		rInt.FillBytes(sig[:32])
		sInt.FillBytes(sig[32:])
		return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig)
	}

	var (
		mu          sync.Mutex
		nextEmail   = "dj@example.org"
		issuedCodes = make(map[string]string)
		revokedAt   = make(map[string]int64)
		revokedLogs []string
	)
	idp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			_ = r.ParseForm()
			code := r.Form.Get("code")
			verifier := r.Form.Get("code_verifier")
			mu.Lock()
			challenge := issuedCodes[code]
			mu.Unlock()
			sum := sha256.Sum256([]byte(verifier))
			if challenge == "" || base64.RawURLEncoding.EncodeToString(sum[:]) != challenge {
				http.Error(w, "pkce mismatch", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "hybrid-tok-" + code,
				"expires_in":   3600,
				"token_type":   "Bearer",
			})
		case "/userinfo":
			mu.Lock()
			email := nextEmail
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"sub":            "1234567890123",
				"email":          email,
				"email_verified": true,
				"name":           "Hybrid DJ",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer idp.Close()

	const audience = "/projects/999/locations/europe-west1/services/djay-public"
	a, err := NewAuthenticator(&config.Config{
		Mode:               "cloud",
		ListenAddr:         ":8080",
		AuthMode:           "iap-oauth",
		AllowPublicDemo:    true,
		SessionSecret:      "hybrid-master-secret-32-bytes-ok",
		GoogleClientID:     "hybrid-client-id",
		GoogleClientSecret: "hybrid-client-secret",
		GoogleAuthURL:      idp.URL + "/auth",
		GoogleTokenURL:     idp.URL + "/token",
		GoogleUserInfoURL:  idp.URL + "/userinfo",
		IAPAudience:        audience,
		IAPJWKsURL:         jwkSrv.URL,
		AllowedDomains:     []string{"example.org"},
		AdminEmails:        []string{"boss@example.org"},
		DisableFFmpeg:      true,
	})
	if err != nil {
		t.Fatalf("NewAuthenticator(iap-oauth) = %v", err)
	}

	a.SetRevocationHooks(
		func(_ context.Context, p *Principal, iatNano int64) bool {
			mu.Lock()
			defer mu.Unlock()
			cut, ok := revokedAt[p.Subject]
			return ok && iatNano <= cut
		},
		func(_ context.Context, p *Principal, tsNano int64) {
			mu.Lock()
			defer mu.Unlock()
			revokedAt[p.Subject] = tsNano
			revokedLogs = append(revokedLogs, p.Subject)
		},
	)

	mux := http.NewServeMux()
	a.RegisterRoutes(mux)
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.Handle("GET /read", a.RequireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, _ := PrincipalFromContext(r.Context())
		writeJSON(w, http.StatusOK, p)
	})))
	mux.Handle("POST /user-profile", a.RequireUserMutation(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, _ := PrincipalFromContext(r.Context())
		writeJSON(w, http.StatusOK, p)
	})))
	mux.Handle("POST /admin-scan", a.RequireMutation(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})))

	appSrv := httptest.NewServer(mux)
	defer appSrv.Close()

	// 1. Unauthenticated read receives demo principal; user mutation -> 401.
	resAnonRead, err := http.Get(appSrv.URL + "/read")
	if err != nil {
		t.Fatal(err)
	}
	var anonP Principal
	_ = json.NewDecoder(resAnonRead.Body).Decode(&anonP)
	resAnonRead.Body.Close()
	if resAnonRead.StatusCode != http.StatusOK || anonP.AuthMethod != "demo" || anonP.IsAdmin {
		t.Fatalf("unexpected anon read: status=%d principal=%+v", resAnonRead.StatusCode, anonP)
	}
	resAnonMut, _ := http.Post(appSrv.URL+"/user-profile", "application/json", nil)
	resAnonMut.Body.Close()
	if resAnonMut.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anon RequireUserMutation = %d, want 401", resAnonMut.StatusCode)
	}

	// /auth/me advertises both oauth_configured and iap_configured in iap-oauth mode.
	resMeAnon, _ := http.Get(appSrv.URL + "/auth/me")
	var meAnon struct {
		Mode            string `json:"mode"`
		OAuthConfigured bool   `json:"oauth_configured"`
		IAPConfigured   bool   `json:"iap_configured"`
		AllowPublicDemo bool   `json:"allow_public_demo"`
	}
	_ = json.NewDecoder(resMeAnon.Body).Decode(&meAnon)
	resMeAnon.Body.Close()
	if meAnon.Mode != "iap-oauth" || !meAnon.OAuthConfigured || !meAnon.IAPConfigured || !meAnon.AllowPublicDemo {
		t.Fatalf("unexpected iap-oauth /auth/me: %+v", meAnon)
	}

	// 2. Valid IAP JWT: non-admin vs admin AdminAllowlist check.
	now := time.Now().UTC().Unix()
	nonAdminJWT := signIAP(map[string]any{
		"iss": "https://cloud.google.com/iap", "aud": audience,
		"sub": "accounts.google.com:1234567890123", "email": "dj@example.org",
		"iat": now - 10, "exp": now + 300,
	})
	reqIAPUser, _ := http.NewRequest(http.MethodPost, appSrv.URL+"/user-profile", nil)
	reqIAPUser.Header.Set(IAPAssertionHeader, nonAdminJWT)
	resIAPUser, err := http.DefaultClient.Do(reqIAPUser)
	if err != nil {
		t.Fatal(err)
	}
	var iapUserP Principal
	_ = json.NewDecoder(resIAPUser.Body).Decode(&iapUserP)
	resIAPUser.Body.Close()
	if resIAPUser.StatusCode != http.StatusOK || iapUserP.AuthMethod != "iap" || iapUserP.IsAdmin {
		t.Fatalf("unexpected non-admin IAP user: status=%d p=%+v", resIAPUser.StatusCode, iapUserP)
	}

	reqIAPAdminDeny, _ := http.NewRequest(http.MethodPost, appSrv.URL+"/admin-scan", nil)
	reqIAPAdminDeny.Header.Set(IAPAssertionHeader, nonAdminJWT)
	resIAPAdminDeny, _ := http.DefaultClient.Do(reqIAPAdminDeny)
	resIAPAdminDeny.Body.Close()
	if resIAPAdminDeny.StatusCode != http.StatusForbidden {
		t.Fatalf("non-admin IAP admin scan = %d, want 403", resIAPAdminDeny.StatusCode)
	}

	adminJWT := signIAP(map[string]any{
		"iss": "https://cloud.google.com/iap", "aud": audience,
		"sub": "accounts.google.com:99999", "email": "boss@example.org",
		"iat": now - 10, "exp": now + 300,
	})
	reqIAPAdminOK, _ := http.NewRequest(http.MethodPost, appSrv.URL+"/admin-scan", nil)
	reqIAPAdminOK.Header.Set(IAPAssertionHeader, adminJWT)
	resIAPAdminOK, _ := http.DefaultClient.Do(reqIAPAdminOK)
	resIAPAdminOK.Body.Close()
	if resIAPAdminOK.StatusCode != http.StatusOK {
		t.Fatalf("admin IAP admin scan = %d, want 200", resIAPAdminOK.StatusCode)
	}

	// 3. Unauthorized IAP JWT must fail closed (403) even when AllowPublicDemo=true!
	deniedJWT := signIAP(map[string]any{
		"iss": "https://cloud.google.com/iap", "aud": audience,
		"sub": "accounts.google.com:777", "email": "intruder@untrusted.invalid",
		"iat": now - 10, "exp": now + 300,
	})
	reqIAPForbidden, _ := http.NewRequest(http.MethodGet, appSrv.URL+"/read", nil)
	reqIAPForbidden.Header.Set(IAPAssertionHeader, deniedJWT)
	resIAPForbidden, _ := http.DefaultClient.Do(reqIAPForbidden)
	resIAPForbidden.Body.Close()
	if resIAPForbidden.StatusCode != http.StatusForbidden {
		t.Fatalf("unauthorized IAP JWT with AllowPublicDemo = %d, want 403", resIAPForbidden.StatusCode)
	}

	// 4. OAuth PKCE flow issues 7-day cookie.
	jar, _ := cookiejar.New(nil)
	cl := &http.Client{
		Jar: jar,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resLogin, err := cl.Get(appSrv.URL + "/auth/login")
	if err != nil {
		t.Fatal(err)
	}
	resLogin.Body.Close()
	loc, _ := url.Parse(resLogin.Header.Get("Location"))
	mu.Lock()
	issuedCodes["hybrid-code"] = loc.Query().Get("code_challenge")
	nextEmail = "dj@example.org"
	mu.Unlock()

	resCB, err := cl.Get(appSrv.URL + "/auth/callback?code=hybrid-code&state=" + url.QueryEscape(loc.Query().Get("state")))
	if err != nil {
		t.Fatal(err)
	}
	resCB.Body.Close()
	if resCB.StatusCode != http.StatusFound {
		t.Fatalf("OAuth callback = %d, want 302", resCB.StatusCode)
	}

	var sessionCookie *http.Cookie
	for _, c := range resCB.Cookies() {
		if c.Name == SessionCookieName {
			sessionCookie = c
			break
		}
	}
	if sessionCookie == nil || sessionCookie.MaxAge < int((6*24*time.Hour).Seconds()) {
		t.Fatalf("expected 7-day session cookie, got %+v", sessionCookie)
	}

	// Authenticated mutation via OAuth cookie works.
	resUserOK, err := cl.Post(appSrv.URL+"/user-profile", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	resUserOK.Body.Close()
	if resUserOK.StatusCode != http.StatusOK {
		t.Fatalf("OAuth cookie mutation = %d, want 200", resUserOK.StatusCode)
	}

	// 5. POST /auth/logout triggers revocation hook and immediately invalidates old cookie replay!
	resOut, err := cl.Post(appSrv.URL+"/auth/logout", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	resOut.Body.Close()
	if resOut.StatusCode != http.StatusOK {
		t.Fatalf("logout = %d, want 200", resOut.StatusCode)
	}

	mu.Lock()
	gotLogs := append([]string(nil), revokedLogs...)
	mu.Unlock()
	if len(gotLogs) != 1 || gotLogs[0] != "1234567890123" {
		t.Fatalf("expected logout hook for sub 1234567890123, got %v", gotLogs)
	}

	// Replay captured old session cookie -> must fail closed with 401!
	reqReplay, _ := http.NewRequest(http.MethodPost, appSrv.URL+"/user-profile", nil)
	reqReplay.AddCookie(sessionCookie)
	resReplay, err := http.DefaultClient.Do(reqReplay)
	if err != nil {
		t.Fatal(err)
	}
	resReplay.Body.Close()
	if resReplay.StatusCode != http.StatusUnauthorized {
		t.Fatalf("replayed revoked session cookie = %d, want 401", resReplay.StatusCode)
	}
}
