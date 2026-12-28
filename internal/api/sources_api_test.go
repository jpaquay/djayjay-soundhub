package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jpaquay/djayjay-soundhub/internal/auth"
	"github.com/jpaquay/djayjay-soundhub/internal/config"
	"github.com/jpaquay/djayjay-soundhub/web"
)

func TestCloudModeDisablesPersonalMediaServerIsolation(t *testing.T) {
	baseEnv := newTestEnv(t, nil)

	cfg := config.Config{
		Mode:            "cloud",
		ListenAddr:      ":8888",
		AuthMode:        "token",
		AuthToken:       "test-token-0123456789abcdef",
		AllowPublicDemo: true,
		SubsonicURL:     "https://music.example",
		SubsonicUser:    "alice",
		SubsonicPass:    "synth-pass-only",
		DisableFFmpeg:   true,
	}
	authImpl, err := auth.NewAuthenticator(&cfg)
	if err != nil {
		t.Fatal(err)
	}
	srv, err := NewServer(Dependencies{
		Config:    &cfg,
		Auth:      authImpl,
		Bus:       baseEnv.bus,
		Store:     baseEnv.store,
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

	// 1. Capabilities must fail-closed with subsonic_enabled=false and subsonic_connected=false in cloud mode.
	for _, capPath := range []string{"/api/capabilities", "/api/sources/capabilities"} {
		resp, err := http.Get(ts.URL + capPath)
		if err != nil {
			t.Fatalf("GET %s: %v", capPath, err)
		}
		var payload map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
			resp.Body.Close()
			t.Fatalf("decode %s: %v", capPath, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status = %d", capPath, resp.StatusCode)
		}
		src := payload
		if nested, ok := payload["sources"].(map[string]any); ok {
			src = nested
		}
		if src["subsonic_enabled"] != false || src["subsonic_connected"] != false {
			t.Fatalf("%s exposed subsonic in cloud mode: %+v", capPath, src)
		}
	}

	// 2. Anonymous demo visitors receive 401 on all personal media server / subsonic endpoints.
	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/sources/media-server", ""},
		{http.MethodPost, "/api/sources/media-server/connect", `{"url":"https://music.example","username":"alice","password":"pw"}`},
		{http.MethodPost, "/api/sources/media-server/disconnect", `{}`},
		{http.MethodGet, "/api/sources/subsonic/tracks?q=test", ""},
		{http.MethodGet, "/api/sources/subsonic/playlists", ""},
		{http.MethodGet, "/api/sources/subsonic/playlists/p1", ""},
		{http.MethodGet, "/api/sources/subsonic/stream/s1", ""},
	} {
		req, _ := http.NewRequest(tc.method, ts.URL+tc.path, strings.NewReader(tc.body))
		if tc.body != "" {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Origin", ts.URL)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", tc.method, tc.path, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("demo %s %s = %d, want 401", tc.method, tc.path, resp.StatusCode)
		}

		// 3. Even authenticated users receive 403 fail-closed in multi-tenant cloud mode.
		authReq, _ := http.NewRequest(tc.method, ts.URL+tc.path, strings.NewReader(tc.body))
		authReq.Header.Set("Authorization", "Bearer "+cfg.AuthToken)
		if tc.body != "" {
			authReq.Header.Set("Content-Type", "application/json")
			authReq.Header.Set("Origin", ts.URL)
		}
		authResp, err := http.DefaultClient.Do(authReq)
		if err != nil {
			t.Fatalf("auth %s %s: %v", tc.method, tc.path, err)
		}
		authResp.Body.Close()
		if authResp.StatusCode != http.StatusForbidden {
			t.Fatalf("auth %s %s = %d, want 403", tc.method, tc.path, authResp.StatusCode)
		}
	}
}
