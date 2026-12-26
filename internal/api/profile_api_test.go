package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/jpaquay/djayjay-soundhub/internal/auth"
	"github.com/jpaquay/djayjay-soundhub/internal/config"
	"github.com/jpaquay/djayjay-soundhub/internal/profile"
	"github.com/jpaquay/djayjay-soundhub/web"
)

func TestProfileAPIIsolationCSRFAndLogoutRevocation(t *testing.T) {
	var (
		mu          sync.Mutex
		nextUser    = "alice@example.com"
		nextSub     = "100001"
		issuedCodes = make(map[string]string)
	)
	idp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			_ = r.ParseForm()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "tok-" + r.Form.Get("code"),
				"expires_in":   3600,
				"token_type":   "Bearer",
			})
		case "/userinfo":
			mu.Lock()
			email := nextUser
			sub := nextSub
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"sub":            sub,
				"email":          email,
				"email_verified": true,
				"name":           email,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer idp.Close()

	baseEnv := newTestEnv(t, nil)
	profStore, err := profile.OpenSQLite(":memory:")
	if err != nil {
		t.Fatalf("OpenSQLite = %v", err)
	}
	defer profStore.Close()

	cfg := config.Config{
		Mode:               "cloud",
		ListenAddr:         ":8888",
		AuthMode:           "iap-oauth",
		AllowPublicDemo:    true,
		SessionSecret:      "0123456789abcdef0123456789abcdef",
		GoogleClientID:     "client-id-123",
		GoogleClientSecret: "client-secret-xyz",
		GoogleAuthURL:      idp.URL + "/auth",
		GoogleTokenURL:     idp.URL + "/token",
		GoogleUserInfoURL:  idp.URL + "/userinfo",
		PublicBaseURL:      "http://127.0.0.1:8888",
		TrustedProxyCIDRs:  []string{"127.0.0.1/32"},
		DisableFFmpeg:      true,
	}

	authImpl, err := auth.NewAuthenticator(&cfg)
	if err != nil {
		t.Fatal(err)
	}
	authImpl.SetRevocationHooks(
		func(ctx context.Context, p *auth.Principal, iatNano int64) bool {
			uid, terr := profile.TenantID(p)
			if terr != nil {
				return false
			}
			return profStore.IsSessionRevoked(ctx, uid, iatNano)
		},
		func(ctx context.Context, p *auth.Principal, revokedAtNano int64) {
			uid, terr := profile.TenantID(p)
			if terr != nil {
				return
			}
			_ = profStore.RevokeSessionsBefore(ctx, uid, revokedAtNano)
		},
	)

	srv, err := NewServer(Dependencies{
		Config:    &cfg,
		Auth:      authImpl,
		Bus:       baseEnv.bus,
		Store:     baseEnv.store,
		Profiles:  profStore,
		Provider:  baseEnv.provider,
		Cache:     baseEnv.cache,
		Tokens:    baseEnv.tokens,
		Router:    baseEnv.router,
		StaticFS:  web.StaticFS,
		ArtDir:    baseEnv.artDir,
		MusicDirs: []string{baseEnv.musicDir},
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	cfg.PublicBaseURL = ts.URL
	cfg.GoogleRedirectURL = ts.URL + "/auth/callback"
	auth2, err := auth.NewAuthenticator(&cfg)
	if err != nil {
		t.Fatal(err)
	}
	auth2.SetRevocationHooks(
		func(ctx context.Context, p *auth.Principal, iatNano int64) bool {
			uid, terr := profile.TenantID(p)
			if terr != nil {
				return false
			}
			return profStore.IsSessionRevoked(ctx, uid, iatNano)
		},
		func(ctx context.Context, p *auth.Principal, revokedAtNano int64) {
			uid, terr := profile.TenantID(p)
			if terr != nil {
				return
			}
			_ = profStore.RevokeSessionsBefore(ctx, uid, revokedAtNano)
		},
	)
	srv2, err := NewServer(Dependencies{
		Config:    &cfg,
		Auth:      auth2,
		Bus:       baseEnv.bus,
		Store:     baseEnv.store,
		Profiles:  profStore,
		Provider:  baseEnv.provider,
		Cache:     baseEnv.cache,
		Tokens:    baseEnv.tokens,
		Router:    baseEnv.router,
		StaticFS:  web.StaticFS,
		ArtDir:    baseEnv.artDir,
		MusicDirs: []string{baseEnv.musicDir},
	})
	if err != nil {
		t.Fatal(err)
	}
	ts.Config.Handler = srv2.Handler()

	// 1. Unauthenticated demo visitor gets 401 on all /api/profile* endpoints.
	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/profile", ""},
		{http.MethodPut, "/api/profile", `{"display_name":"Anon"}`},
		{http.MethodGet, "/api/profile/crates", ""},
		{http.MethodPost, "/api/profile/crates", `{"name":"Anon"}`},
		{http.MethodGet, "/api/profile/cues/demo-1", ""},
		{http.MethodPut, "/api/profile/cues/demo-1", `{"bpm":128}`},
	} {
		req, _ := http.NewRequest(tc.method, ts.URL+tc.path, strings.NewReader(tc.body))
		if tc.body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		res, reqErr := http.DefaultClient.Do(req)
		if reqErr != nil {
			t.Fatal(reqErr)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusUnauthorized {
			t.Fatalf("anon %s %s = %d, want 401", tc.method, tc.path, res.StatusCode)
		}
	}

	// Capabilities advertise profile_backend=sqlite & auth_mode=iap-oauth.
	resCap, err := http.Get(ts.URL + "/api/capabilities")
	if err != nil {
		t.Fatal(err)
	}
	var capBody struct {
		OK             bool   `json:"ok"`
		ProfileBackend string `json:"profile_backend"`
		Security       struct {
			AuthMode string `json:"auth_mode"`
		} `json:"security"`
	}
	_ = json.NewDecoder(resCap.Body).Decode(&capBody)
	resCap.Body.Close()
	if !capBody.OK || capBody.ProfileBackend != "sqlite" || capBody.Security.AuthMode != "iap-oauth" {
		t.Fatalf("unexpected /api/capabilities: %+v", capBody)
	}

	// 2. Cross-origin PUT /api/profile -> 403 CSRF.
	reqCSRF, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/profile", strings.NewReader(`{"display_name":"Evil"}`))
	reqCSRF.Header.Set("Content-Type", "application/json")
	reqCSRF.Header.Set("Origin", "https://evil.invalid")
	reqCSRF.Header.Set("Sec-Fetch-Site", "cross-site")
	resCSRF, err := http.DefaultClient.Do(reqCSRF)
	if err != nil {
		t.Fatal(err)
	}
	resCSRF.Body.Close()
	if resCSRF.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin PUT /api/profile = %d, want 403", resCSRF.StatusCode)
	}

	loginAs := func(email, sub, code string) (*http.Client, *http.Cookie) {
		jar, _ := cookiejar.New(nil)
		cl := &http.Client{
			Jar: jar,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
		rLogin, lerr := cl.Get(ts.URL + "/auth/login")
		if lerr != nil {
			t.Fatal(lerr)
		}
		rLogin.Body.Close()
		loc, _ := url.Parse(rLogin.Header.Get("Location"))
		mu.Lock()
		issuedCodes[code] = loc.Query().Get("code_challenge")
		nextUser = email
		nextSub = sub
		mu.Unlock()
		rCB, cerr := cl.Get(ts.URL + "/auth/callback?code=" + code + "&state=" + url.QueryEscape(loc.Query().Get("state")))
		if cerr != nil {
			t.Fatal(cerr)
		}
		rCB.Body.Close()
		var sessCookie *http.Cookie
		for _, c := range rCB.Cookies() {
			if c.Name == auth.SessionCookieName {
				sessCookie = c
			}
		}
		if rCB.StatusCode != http.StatusFound || sessCookie == nil {
			t.Fatalf("loginAs(%s) status=%d cookie=%v", email, rCB.StatusCode, sessCookie)
		}
		return cl, sessCookie
	}

	clientA, cookieA := loginAs("alice@example.com", "100001", "code-a")
	clientB, _ := loginAs("bob@example.com", "200002", "code-b")

	// 3. Round-trip User A profile prefs, MIDI mappings, cloud crate, track cues, export.
	reqPutProf, _ := http.NewRequest(
		http.MethodPut,
		ts.URL+"/api/profile",
		strings.NewReader(`{"display_name":"DJ Alice","preferences":{"theme":"daylight","density":"party","wave_zoom_sec":16,"auto_gain_target_lufs":-9,"crossfader_mode":"cut","routing_mode":"auto"},"midi_mappings":{"176:0:8":"crossfader"}}`),
	)
	reqPutProf.Header.Set("Content-Type", "application/json")
	reqPutProf.Header.Set("Origin", ts.URL)
	resPutProf, err := clientA.Do(reqPutProf)
	if err != nil {
		t.Fatal(err)
	}
	resPutProf.Body.Close()
	if resPutProf.StatusCode != http.StatusOK {
		t.Fatalf("PUT /api/profile A = %d", resPutProf.StatusCode)
	}

	reqCrateA, _ := http.NewRequest(
		http.MethodPost,
		ts.URL+"/api/profile/crates",
		strings.NewReader(`{"name":"Rooftop Warmup","tracks":[{"id":"1","source":"demo","title":"Horizon","bpm":122}]}`),
	)
	reqCrateA.Header.Set("Content-Type", "application/json")
	reqCrateA.Header.Set("Origin", ts.URL)
	resCrateA, err := clientA.Do(reqCrateA)
	if err != nil {
		t.Fatal(err)
	}
	var crateResp struct {
		Crate profile.SavedCrate `json:"crate"`
	}
	_ = json.NewDecoder(resCrateA.Body).Decode(&crateResp)
	resCrateA.Body.Close()
	if resCrateA.StatusCode != http.StatusCreated || crateResp.Crate.ID == "" {
		t.Fatalf("POST /api/profile/crates A = %d, crate=%+v", resCrateA.StatusCode, crateResp.Crate)
	}

	reqPutCues, _ := http.NewRequest(
		http.MethodPut,
		ts.URL+"/api/profile/cues/demo-1",
		strings.NewReader(`{"bpm":124,"key_camelot":"8A","hot_cues":[{"index":0,"pos_sec":8.5,"label":"Drop"}]}`),
	)
	reqPutCues.Header.Set("Content-Type", "application/json")
	reqPutCues.Header.Set("Origin", ts.URL)
	resPutCues, err := clientA.Do(reqPutCues)
	if err != nil {
		t.Fatal(err)
	}
	resPutCues.Body.Close()
	if resPutCues.StatusCode != http.StatusOK {
		t.Fatalf("PUT /api/profile/cues/demo-1 A = %d", resPutCues.StatusCode)
	}

	resExport, err := clientA.Get(ts.URL + "/api/profile/export")
	if err != nil {
		t.Fatal(err)
	}
	var exp profile.ProfileExport
	_ = json.NewDecoder(resExport.Body).Decode(&exp)
	resExport.Body.Close()
	if resExport.StatusCode != http.StatusOK || exp.Profile.DisplayName != "DJ Alice" || len(exp.Crates) != 1 || len(exp.TrackCues) != 1 {
		t.Fatalf("unexpected export for A: status=%d exp=%+v", resExport.StatusCode, exp)
	}

	// 4. Tenant isolation: User B cannot see or delete User A's crates or cues.
	reqDelB, _ := http.NewRequest(http.MethodDelete, ts.URL+"/api/profile/crates/"+crateResp.Crate.ID, nil)
	reqDelB.Header.Set("Origin", ts.URL)
	resDelB, _ := clientB.Do(reqDelB)
	resDelB.Body.Close()
	if resDelB.StatusCode != http.StatusNotFound {
		t.Fatalf("User B delete User A crate = %d, want 404", resDelB.StatusCode)
	}
	resGetCuesB, _ := clientB.Get(ts.URL + "/api/profile/cues/demo-1")
	resGetCuesB.Body.Close()
	if resGetCuesB.StatusCode != http.StatusNotFound {
		t.Fatalf("User B get User A cue = %d, want 404", resGetCuesB.StatusCode)
	}

	// 5. Logout revokes session and blocks captured cookie replay on /api/profile.
	reqLogout, _ := http.NewRequest(http.MethodPost, ts.URL+"/auth/logout", nil)
	reqLogout.Header.Set("Origin", ts.URL)
	resLogout, err := clientA.Do(reqLogout)
	if err != nil {
		t.Fatal(err)
	}
	resLogout.Body.Close()
	if resLogout.StatusCode != http.StatusOK {
		t.Fatalf("POST /auth/logout = %d", resLogout.StatusCode)
	}

	reqReplay, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/profile", nil)
	reqReplay.AddCookie(cookieA)
	resReplay, err := http.DefaultClient.Do(reqReplay)
	if err != nil {
		t.Fatal(err)
	}
	resReplay.Body.Close()
	if resReplay.StatusCode != http.StatusUnauthorized {
		t.Fatalf("replayed revoked cookie on GET /api/profile = %d, want 401", resReplay.StatusCode)
	}
}
