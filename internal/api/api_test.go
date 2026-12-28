package api

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"

	"github.com/jpaquay/djayjay-soundhub/internal/auth"
	"github.com/jpaquay/djayjay-soundhub/internal/catalog"
	"github.com/jpaquay/djayjay-soundhub/internal/config"
	"github.com/jpaquay/djayjay-soundhub/internal/events"
	"github.com/jpaquay/djayjay-soundhub/internal/media"
	"github.com/jpaquay/djayjay-soundhub/internal/outputs"
	"github.com/jpaquay/djayjay-soundhub/internal/security"
	"github.com/jpaquay/djayjay-soundhub/internal/stream"
	"github.com/jpaquay/djayjay-soundhub/web"
)

type fakeRelayProc struct {
	stdinW  *io.PipeWriter
	stdinR  *io.PipeReader
	stdoutW *io.PipeWriter
	stdoutR *io.PipeReader
	done    chan struct{}
}

func newFakeRelayProc() *fakeRelayProc {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		buf := make([]byte, 4096)
		for {
			n, err := inR.Read(buf)
			if n > 0 {
				_, _ = outW.Write([]byte("MP3FRAME"))
			}
			if err != nil {
				_ = outW.Close()
				return
			}
		}
	}()
	return &fakeRelayProc{
		stdinW:  inW,
		stdinR:  inR,
		stdoutW: outW,
		stdoutR: outR,
		done:    done,
	}
}

func (p *fakeRelayProc) Stdin() io.WriteCloser { return p.stdinW }
func (p *fakeRelayProc) Stdout() io.ReadCloser { return p.stdoutR }
func (p *fakeRelayProc) Wait() error {
	<-p.done
	return nil
}
func (p *fakeRelayProc) Kill() error {
	_ = p.stdinW.Close()
	_ = p.stdinR.Close()
	_ = p.stdoutW.Close()
	return nil
}

func makeMinimalWAV(durationSec int) []byte {
	sr := 8000
	dataLen := sr * 2 * durationSec
	buf := bytes.NewBuffer(make([]byte, 0, 44+dataLen))
	buf.WriteString("RIFF")
	var u32 [4]byte
	putU32 := func(v uint32) {
		u32[0] = byte(v)
		u32[1] = byte(v >> 8)
		u32[2] = byte(v >> 16)
		u32[3] = byte(v >> 24)
		buf.Write(u32[:])
	}
	putU16 := func(v uint16) {
		buf.WriteByte(byte(v))
		buf.WriteByte(byte(v >> 8))
	}
	putU32(uint32(36 + dataLen))
	buf.WriteString("WAVEfmt ")
	putU32(16)
	putU16(1)
	putU16(1)
	putU32(uint32(sr))
	putU32(uint32(sr * 2))
	putU16(2)
	putU16(16)
	buf.WriteString("data")
	putU32(uint32(dataLen))
	buf.Write(make([]byte, dataLen))
	return buf.Bytes()
}

type testEnv struct {
	srv      *Server
	ts       *httptest.Server
	store    *catalog.Store
	bus      *events.Bus
	tokens   *stream.TokenStore
	relay    *stream.RelayManager
	router   *outputs.OutputRouter
	provider *media.CompositeProvider
	local    *media.LocalProvider
	cache    *media.LRUCache
	musicDir string
	artDir   string
	wavID    int64
	m4pID    int64
	artHash  string
}

func newTestEnv(t *testing.T, mutateCfg func(*config.Config)) *testEnv {
	t.Helper()
	tmp := t.TempDir()
	musicDir := filepath.Join(tmp, "music")
	dataDir := filepath.Join(tmp, "data")
	artDir := filepath.Join(tmp, "art")
	cacheDir := filepath.Join(tmp, "cache")
	for _, d := range []string{musicDir, dataDir, artDir, cacheDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	wavData := makeMinimalWAV(1)
	if err := os.WriteFile(filepath.Join(musicDir, "track_one.wav"), wavData, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(musicDir, "locked.m4p"), []byte("ftypM4P "), 0o644); err != nil {
		t.Fatal(err)
	}

	artBytes := []byte("\xff\xd8\xff\xe0FAKEJPEG")
	artSum := sha256.Sum256(artBytes)
	artHash := hex.EncodeToString(artSum[:])
	if err := os.WriteFile(filepath.Join(artDir, artHash+".jpg"), artBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{
		Mode:                "local",
		ListenAddr:          "127.0.0.1:8888",
		StreamListenAddr:    "127.0.0.1:8889",
		StreamPublicBaseURL: "http://127.0.0.1:8889",
		BasePath:            "/",
		MusicDirs:           []string{musicDir},
		DataDir:             dataDir,
		CacheMaxBytes:       16 * 1024 * 1024,
		AuthMode:            "none",
		PublicBaseURL:       "http://127.0.0.1:8888",
		TrustedProxyCIDRs:   []string{"127.0.0.1/32", "::1/128"},
		LANAllowedCIDRs:     []string{"127.0.0.1/32", "::1/128"},
		DisableFFmpeg:       true,
	}
	if mutateCfg != nil {
		mutateCfg(cfg)
	}
	cfg.Normalize()

	store, err := catalog.Open(filepath.Join(dataDir, "catalog.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	ctx := context.Background()
	wavID, err := store.UpsertTrack(ctx, catalog.Track{
		Path:           "track_one.wav",
		Source:         "local",
		Title:          "Solaris Pulse",
		Artist:         "Netdev Synth",
		Album:          "Warehouse 01",
		Genre:          "House",
		DurationMs:     1000,
		SampleRate:     8000,
		Format:         "wav",
		PlayableReason: "native",
		FileSize:       int64(len(wavData)),
		ArtHash:        artHash,
		BPM:            124.0,
		KeyCamelot:     "8A",
	})
	if err != nil {
		t.Fatal(err)
	}
	m4pID, err := store.UpsertTrack(ctx, catalog.Track{
		Path:           "locked.m4p",
		Source:         "local",
		Title:          "DRM Locked",
		Artist:         "Legacy Store",
		Format:         "m4p",
		PlayableReason: "drm_m4p",
		FileSize:       8,
	})
	if err != nil {
		t.Fatal(err)
	}

	bus := events.NewBus(8)
	t.Cleanup(bus.Close)

	authenticator, err := auth.NewAuthenticator(cfg)
	if err != nil {
		t.Fatal(err)
	}
	cache, err := media.NewLRUCache(cacheDir, cfg.CacheMaxBytes)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cache.Close() })

	localProv, err := media.NewLocalProvider(media.LocalConfig{
		Roots:         []string{musicDir},
		ArtDir:        artDir,
		Cache:         cache,
		DisableFFmpeg: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = localProv.Close() })

	provider := media.NewCompositeProvider(localProv, nil)
	tokens := stream.NewTokenStore(stream.DefaultTokenConfig())
	relay := stream.NewRelayManager(tokens, stream.RelayConfig{
		ProcessFactory: func(_ []string) (stream.RelayProcess, error) {
			return newFakeRelayProc(), nil
		},
	})
	t.Cleanup(relay.CloseAll)

	router := outputs.NewOutputRouter(outputs.OutputRouterConfig{
		Relay:         relay,
		Tokens:        tokens,
		Provider:      provider,
		Cache:         cache,
		TrackLookup:   func(c context.Context, id int64) (*catalog.Track, error) { return store.GetTrack(c, id) },
		EventBus:      bus,
		StreamBaseURL: cfg.StreamPublicBaseURL,
	})

	srv, err := NewServer(Dependencies{
		Config:    cfg,
		Auth:      authenticator,
		Bus:       bus,
		Store:     store,
		Provider:  provider,
		Cache:     cache,
		Tokens:    tokens,
		Relay:     relay,
		Router:    router,
		StaticFS:  web.StaticFS,
		ArtDir:    artDir,
		MusicDirs: []string{musicDir},
	})
	if err != nil {
		t.Fatal(err)
	}

	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	return &testEnv{
		srv:      srv,
		ts:       ts,
		store:    store,
		bus:      bus,
		tokens:   tokens,
		relay:    relay,
		router:   router,
		provider: provider,
		local:    localProv,
		cache:    cache,
		musicDir: musicDir,
		artDir:   artDir,
		wavID:    wavID,
		m4pID:    m4pID,
		artHash:  artHash,
	}
}

func TestStaticAssetsManifestGzipAndSecurityHeaders(t *testing.T) {
	mockFS := fstest.MapFS{
		"index.html": &fstest.MapFile{
			Data: []byte(`<!doctype html><html><head><meta name="asset-v" content="__ASSET_V__"><link rel="stylesheet" href="./css/app.css?v=__ASSET_V__"></head><body><script type="module" src="./js/app.js?v=__ASSET_V__"></script></body></html>`),
		},
		"sw.js": &fstest.MapFile{
			Data: []byte(`const CACHE = 'djayjay-' + '__ASSET_V__';` + strings.Repeat(" // pad", 300)),
		},
		"css/app.css": &fstest.MapFile{
			Data: []byte("body { color: #fff; }\n" + strings.Repeat("/* pad */\n", 200)),
		},
		"js/app.js": &fstest.MapFile{
			Data: []byte("export const ok = true;\n"),
		},
	}

	sh, err := NewStaticHandler(mockFS, "/soundhub")
	if err != nil {
		t.Fatal(err)
	}

	handler := security.SecurityHeadersMiddleware(sh, false)
	ts := httptest.NewServer(handler)
	defer ts.Close()

	// 1. index.html: no-cache, __ASSET_V__ rewritten, base-path injected, CSP header
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/", nil)
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	bodyBytes, _ := io.ReadAll(resp.Body)
	resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET / status=%d", resp.StatusCode)
	}
	if cc := resp.Header.Get("Cache-Control"); cc != "no-cache" {
		t.Fatalf("index.html Cache-Control=%q, want no-cache", cc)
	}
	if csp := resp.Header.Get("Content-Security-Policy"); csp != security.CSPPolicy {
		t.Fatalf("missing strict CSP header: %q", csp)
	}
	htmlStr := string(bodyBytes)
	if strings.Contains(htmlStr, "__ASSET_V__") {
		t.Fatalf("index.html still contains __ASSET_V__: %s", htmlStr)
	}
	if !strings.Contains(htmlStr, `<meta name="base-path" content="/soundhub">`) {
		t.Fatalf("index.html missing base-path meta: %s", htmlStr)
	}
	etag := resp.Header.Get("ETag")
	if etag == "" {
		t.Fatal("missing ETag on index.html")
	}

	// 2. ETag 304 Not Modified
	req304, _ := http.NewRequest(http.MethodGet, ts.URL+"/", nil)
	req304.Header.Set("If-None-Match", etag)
	resp304, err := http.DefaultClient.Do(req304)
	if err != nil {
		t.Fatal(err)
	}
	resp304.Body.Close()
	if resp304.StatusCode != http.StatusNotModified {
		t.Fatalf("If-None-Match status=%d, want 304", resp304.StatusCode)
	}

	// 3. Versioned CSS with pre-compressed gzip + immutable caching
	cssURL := ts.URL + "/css/app.css?v=" + sh.fileHashes["css/app.css"]
	reqGZ, _ := http.NewRequest(http.MethodGet, cssURL, nil)
	reqGZ.Header.Set("Accept-Encoding", "gzip")
	cl := &http.Client{Transport: &http.Transport{DisableCompression: true}}
	respGZ, err := cl.Do(reqGZ)
	if err != nil {
		t.Fatal(err)
	}
	gzBytes, _ := io.ReadAll(respGZ.Body)
	respGZ.Body.Close()

	if respGZ.Header.Get("Content-Encoding") != "gzip" {
		t.Fatalf("expected gzip Content-Encoding, got %q", respGZ.Header.Get("Content-Encoding"))
	}
	if cc := respGZ.Header.Get("Cache-Control"); cc != "public, max-age=31536000, immutable" {
		t.Fatalf("versioned css Cache-Control=%q", cc)
	}
	zr, err := gzip.NewReader(bytes.NewReader(gzBytes))
	if err != nil {
		t.Fatal(err)
	}
	plainCSS, err := io.ReadAll(zr)
	zr.Close()
	if err != nil || !strings.Contains(string(plainCSS), "body { color: #fff; }") {
		t.Fatalf("gunzip css failed: %v", err)
	}

	// 4. sw.js rewritten & no-cache
	reqSW, _ := http.NewRequest(http.MethodGet, ts.URL+"/sw.js", nil)
	reqSW.Header.Set("Accept-Encoding", "identity")
	respSW, err := cl.Do(reqSW)
	if err != nil {
		t.Fatal(err)
	}
	swBytes, _ := io.ReadAll(respSW.Body)
	respSW.Body.Close()
	if respSW.Header.Get("Cache-Control") != "no-cache" {
		t.Fatalf("sw.js Cache-Control=%q", respSW.Header.Get("Cache-Control"))
	}
	if strings.Contains(string(swBytes), "__ASSET_V__") {
		t.Fatalf("sw.js still contains __ASSET_V__: %s", string(swBytes))
	}

	// 5. Blocked dotfiles / traversal keep strict CSP headers
	for _, bad := range []string{"/.env", "/../go.mod", "/js/app.js.map"} {
		rBad, err := http.Get(ts.URL + bad)
		if err != nil {
			t.Fatal(err)
		}
		rBad.Body.Close()
		if rBad.StatusCode != http.StatusForbidden {
			t.Fatalf("GET %s status=%d, want 403", bad, rBad.StatusCode)
		}
		if rBad.Header.Get("Content-Security-Policy") != security.CSPPolicy {
			t.Fatalf("403 missing CSP header on %s", bad)
		}
	}
}

func TestAPIAllCanonicalRoutesAndFlows(t *testing.T) {
	env := newTestEnv(t, nil)

	// /healthz & /api/capabilities & /api/status
	for _, path := range []string{"/healthz", "/api/capabilities", "/api/status", "/api/outputs"} {
		res, err := http.Get(env.ts.URL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status=%d", path, res.StatusCode)
		}
		if res.Header.Get("Content-Security-Policy") != security.CSPPolicy {
			t.Fatalf("GET %s missing CSP", path)
		}
	}

	// Unknown /api/ path -> 404 with CSP
	res404, err := http.Get(env.ts.URL + "/api/does-not-exist")
	if err != nil {
		t.Fatal(err)
	}
	res404.Body.Close()
	if res404.StatusCode != http.StatusNotFound || res404.Header.Get("Content-Security-Policy") != security.CSPPolicy {
		t.Fatalf("unknown api 404 check failed: status=%d", res404.StatusCode)
	}

	// /api/tracks search & /api/tracks/{id} & stream-info
	resTracks, err := http.Get(env.ts.URL + "/api/tracks?q=Solaris")
	if err != nil {
		t.Fatal(err)
	}
	var tracksPayload struct {
		OK     bool            `json:"ok"`
		Tracks []catalog.Track `json:"tracks"`
		Total  int             `json:"total"`
	}
	if err := json.NewDecoder(resTracks.Body).Decode(&tracksPayload); err != nil {
		t.Fatal(err)
	}
	resTracks.Body.Close()
	if !tracksPayload.OK || len(tracksPayload.Tracks) != 1 || tracksPayload.Tracks[0].ID != env.wavID {
		t.Fatalf("unexpected tracks search: %+v", tracksPayload)
	}

	resTrack, err := http.Get(fmt.Sprintf("%s/api/tracks/%d", env.ts.URL, env.wavID))
	if err != nil {
		t.Fatal(err)
	}
	resTrack.Body.Close()
	if resTrack.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/tracks/{id} status=%d", resTrack.StatusCode)
	}

	resInfo, err := http.Get(fmt.Sprintf("%s/api/tracks/%d/stream-info", env.ts.URL, env.wavID))
	if err != nil {
		t.Fatal(err)
	}
	var infoBody map[string]any
	_ = json.NewDecoder(resInfo.Body).Decode(&infoBody)
	resInfo.Body.Close()
	if infoBody["playable"] != true {
		t.Fatalf("stream-info playable=%v", infoBody)
	}

	// /api/audio/{id}: 206 Range + 422 on DRM .m4p
	reqRange, _ := http.NewRequest(http.MethodGet, fmt.Sprintf("%s/api/audio/%d", env.ts.URL, env.wavID), nil)
	reqRange.Header.Set("Range", "bytes=0-43")
	resAudio, err := http.DefaultClient.Do(reqRange)
	if err != nil {
		t.Fatal(err)
	}
	audioSlice, _ := io.ReadAll(resAudio.Body)
	resAudio.Body.Close()
	if resAudio.StatusCode != http.StatusPartialContent || len(audioSlice) != 44 || !bytes.HasPrefix(audioSlice, []byte("RIFF")) {
		t.Fatalf("Range audio failed: status=%d len=%d", resAudio.StatusCode, len(audioSlice))
	}

	resDRM, err := http.Get(fmt.Sprintf("%s/api/audio/%d", env.ts.URL, env.m4pID))
	if err != nil {
		t.Fatal(err)
	}
	resDRM.Body.Close()
	if resDRM.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("DRM .m4p status=%d, want 422", resDRM.StatusCode)
	}

	// /api/art/{id}
	resArt, err := http.Get(fmt.Sprintf("%s/api/art/%d", env.ts.URL, env.wavID))
	if err != nil {
		t.Fatal(err)
	}
	artBody, _ := io.ReadAll(resArt.Body)
	resArt.Body.Close()
	if resArt.StatusCode != http.StatusOK || resArt.Header.Get("Content-Type") != "image/jpeg" || !bytes.Contains(artBody, []byte("FAKEJPEG")) {
		t.Fatalf("GET /api/art failed: status=%d ct=%q", resArt.StatusCode, resArt.Header.Get("Content-Type"))
	}

	// Cross-origin CSRF blocked on POST
	reqCSRF, _ := http.NewRequest(http.MethodPost, env.ts.URL+"/api/crates", strings.NewReader(`{"name":"CrossSite"}`))
	reqCSRF.Header.Set("Content-Type", "application/json")
	reqCSRF.Header.Set("Sec-Fetch-Site", "cross-site")
	resCSRF, err := http.DefaultClient.Do(reqCSRF)
	if err != nil {
		t.Fatal(err)
	}
	resCSRF.Body.Close()
	if resCSRF.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-site POST status=%d, want 403", resCSRF.StatusCode)
	}

	// Crates CRUD: POST -> GET -> PUT -> DELETE
	resCrateCreate, err := http.Post(env.ts.URL+"/api/crates", "application/json", strings.NewReader(fmt.Sprintf(`{"name":"Peak Hour","track_ids":[%d]}`, env.wavID)))
	if err != nil {
		t.Fatal(err)
	}
	var crateResp struct {
		OK bool  `json:"ok"`
		ID int64 `json:"id"`
	}
	_ = json.NewDecoder(resCrateCreate.Body).Decode(&crateResp)
	resCrateCreate.Body.Close()
	if resCrateCreate.StatusCode != http.StatusCreated || crateResp.ID <= 0 {
		t.Fatalf("POST /api/crates status=%d resp=%+v", resCrateCreate.StatusCode, crateResp)
	}

	resCrateGet, err := http.Get(fmt.Sprintf("%s/api/crates/%d", env.ts.URL, crateResp.ID))
	if err != nil {
		t.Fatal(err)
	}
	resCrateGet.Body.Close()
	if resCrateGet.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/crates/{id} status=%d", resCrateGet.StatusCode)
	}

	reqCratePut, _ := http.NewRequest(http.MethodPut, fmt.Sprintf("%s/api/crates/%d", env.ts.URL, crateResp.ID), strings.NewReader(fmt.Sprintf(`{"name":"Peak Hour v2","track_ids":[%d]}`, env.wavID)))
	reqCratePut.Header.Set("Content-Type", "application/json")
	resCratePut, err := http.DefaultClient.Do(reqCratePut)
	if err != nil {
		t.Fatal(err)
	}
	resCratePut.Body.Close()
	if resCratePut.StatusCode != http.StatusOK {
		t.Fatalf("PUT /api/crates/{id} status=%d", resCratePut.StatusCode)
	}

	// DJ Analysis & Peaks PUT/GET
	reqAn, _ := http.NewRequest(http.MethodPut, fmt.Sprintf("%s/api/dj/analysis/%d", env.ts.URL, env.wavID), strings.NewReader(`{"bpm":126.5,"key_camelot":"9A","key_confidence":0.95,"lufs_integrated":-11.2,"replay_gain_db":-2.8,"provenance":"measured"}`))
	reqAn.Header.Set("Content-Type", "application/json")
	resAn, err := http.DefaultClient.Do(reqAn)
	if err != nil {
		t.Fatal(err)
	}
	resAn.Body.Close()
	if resAn.StatusCode != http.StatusOK {
		t.Fatalf("PUT /api/dj/analysis status=%d", resAn.StatusCode)
	}
	resAnGet, err := http.Get(fmt.Sprintf("%s/api/dj/analysis/%d", env.ts.URL, env.wavID))
	if err != nil {
		t.Fatal(err)
	}
	resAnGet.Body.Close()
	if resAnGet.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/dj/analysis status=%d", resAnGet.StatusCode)
	}

	peaksB64 := base64.StdEncoding.EncodeToString([]byte{10, 20, 30, 40, 50, 60, 70, 80})
	reqPeaks, _ := http.NewRequest(http.MethodPut, fmt.Sprintf("%s/api/dj/peaks/%d", env.ts.URL, env.wavID), strings.NewReader(fmt.Sprintf(`{"peaks_b64":%q,"sample_rate":44100,"bins_per_sec":100,"duration_ms":1000}`, peaksB64)))
	reqPeaks.Header.Set("Content-Type", "application/json")
	resPeaks, err := http.DefaultClient.Do(reqPeaks)
	if err != nil {
		t.Fatal(err)
	}
	resPeaks.Body.Close()
	if resPeaks.StatusCode != http.StatusOK {
		t.Fatalf("PUT /api/dj/peaks status=%d", resPeaks.StatusCode)
	}
	resPeaksBin, err := http.Get(fmt.Sprintf("%s/api/dj/peaks/%d?format=bin", env.ts.URL, env.wavID))
	if err != nil {
		t.Fatal(err)
	}
	binData, _ := io.ReadAll(resPeaksBin.Body)
	resPeaksBin.Body.Close()
	if resPeaksBin.StatusCode != http.StatusOK || len(binData) != 8 {
		t.Fatalf("GET /api/dj/peaks?format=bin status=%d len=%d", resPeaksBin.StatusCode, len(binData))
	}

	// Set plan (excludes DRM)
	resPlan, err := http.Post(env.ts.URL+"/api/dj/set-plan", "application/json", strings.NewReader(fmt.Sprintf(`{"arc":"harmonic","track_ids":[%d,%d]}`, env.wavID, env.m4pID)))
	if err != nil {
		t.Fatal(err)
	}
	var planBody struct {
		OK      bool  `json:"ok"`
		Tracks  []any `json:"tracks"`
		Skipped []any `json:"skipped"`
	}
	_ = json.NewDecoder(resPlan.Body).Decode(&planBody)
	resPlan.Body.Close()
	if !planBody.OK || len(planBody.Tracks) != 1 || len(planBody.Skipped) != 1 {
		t.Fatalf("POST /api/dj/set-plan unexpected: %+v", planBody)
	}

	// Library scan sync
	resScan, err := http.Post(env.ts.URL+"/api/library/scan?sync=1", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	resScan.Body.Close()
	if resScan.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/library/scan?sync=1 status=%d", resScan.StatusCode)
	}

	// Stream token mint -> validate -> revoke
	resTok, err := http.Post(env.ts.URL+"/api/stream/token", "application/json", strings.NewReader(fmt.Sprintf(`{"target_id":"spk1","kind":"track","track_id":%d,"ext":"wav"}`, env.wavID)))
	if err != nil {
		t.Fatal(err)
	}
	var tokResp struct {
		OK    bool   `json:"ok"`
		Token string `json:"token"`
	}
	_ = json.NewDecoder(resTok.Body).Decode(&tokResp)
	resTok.Body.Close()
	if !tokResp.OK || tokResp.Token == "" {
		t.Fatalf("POST /api/stream/token failed: %+v", tokResp)
	}
	resTokGet, err := http.Get(fmt.Sprintf("%s/api/stream/token/%s?kind=track&resource_id=%d&ext=wav", env.ts.URL, tokResp.Token, env.wavID))
	if err != nil {
		t.Fatal(err)
	}
	resTokGet.Body.Close()
	if resTokGet.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/stream/token/{tok} status=%d", resTokGet.StatusCode)
	}
	reqTokDel, _ := http.NewRequest(http.MethodDelete, env.ts.URL+"/api/stream/token/"+tokResp.Token, nil)
	resTokDel, err := http.DefaultClient.Do(reqTokDel)
	if err != nil {
		t.Fatal(err)
	}
	resTokDel.Body.Close()
	if resTokDel.StatusCode != http.StatusOK {
		t.Fatalf("DELETE /api/stream/token/{tok} status=%d", resTokDel.StatusCode)
	}

	// Relay start -> chunk (204, 409 stale, 413 oversized, 404 unknown) -> stop
	resRStart, err := http.Post(env.ts.URL+"/api/relay/start", "application/json", strings.NewReader(`{"sample_rate":48000,"channels":2,"format":"s16le","target_id":"room1"}`))
	if err != nil {
		t.Fatal(err)
	}
	var relayResp struct {
		OK        bool   `json:"ok"`
		SessionID string `json:"session_id"`
	}
	_ = json.NewDecoder(resRStart.Body).Decode(&relayResp)
	resRStart.Body.Close()
	if !relayResp.OK || relayResp.SessionID == "" {
		t.Fatalf("POST /api/relay/start failed: %+v", relayResp)
	}

	reqChunk, _ := http.NewRequest(http.MethodPost, fmt.Sprintf("%s/api/relay/%s/chunk", env.ts.URL, relayResp.SessionID), bytes.NewReader(make([]byte, 320)))
	reqChunk.Header.Set("X-Relay-Seq", "1")
	resChunk, err := http.DefaultClient.Do(reqChunk)
	if err != nil {
		t.Fatal(err)
	}
	resChunk.Body.Close()
	if resChunk.StatusCode != http.StatusNoContent {
		t.Fatalf("POST /api/relay/{sid}/chunk status=%d, want 204", resChunk.StatusCode)
	}

	reqStale, _ := http.NewRequest(http.MethodPost, fmt.Sprintf("%s/api/relay/%s/chunk", env.ts.URL, relayResp.SessionID), bytes.NewReader(make([]byte, 320)))
	reqStale.Header.Set("X-Relay-Seq", "1")
	resStale, _ := http.DefaultClient.Do(reqStale)
	resStale.Body.Close()
	if resStale.StatusCode != http.StatusConflict {
		t.Fatalf("stale relay seq status=%d, want 409", resStale.StatusCode)
	}

	reqBig, _ := http.NewRequest(http.MethodPost, fmt.Sprintf("%s/api/relay/%s/chunk", env.ts.URL, relayResp.SessionID), bytes.NewReader(make([]byte, 70000)))
	reqBig.Header.Set("X-Relay-Seq", "2")
	resBig, _ := http.DefaultClient.Do(reqBig)
	resBig.Body.Close()
	if resBig.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized relay chunk status=%d, want 413", resBig.StatusCode)
	}

	reqUnknown, _ := http.NewRequest(http.MethodPost, env.ts.URL+"/api/relay/missing-sid/chunk", bytes.NewReader(make([]byte, 64)))
	reqUnknown.Header.Set("X-Relay-Seq", "1")
	resUnknown, _ := http.DefaultClient.Do(reqUnknown)
	resUnknown.Body.Close()
	if resUnknown.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown relay sid status=%d, want 404", resUnknown.StatusCode)
	}

	resRStop, err := http.Post(fmt.Sprintf("%s/api/relay/%s/stop", env.ts.URL, relayResp.SessionID), "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	resRStop.Body.Close()
	if resRStop.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/relay/{sid}/stop status=%d", resRStop.StatusCode)
	}

	// Panic mute & delete crate
	resStop, err := http.Post(env.ts.URL+"/api/outputs/stop", "application/json", strings.NewReader(`{"panic":true}`))
	if err != nil {
		t.Fatal(err)
	}
	resStop.Body.Close()
	if resStop.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/outputs/stop panic status=%d", resStop.StatusCode)
	}

	reqCrateDel, _ := http.NewRequest(http.MethodDelete, fmt.Sprintf("%s/api/crates/%d", env.ts.URL, crateResp.ID), nil)
	resCrateDel, err := http.DefaultClient.Do(reqCrateDel)
	if err != nil {
		t.Fatal(err)
	}
	resCrateDel.Body.Close()
	if resCrateDel.StatusCode != http.StatusOK {
		t.Fatalf("DELETE /api/crates/{id} status=%d", resCrateDel.StatusCode)
	}

	// SSE stream test
	sseCtx, sseCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer sseCancel()
	reqSSE, _ := http.NewRequestWithContext(sseCtx, http.MethodGet, env.ts.URL+"/api/events", nil)
	resSSE, err := http.DefaultClient.Do(reqSSE)
	if err != nil {
		t.Fatal(err)
	}
	defer resSSE.Body.Close()
	if resSSE.StatusCode != http.StatusOK || !strings.Contains(resSSE.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("SSE headers unexpected: status=%d ct=%q", resSSE.StatusCode, resSSE.Header.Get("Content-Type"))
	}
	sc := bufio.NewScanner(resSSE.Body)
	var seenID bool
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "id:") {
			seenID = true
			break
		}
	}
	if !seenID {
		t.Fatal("expected initial SSE frame with id:")
	}
}

func TestPublicDemoReadOnlyAndCloudOAuthFlow(t *testing.T) {
	// 1. Cloud Public Demo read-only mode
	demoEnv := newTestEnv(t, func(cfg *config.Config) {
		cfg.Mode = "cloud"
		cfg.ListenAddr = "0.0.0.0:8888"
		cfg.StreamListenAddr = ""
		cfg.AuthMode = "none"
		cfg.AllowPublicDemo = true
	})

	resTracks, err := http.Get(demoEnv.ts.URL + "/api/tracks")
	if err != nil {
		t.Fatal(err)
	}
	resTracks.Body.Close()
	if resTracks.StatusCode != http.StatusOK {
		t.Fatalf("public demo read /api/tracks status=%d", resTracks.StatusCode)
	}

	resSetPlan, err := http.Post(demoEnv.ts.URL+"/api/dj/set-plan", "application/json", strings.NewReader(`{"arc":"harmonic"}`))
	if err != nil {
		t.Fatal(err)
	}
	resSetPlan.Body.Close()
	if resSetPlan.StatusCode != http.StatusOK {
		t.Fatalf("public demo read-only /api/dj/set-plan status=%d", resSetPlan.StatusCode)
	}

	for _, mut := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPost, "/api/library/scan", `{}`},
		{http.MethodPost, "/api/crates", `{"name":"x"}`},
		{http.MethodPost, "/api/outputs/select", `{"family":"browser"}`},
		{http.MethodPut, "/api/dj/analysis/" + strconv.FormatInt(demoEnv.wavID, 10), `{"bpm":120}`},
	} {
		req, _ := http.NewRequest(mut.method, demoEnv.ts.URL+mut.path, strings.NewReader(mut.body))
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusForbidden {
			t.Fatalf("public demo %s %s status=%d, want 403", mut.method, mut.path, res.StatusCode)
		}
	}

	// 2. Cloud Google OAuth PKCE flow with mock IdP
	privKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: privKey}, (&jose.SignerOptions{}).WithType("JWT"))
	if err != nil {
		t.Fatal(err)
	}

	var idpEmail = "alice@example.com"
	var lastNonce string
	idpMux := http.NewServeMux()
	idpMux.HandleFunc("/auth", func(w http.ResponseWriter, r *http.Request) {
		state := r.URL.Query().Get("state")
		lastNonce = r.URL.Query().Get("nonce")
		cb := r.URL.Query().Get("redirect_uri")
		http.Redirect(w, r, fmt.Sprintf("%s?code=authcode-123&state=%s", cb, state), http.StatusFound)
	})
	idpMux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		idTok, _ := jwt.Signed(signer).Claims(map[string]any{
			"iss":            "https://accounts.google.com",
			"aud":            "client-id-123",
			"sub":            "sub-alice",
			"email":          idpEmail,
			"email_verified": true,
			"nonce":          lastNonce,
			"exp":            time.Now().Add(time.Hour).Unix(),
		}).Serialize()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "mock-access-tok",
			"id_token":     idTok,
			"token_type":   "Bearer",
			"expires_in":   3600,
		})
	})
	idpMux.HandleFunc("/userinfo", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"sub":            "sub-alice",
			"email":          idpEmail,
			"email_verified": true,
			"name":           "Alice DJ",
		})
	})
	idpSrv := httptest.NewServer(idpMux)
	defer idpSrv.Close()

	var oauthURL string
	oauthEnv := newTestEnv(t, func(cfg *config.Config) {
		cfg.Mode = "cloud"
		cfg.ListenAddr = "0.0.0.0:8888"
		cfg.StreamListenAddr = ""
		cfg.AuthMode = "google-oauth"
		cfg.GoogleClientID = "client-id-123"
		cfg.GoogleClientSecret = "client-secret-xyz"
		cfg.SessionSecret = "0123456789abcdef0123456789abcdef"
		cfg.AllowedEmails = []string{"alice@example.com"}
		cfg.GoogleAuthURL = idpSrv.URL + "/auth"
		cfg.GoogleTokenURL = idpSrv.URL + "/token"
		cfg.GoogleUserInfoURL = idpSrv.URL + "/userinfo"
		cfg.PublicBaseURL = "http://127.0.0.1:8888"
		cfg.GoogleRedirectURL = "http://127.0.0.1:8888/auth/callback"
	})
	// Re-point oauth redirect to the actual httptest server URL for full end-to-end cookie jar test
	oauthURL = oauthEnv.ts.URL
	cfg2 := *oauthEnv.srv.cfg
	cfg2.PublicBaseURL = oauthURL
	cfg2.GoogleRedirectURL = oauthURL + "/auth/callback"
	auth2, err := auth.NewAuthenticator(&cfg2)
	if err != nil {
		t.Fatal(err)
	}
	srv2, err := NewServer(Dependencies{
		Config:    &cfg2,
		Auth:      auth2,
		Bus:       oauthEnv.bus,
		Store:     oauthEnv.store,
		Provider:  oauthEnv.provider,
		Cache:     oauthEnv.cache,
		Tokens:    oauthEnv.tokens,
		Relay:     oauthEnv.relay,
		Router:    oauthEnv.router,
		StaticFS:  web.StaticFS,
		ArtDir:    oauthEnv.artDir,
		MusicDirs: []string{oauthEnv.musicDir},
	})
	if err != nil {
		t.Fatal(err)
	}
	ts2 := httptest.NewServer(srv2.Handler())
	defer ts2.Close()
	cfg2.PublicBaseURL = ts2.URL
	cfg2.GoogleRedirectURL = ts2.URL + "/auth/callback"
	auth3, err := auth.NewAuthenticator(&cfg2)
	if err != nil {
		t.Fatal(err)
	}
	srv3, err := NewServer(Dependencies{
		Config:    &cfg2,
		Auth:      auth3,
		Bus:       oauthEnv.bus,
		Store:     oauthEnv.store,
		Provider:  oauthEnv.provider,
		Cache:     oauthEnv.cache,
		Tokens:    oauthEnv.tokens,
		Relay:     oauthEnv.relay,
		Router:    oauthEnv.router,
		StaticFS:  web.StaticFS,
		ArtDir:    oauthEnv.artDir,
		MusicDirs: []string{oauthEnv.musicDir},
	})
	if err != nil {
		t.Fatal(err)
	}
	ts2.Config.Handler = srv3.Handler()

	// Unauth mutation -> 401
	resUnauth, err := http.Post(ts2.URL+"/api/crates", "application/json", strings.NewReader(`{"name":"denied"}`))
	if err != nil {
		t.Fatal(err)
	}
	resUnauth.Body.Close()
	if resUnauth.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauth mutation status=%d, want 401", resUnauth.StatusCode)
	}

	// Allowed user OAuth PKCE login -> 200 /auth/me
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	resLogin, err := client.Get(ts2.URL + "/auth/login")
	if err != nil {
		t.Fatal(err)
	}
	resLogin.Body.Close()
	if resLogin.StatusCode != http.StatusOK {
		t.Fatalf("OAuth login redirect chain status=%d", resLogin.StatusCode)
	}

	resMe, err := client.Get(ts2.URL + "/auth/me")
	if err != nil {
		t.Fatal(err)
	}
	var meBody struct {
		Authenticated bool            `json:"authenticated"`
		Principal     *auth.Principal `json:"principal"`
	}
	_ = json.NewDecoder(resMe.Body).Decode(&meBody)
	resMe.Body.Close()
	if !meBody.Authenticated || meBody.Principal == nil || meBody.Principal.Email != "alice@example.com" {
		t.Fatalf("OAuth /auth/me unexpected: %+v", meBody)
	}

	// Denied user OAuth callback -> 403
	idpEmail = "mallory@example.com"
	jar2, _ := cookiejar.New(nil)
	client2 := &http.Client{Jar: jar2}
	resDenied, err := client2.Get(ts2.URL + "/auth/login")
	if err != nil {
		t.Fatal(err)
	}
	resDenied.Body.Close()
	if resDenied.StatusCode != http.StatusForbidden {
		t.Fatalf("denied OAuth user status=%d, want 403", resDenied.StatusCode)
	}
}

func TestSecurityTxtAndCloudRunUserVsAdminAuth(t *testing.T) {
	var idpEmail = "dj@example.com"
	idpMux := http.NewServeMux()
	idpMux.HandleFunc("/auth", func(w http.ResponseWriter, r *http.Request) {
		state := r.URL.Query().Get("state")
		cb := r.URL.Query().Get("redirect_uri")
		http.Redirect(w, r, fmt.Sprintf("%s?code=authcode-123&state=%s", cb, state), http.StatusFound)
	})
	idpMux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "mock-access-" + idpEmail,
			"token_type":   "Bearer",
			"expires_in":   3600,
		})
	})
	idpMux.HandleFunc("/userinfo", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"sub":            "sub-" + idpEmail,
			"email":          idpEmail,
			"email_verified": true,
			"name":           idpEmail,
		})
	})
	idpSrv := httptest.NewServer(idpMux)
	defer idpSrv.Close()

	baseEnv := newTestEnv(t, nil)
	cfg := config.Config{
		Mode:               "cloud",
		ListenAddr:         ":8888",
		AuthMode:           "google-oauth",
		AllowPublicDemo:    true,
		SessionSecret:      "0123456789abcdef0123456789abcdef",
		GoogleClientID:     "client-id-123",
		GoogleClientSecret: "client-secret-xyz",
		GoogleAuthURL:      idpSrv.URL + "/auth",
		GoogleTokenURL:     idpSrv.URL + "/token",
		GoogleUserInfoURL:  idpSrv.URL + "/userinfo",
		AdminEmails:        []string{"admin@example.com"},
		PublicBaseURL:      "https://djay.netdev.be",
		TrustedProxyCIDRs:  []string{"127.0.0.1/32"},
		DisableFFmpeg:      true,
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
		Relay:     baseEnv.relay,
		Router:    baseEnv.router,
		StaticFS:  web.StaticFS,
		ArtDir:    baseEnv.artDir,
		MusicDirs: []string{baseEnv.musicDir},
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. /.well-known/security.txt & HSTS preload + COOP + CORP + X-Frame-Options
	recSec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recSec, httptest.NewRequest(http.MethodGet, "/.well-known/security.txt", nil))
	if recSec.Code != http.StatusOK {
		t.Fatalf("security.txt status=%d, want 200", recSec.Code)
	}
	if ct := recSec.Header().Get("Content-Type"); !strings.Contains(ct, "text/plain") {
		t.Fatalf("security.txt content-type=%q", ct)
	}
	secBody := recSec.Body.String()
	for _, want := range []string{
		"Contact: mailto:security@netdev.be",
		"Canonical: https://djay.netdev.be/.well-known/security.txt",
		"Policy: https://github.com/jpaquay/djayjay-soundhub/blob/main/SECURITY.md",
		"Expires: 2027-12-31T23:59:59Z",
	} {
		if !strings.Contains(secBody, want) {
			t.Fatalf("security.txt missing %q in:\n%s", want, secBody)
		}
	}
	if hsts := recSec.Header().Get("Strict-Transport-Security"); hsts != "max-age=63072000; includeSubDomains; preload" {
		t.Fatalf("HSTS = %q", hsts)
	}
	if xfo := recSec.Header().Get("X-Frame-Options"); xfo != "DENY" {
		t.Fatalf("X-Frame-Options = %q", xfo)
	}
	if coop := recSec.Header().Get("Cross-Origin-Opener-Policy"); coop != "same-origin-allow-popups" {
		t.Fatalf("COOP = %q", coop)
	}
	if corp := recSec.Header().Get("Cross-Origin-Resource-Policy"); corp != "same-origin" {
		t.Fatalf("CORP = %q", corp)
	}

	// 2. /api/capabilities exposes allow_public_demo
	recCap := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recCap, httptest.NewRequest(http.MethodGet, "/api/capabilities", nil))
	var capJSON struct {
		AllowPublicDemo bool `json:"allow_public_demo"`
	}
	_ = json.NewDecoder(recCap.Body).Decode(&capJSON)
	if !capJSON.AllowPublicDemo {
		t.Fatal("expected allow_public_demo=true in /api/capabilities")
	}

	// 3. Unauthenticated Cloud Run GFE request to admin route -> 401 AND preserves HSTS!
	reqUnauth := httptest.NewRequest(http.MethodPost, "/api/library/scan", strings.NewReader(`{}`))
	reqUnauth.RemoteAddr = "169.254.1.2:44300"
	reqUnauth.Host = "djay.netdev.be"
	reqUnauth.Header.Set("Origin", "https://djay.netdev.be")
	reqUnauth.Header.Set("Sec-Fetch-Site", "same-origin")
	recUnauth := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recUnauth, reqUnauth)
	if recUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated admin route = %d, want 401", recUnauth.Code)
	}
	if recUnauth.Header().Get("Strict-Transport-Security") != "max-age=63072000; includeSubDomains; preload" {
		t.Fatalf("401 error response lost HSTS: %q", recUnauth.Header().Get("Strict-Transport-Security"))
	}

	// 4. End-to-end OAuth session on httptest.Server to verify user vs admin split & crate isolation
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	cfgLive := cfg
	cfgLive.PublicBaseURL = ts.URL
	cfgLive.GoogleRedirectURL = ts.URL + "/auth/callback"
	authLive, err := auth.NewAuthenticator(&cfgLive)
	if err != nil {
		t.Fatal(err)
	}
	srvLive, err := NewServer(Dependencies{
		Config:    &cfgLive,
		Auth:      authLive,
		Bus:       baseEnv.bus,
		Store:     baseEnv.store,
		Provider:  baseEnv.provider,
		Cache:     baseEnv.cache,
		Tokens:    baseEnv.tokens,
		Relay:     baseEnv.relay,
		Router:    baseEnv.router,
		StaticFS:  web.StaticFS,
		ArtDir:    baseEnv.artDir,
		MusicDirs: []string{baseEnv.musicDir},
	})
	if err != nil {
		t.Fatal(err)
	}
	ts.Config.Handler = srvLive.Handler()

	loginClient := func(email string) *http.Client {
		idpEmail = email
		jar, _ := cookiejar.New(nil)
		cl := &http.Client{Jar: jar}
		res, err := cl.Get(ts.URL + "/auth/login")
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("login %s status=%d", email, res.StatusCode)
		}
		return cl
	}

	djClient := loginClient("dj@example.com")
	adminClient := loginClient("admin@example.com")

	postWithOrigin := func(cl *http.Client, urlStr, body string) (*http.Response, error) {
		req, err := http.NewRequest(http.MethodPost, urlStr, strings.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", ts.URL)
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		return cl.Do(req)
	}

	// Non-admin user can create crate (201) & update analysis (200), but gets 403 on admin scan.
	resCrate, err := postWithOrigin(djClient, ts.URL+"/api/crates", fmt.Sprintf(`{"name":"DJ Set","track_ids":[%d]}`, baseEnv.wavID))
	if err != nil {
		t.Fatal(err)
	}
	var crateOut struct {
		ID    int64 `json:"id"`
		Crate struct {
			Owner string `json:"owner"`
		} `json:"crate"`
	}
	_ = json.NewDecoder(resCrate.Body).Decode(&crateOut)
	resCrate.Body.Close()
	if resCrate.StatusCode != http.StatusCreated || crateOut.Crate.Owner != "dj@example.com" {
		t.Fatalf("non-admin crate create failed: status=%d out=%+v", resCrate.StatusCode, crateOut)
	}

	// Anonymous demo visitor must NOT see dj@example.com's private crate.
	resDemoCrates, _ := http.Get(ts.URL + "/api/crates")
	var demoCrates struct {
		Crates []catalog.Crate `json:"crates"`
	}
	_ = json.NewDecoder(resDemoCrates.Body).Decode(&demoCrates)
	resDemoCrates.Body.Close()
	for _, c := range demoCrates.Crates {
		if c.ID == crateOut.ID {
			t.Fatalf("demo visitor saw private crate %+v", c)
		}
	}

	// Non-admin user gets 403 on admin route POST /api/library/scan.
	resDJScan, _ := postWithOrigin(djClient, ts.URL+"/api/library/scan?sync=1", `{}`)
	resDJScan.Body.Close()
	if resDJScan.StatusCode != http.StatusForbidden {
		t.Fatalf("non-admin POST /api/library/scan = %d, want 403", resDJScan.StatusCode)
	}

	// Admin user gets 200 on admin route POST /api/library/scan?sync=1.
	resAdminScan, _ := postWithOrigin(adminClient, ts.URL+"/api/library/scan?sync=1", `{}`)
	resAdminScan.Body.Close()
	if resAdminScan.StatusCode != http.StatusOK {
		t.Fatalf("admin POST /api/library/scan = %d, want 200", resAdminScan.StatusCode)
	}
}

func TestLANPlaybackRouteWiringAndCSRFFailClosed(t *testing.T) {
	env := newTestEnv(t, func(cfg *config.Config) {
		cfg.Mode = "local"
		cfg.ListenAddr = ":8888"
		cfg.AuthMode = "tailscale"
		cfg.AllowPublicDemo = true
		cfg.AllowLANPlayback = true
		cfg.TrustedProxyCIDRs = []string{"10.42.0.0/16", "127.0.0.1/32"}
		cfg.LANAllowedCIDRs = []string{"192.168.10.0/24", "100.64.0.0/10", "127.0.0.1/32"}
		cfg.AllowedEmails = []string{"owner@example.com"}
	})

	// 1. Same-origin LAN client can POST /api/outputs/select (browser -> 200).
	reqSelect := httptest.NewRequest(http.MethodPost, "/api/outputs/select", strings.NewReader(`{"family":"browser"}`))
	reqSelect.RemoteAddr = "10.42.0.9:50001"
	reqSelect.Host = "booth.example"
	reqSelect.Header.Set("Content-Type", "application/json")
	reqSelect.Header.Set("X-Forwarded-For", "192.168.10.50")
	reqSelect.Header.Set("Origin", "http://booth.example")
	reqSelect.Header.Set("Sec-Fetch-Site", "same-origin")
	recSelect := httptest.NewRecorder()
	env.srv.Handler().ServeHTTP(recSelect, reqSelect)
	if recSelect.Code != http.StatusOK {
		t.Fatalf("LAN POST /api/outputs/select = %d body=%s, want 200", recSelect.Code, recSelect.Body.String())
	}

	// 2. Cross-site LAN client blocked by CSRF (403).
	reqCSRF := httptest.NewRequest(http.MethodPost, "/api/outputs/select", strings.NewReader(`{"family":"browser"}`))
	reqCSRF.RemoteAddr = "10.42.0.9:50001"
	reqCSRF.Host = "booth.example"
	reqCSRF.Header.Set("Content-Type", "application/json")
	reqCSRF.Header.Set("X-Forwarded-For", "192.168.10.50")
	reqCSRF.Header.Set("Origin", "https://evil.example")
	reqCSRF.Header.Set("Sec-Fetch-Site", "cross-site")
	recCSRF := httptest.NewRecorder()
	env.srv.Handler().ServeHTTP(recCSRF, reqCSRF)
	if recCSRF.Code != http.StatusForbidden {
		t.Fatalf("cross-site LAN playback = %d, want 403", recCSRF.Code)
	}

	// 3. Public IP blocked on /api/outputs/volume (401).
	reqPubVol := httptest.NewRequest(http.MethodPost, "/api/outputs/volume", strings.NewReader(`{"target_id":"sonos:x","volume_pct":20}`))
	reqPubVol.RemoteAddr = "10.42.0.9:50001"
	reqPubVol.Host = "booth.example"
	reqPubVol.Header.Set("Content-Type", "application/json")
	reqPubVol.Header.Set("X-Forwarded-For", "203.0.113.55")
	recPubVol := httptest.NewRecorder()
	env.srv.Handler().ServeHTTP(recPubVol, reqPubVol)
	if recPubVol.Code != http.StatusUnauthorized {
		t.Fatalf("public IP POST /api/outputs/volume = %d, want 401", recPubVol.Code)
	}

	// 4. Unauthenticated LAN client still blocked on admin POST /api/library/scan (401).
	reqScan := httptest.NewRequest(http.MethodPost, "/api/library/scan", strings.NewReader(`{}`))
	reqScan.RemoteAddr = "10.42.0.9:50001"
	reqScan.Host = "booth.example"
	reqScan.Header.Set("Content-Type", "application/json")
	reqScan.Header.Set("X-Forwarded-For", "192.168.10.50")
	recScan := httptest.NewRecorder()
	env.srv.Handler().ServeHTTP(recScan, reqScan)
	if recScan.Code != http.StatusUnauthorized {
		t.Fatalf("LAN POST /api/library/scan = %d, want 401", recScan.Code)
	}

	// 5. /api/capabilities reports allow_lan_playback=true and outputs.stream_ready.
	recCap := httptest.NewRecorder()
	env.srv.Handler().ServeHTTP(recCap, httptest.NewRequest(http.MethodGet, "/api/capabilities", nil))
	var capBody struct {
		AllowLANPlayback bool `json:"allow_lan_playback"`
		Outputs          struct {
			StreamReady bool `json:"stream_ready"`
		} `json:"outputs"`
	}
	_ = json.NewDecoder(recCap.Body).Decode(&capBody)
	if !capBody.AllowLANPlayback {
		t.Fatalf("expected allow_lan_playback=true in /api/capabilities")
	}

	// 6. Cast rescan & wake require playback auth and return 503 when Cast is unconfigured (not 404).
	reqRescan := httptest.NewRequest(http.MethodPost, "/api/outputs/cast/rescan", strings.NewReader(`{}`))
	reqRescan.RemoteAddr = "10.42.0.9:50001"
	reqRescan.Host = "booth.example"
	reqRescan.Header.Set("Content-Type", "application/json")
	reqRescan.Header.Set("X-Forwarded-For", "192.168.10.50")
	reqRescan.Header.Set("Origin", "http://booth.example")
	reqRescan.Header.Set("Sec-Fetch-Site", "same-origin")
	recRescan := httptest.NewRecorder()
	env.srv.Handler().ServeHTTP(recRescan, reqRescan)
	if recRescan.Code != http.StatusServiceUnavailable {
		t.Fatalf("LAN POST /api/outputs/cast/rescan = %d, want 503", recRescan.Code)
	}

	reqWakePub := httptest.NewRequest(http.MethodPost, "/api/outputs/cast/wake", strings.NewReader(`{"target_id":"cast-1"}`))
	reqWakePub.RemoteAddr = "10.42.0.9:50001"
	reqWakePub.Host = "booth.example"
	reqWakePub.Header.Set("Content-Type", "application/json")
	reqWakePub.Header.Set("X-Forwarded-For", "203.0.113.55")
	recWakePub := httptest.NewRecorder()
	env.srv.Handler().ServeHTTP(recWakePub, reqWakePub)
	if recWakePub.Code != http.StatusUnauthorized {
		t.Fatalf("public IP POST /api/outputs/cast/wake = %d, want 401", recWakePub.Code)
	}
}

type mockAPISSHOpener struct {
	data map[string][]byte
}

func (m *mockAPISSHOpener) OpenRemoteFile(_ context.Context, absRemotePath string) (io.ReadCloser, error) {
	b, ok := m.data[absRemotePath]
	if !ok {
		return nil, media.ErrNotFound
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

func (m *mockAPISSHOpener) Close() error { return nil }

func TestSFTPAudioCapabilityAndStreamingRoute(t *testing.T) {
	env := newTestEnv(t, nil)
	wavBytes := makeMinimalWAV(1)
	sftpProv, err := media.NewSFTPProvider(media.SFTPConfig{
		Host:          "192.168.10.25",
		Port:          22,
		User:          "reader",
		Root:          "/volume1/music",
		Cache:         env.cache,
		DisableFFmpeg: true,
		Opener: &mockAPISSHOpener{
			data: map[string][]byte{
				"/volume1/music/NAS/groove.wav": wavBytes,
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	env.provider.SetSFTP(sftpProv)

	tid, err := env.store.UpsertTrack(context.Background(), catalog.Track{
		Path:           "NAS/groove.wav",
		Source:         "sftp",
		Title:          "NAS Groove",
		Artist:         "Storage Unit",
		DurationMs:     1000,
		Format:         "wav",
		PlayableReason: "native",
		FileSize:       int64(len(wavBytes)),
	})
	if err != nil {
		t.Fatal(err)
	}

	// Verify sftp_library capability is advertised.
	resCap, err := http.Get(env.ts.URL + "/api/capabilities")
	if err != nil {
		t.Fatal(err)
	}
	var capBody map[string]any
	_ = json.NewDecoder(resCap.Body).Decode(&capBody)
	resCap.Body.Close()
	if capBody["sftp_library"] != true {
		t.Fatalf("expected sftp_library=true, got %v", capBody["sftp_library"])
	}

	// Verify Range GET /api/audio/{id} streams the remote SFTP payload cleanly.
	req, _ := http.NewRequest(http.MethodGet, fmt.Sprintf("%s/api/audio/%d", env.ts.URL, tid), nil)
	req.Header.Set("Range", "bytes=0-11")
	resAudio, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	slice, _ := io.ReadAll(resAudio.Body)
	resAudio.Body.Close()
	if resAudio.StatusCode != http.StatusPartialContent || string(slice[:4]) != "RIFF" {
		t.Fatalf("SFTP audio Range GET failed: status=%d body=%q", resAudio.StatusCode, string(slice))
	}
}

func TestTriggerScanPrioritizesExternalCatalogDBOverMusicDirs(t *testing.T) {
	extDir := t.TempDir()
	extDBPath := filepath.Join(extDir, "external.sqlite")
	extStore, err := catalog.Open(extDBPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := extStore.UpsertTrack(context.Background(), catalog.Track{
		Path:           "SynAck/from_external.mp3",
		Source:         "sftp",
		Title:          "External Import Track",
		Artist:         "NAS Artist",
		DurationMs:     180000,
		Format:         "mp3",
		PlayableReason: "native",
		FileSize:       1024,
	}); err != nil {
		_ = extStore.Close()
		t.Fatal(err)
	}
	if err := extStore.Close(); err != nil {
		t.Fatal(err)
	}

	env := newTestEnv(t, func(cfg *config.Config) {
		cfg.ExternalCatalogDB = extDBPath
		cfg.MediaSource = "sftp"
	})

	rep, err := env.srv.TriggerScan(context.Background())
	if err != nil {
		t.Fatalf("TriggerScan error = %v", err)
	}
	if rep.Added < 1 {
		t.Fatalf("expected external catalog import to add >= 1 track even with non-empty MusicDirs, got %+v", rep)
	}
	res, err := env.store.Search(context.Background(), catalog.SearchOpts{
		Query: "External Import Track",
		Limit: 5,
	})
	if err != nil {
		t.Fatalf("Search error = %v", err)
	}
	if res.Total < 1 || len(res.Tracks) < 1 || res.Tracks[0].Source != "sftp" {
		t.Fatalf("expected imported sftp track, got total=%d tracks=%+v", res.Total, res.Tracks)
	}
}
