package api

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jpaquay/djayjay-soundhub/internal/auth"
	"github.com/jpaquay/djayjay-soundhub/internal/catalog"
	"github.com/jpaquay/djayjay-soundhub/internal/config"
	"github.com/jpaquay/djayjay-soundhub/internal/events"
	"github.com/jpaquay/djayjay-soundhub/internal/media"
	"github.com/jpaquay/djayjay-soundhub/internal/outputs"
	"github.com/jpaquay/djayjay-soundhub/internal/profile"
	"github.com/jpaquay/djayjay-soundhub/internal/scanner"
	"github.com/jpaquay/djayjay-soundhub/internal/security"
	"github.com/jpaquay/djayjay-soundhub/internal/sources"
	"github.com/jpaquay/djayjay-soundhub/internal/stream"
)

const (
	maxJSONBodyBytes  = 1 << 20 // 1 MiB
	maxRelayChunkBody = 64 * 1024
)

// Dependencies groups all backend subsystems wired into the HTTP API Server.
type Dependencies struct {
	Config    *config.Config
	Auth      auth.Authenticator
	Bus       *events.Bus
	Store     *catalog.Store
	Profiles  profile.Store
	Provider  media.Provider
	Cache     *media.LRUCache
	Tokens    *stream.TokenStore
	Relay     *stream.RelayManager
	Sonos     *outputs.SonosClient
	Cast      *outputs.CastClient
	Router    *outputs.OutputRouter
	Sources   *sources.Service
	StaticFS  fs.FS
	ArtDir    string
	MusicDirs []string
	Logger    *slog.Logger
}

// Server exposes the full DJayJay SoundHub HTTP control plane, static assets,
// authentication routes, SSE stream, media Range endpoints, and output routing.
type Server struct {
	cfg            *config.Config
	auth           auth.Authenticator
	bus            *events.Bus
	store          *catalog.Store
	profiles       profile.Store
	provider       media.Provider
	cache          *media.LRUCache
	tokens         *stream.TokenStore
	relay          *stream.RelayManager
	sonos          *outputs.SonosClient
	cast           *outputs.CastClient
	router         *outputs.OutputRouter
	sources        *sources.Service
	static         *StaticHandler
	artDir         string
	musicDirs      []string
	logger         *slog.Logger
	trustedProxies []*net.IPNet
	rateAPI        *security.RateLimiter
	rateStrict     *security.RateLimiter
	rateRelay      *security.RateLimiter
	startedAt      time.Time

	scanMu   sync.Mutex
	scanning atomic.Bool
	lastScan *scanner.ScanReport
	handler  http.Handler
}

// NewServer constructs and wires the HTTP API handler with security middlewares.
func NewServer(deps Dependencies) (*Server, error) {
	if deps.Config == nil {
		return nil, errors.New("api: Config is required")
	}
	if deps.Auth == nil {
		return nil, errors.New("api: Auth is required")
	}
	if deps.Store == nil {
		return nil, errors.New("api: Store is required")
	}
	if deps.StaticFS == nil {
		return nil, errors.New("api: StaticFS is required")
	}

	trustedProxies, err := config.ParseCIDRs(deps.Config.TrustedProxyCIDRs)
	if err != nil {
		return nil, err
	}

	staticHandler, err := NewStaticHandler(deps.StaticFS, deps.Config.BasePath)
	if err != nil {
		return nil, err
	}

	logger := deps.Logger
	if logger == nil {
		logger = slog.Default()
	}

	musicDirs := deps.MusicDirs
	if len(musicDirs) == 0 {
		musicDirs = deps.Config.MusicDirs
	}

	srcSvc := deps.Sources
	if srcSvc == nil {
		srcSvc = sources.NewService(deps.Config, deps.Store)
	}

	s := &Server{
		cfg:            deps.Config,
		auth:           deps.Auth,
		bus:            deps.Bus,
		store:          deps.Store,
		profiles:       deps.Profiles,
		provider:       deps.Provider,
		cache:          deps.Cache,
		tokens:         deps.Tokens,
		relay:          deps.Relay,
		sonos:          deps.Sonos,
		cast:           deps.Cast,
		router:         deps.Router,
		sources:        srcSvc,
		static:         staticHandler,
		artDir:         deps.ArtDir,
		musicDirs:      append([]string(nil), musicDirs...),
		logger:         logger,
		trustedProxies: trustedProxies,
		rateAPI:        security.NewRateLimiter(30, 60, 10000, 10*time.Minute, trustedProxies),
		rateStrict:     security.NewRateLimiter(5, 10, 10000, 10*time.Minute, trustedProxies),
		rateRelay:      security.NewRateLimiter(25, 50, 10000, 10*time.Minute, trustedProxies),
		startedAt:      time.Now(),
	}

	s.handler = s.buildHandler()
	return s, nil
}

// Handler returns the root http.Handler wrapped in CSP, base-path, rate-limiting, and CSRF middlewares.
func (s *Server) Handler() http.Handler {
	return s.handler
}

// StatusSnapshot returns the current status payload for SSE broadcasts.
func (s *Server) StatusSnapshot(ctx context.Context) map[string]any {
	return s.statusPayload(ctx)
}

// TriggerScan runs a library scan over configured MusicDirs (or forces an external
// catalog re-import when ExternalCatalogDB is set) and publishes SSE updates.
func (s *Server) TriggerScan(ctx context.Context) (scanner.ScanReport, error) {
	if !s.scanning.CompareAndSwap(false, true) {
		return scanner.ScanReport{}, errors.New("scan already in progress")
	}
	defer s.scanning.Store(false)

	if s.bus != nil {
		s.bus.Publish("scan", map[string]any{"scanning": true})
	}

	var report scanner.ScanReport
	var err error
	if len(s.musicDirs) == 0 && s.cfg.Mode != "cloud" && s.cfg.ExternalCatalogDB != "" {
		importSrc := "local"
		if s.cfg.SFTPHost != "" || s.cfg.MediaSource == "sftp" {
			importSrc = "sftp"
		}
		extRep, extErr := s.store.ImportExternalCatalog(ctx, catalog.ExternalImportOpts{
			DBPath:          s.cfg.ExternalCatalogDB,
			Source:          importSrc,
			OnlyBestQuality: true,
			Force:           true,
		})
		err = extErr
		report = scanner.ScanReport{
			Scanned:   extRep.Imported + extRep.Skipped,
			Added:     extRep.Imported,
			Skipped:   extRep.Skipped,
			Pruned:    extRep.Pruned,
			ElapsedMs: float64(extRep.ElapsedMs),
		}
	} else {
		report, err = scanner.ScanDirs(ctx, s.musicDirs, s.artDir, s.store, func(scanned, added, skipped int) {
			if s.bus != nil && scanned%100 == 0 {
				s.bus.Publish("scan", map[string]any{
					"scanning": true,
					"scanned":  scanned,
					"added":    added,
					"skipped":  skipped,
				})
			}
		})
	}

	s.scanMu.Lock()
	if err == nil {
		copyRep := report
		s.lastScan = &copyRep
	}
	s.scanMu.Unlock()

	if s.bus != nil {
		s.bus.Publish("scan", map[string]any{
			"scanning": false,
			"report":   report,
		})
		s.bus.Publish("status", s.statusPayload(ctx))
	}
	return report, err
}

func (s *Server) buildHandler() http.Handler {
	mux := http.NewServeMux()

	// Unauthenticated liveness probe & RFC 9116 security.txt
	mux.HandleFunc("GET /healthz", s.handleHealthz)
	mux.HandleFunc("GET /.well-known/security.txt", s.handleSecurityTxt)

	// Auth endpoints (/auth/me, /auth/login, /auth/callback, /auth/logout)
	s.auth.RegisterRoutes(mux)

	// Read endpoints (RequireAuth)
	mux.Handle("GET /api/capabilities", s.auth.RequireAuth(http.HandlerFunc(s.handleCapabilities)))
	mux.Handle("GET /api/status", s.auth.RequireAuth(http.HandlerFunc(s.handleStatus)))
	mux.Handle("GET /api/events", s.auth.RequireAuth(http.HandlerFunc(s.handleEvents)))

	mux.Handle("GET /api/tracks", s.auth.RequireAuth(http.HandlerFunc(s.handleListTracks)))
	mux.Handle("GET /api/tracks/{id}", s.auth.RequireAuth(http.HandlerFunc(s.handleGetTrack)))
	mux.Handle("GET /api/tracks/{id}/stream-info", s.auth.RequireAuth(http.HandlerFunc(s.handleTrackStreamInfo)))
	mux.Handle("GET /api/audio/{id}", s.auth.RequireAuth(http.HandlerFunc(s.handleAudio)))
	mux.Handle("GET /api/art/{id}", s.auth.RequireAuth(http.HandlerFunc(s.handleArt)))

	mux.Handle("GET /api/crates", s.auth.RequireAuth(http.HandlerFunc(s.handleListCrates)))
	mux.Handle("GET /api/crates/{id}", s.auth.RequireAuth(http.HandlerFunc(s.handleGetCrate)))

	mux.Handle("GET /api/dj/analysis/{id}", s.auth.RequireAuth(http.HandlerFunc(s.handleGetAnalysis)))
	mux.Handle("GET /api/dj/peaks/{id}", s.auth.RequireAuth(http.HandlerFunc(s.handleGetPeaks)))
	mux.Handle("POST /api/dj/set-plan", s.auth.RequireAuth(http.HandlerFunc(s.handleSetPlan)))

	mux.Handle("GET /api/outputs", s.auth.RequireAuth(http.HandlerFunc(s.handleGetOutputs)))
	mux.Handle("GET /api/stream/token/{token}", s.auth.RequireAuth(http.HandlerFunc(s.handleGetStreamToken)))

	// Streaming, Spotify Link Matcher, OpenSubsonic/Navidrome & Local LAN Discovery
	mux.Handle("GET /api/sources/capabilities", s.auth.RequireAuth(http.HandlerFunc(s.handleSourcesCapabilities)))
	mux.Handle("GET /api/sources/audius/trending", s.auth.RequireAuth(http.HandlerFunc(s.handleAudiusTrending)))
	mux.Handle("GET /api/sources/audius/search", s.auth.RequireAuth(http.HandlerFunc(s.handleAudiusSearch)))
	mux.Handle("GET /api/sources/audius/playlists", s.auth.RequireAuth(http.HandlerFunc(s.handleAudiusPlaylists)))
	mux.Handle("GET /api/sources/audius/playlists/{id}", s.auth.RequireAuth(http.HandlerFunc(s.handleAudiusPlaylistTracks)))
	mux.Handle("GET /api/sources/audius/stream/{id}", s.auth.RequireAuth(http.HandlerFunc(s.handleAudiusStream)))
	mux.Handle("POST /api/sources/spotify/resolve", s.auth.RequireAuth(http.HandlerFunc(s.handleSpotifyResolve)))
	mux.Handle("GET /api/sources/preview/stream/{token}", s.auth.RequireAuth(http.HandlerFunc(s.handlePreviewStream)))
	mediaReadMW := s.auth.RequireAuth
	mediaMutMW := s.auth.RequirePlaybackMutation
	if s.cfg.Mode == "cloud" {
		mediaReadMW = s.auth.RequireUserMutation
		mediaMutMW = s.auth.RequireUserMutation
	}
	mux.Handle("GET /api/sources/media-server", mediaReadMW(http.HandlerFunc(s.handleMediaServerStatus)))
	mux.Handle("POST /api/sources/media-server/connect", mediaMutMW(http.HandlerFunc(s.handleMediaServerConnect)))
	mux.Handle("POST /api/sources/media-server/disconnect", mediaMutMW(http.HandlerFunc(s.handleMediaServerDisconnect)))
	mux.Handle("GET /api/sources/subsonic/tracks", mediaReadMW(http.HandlerFunc(s.handleSubsonicTracks)))
	mux.Handle("GET /api/sources/subsonic/playlists", mediaReadMW(http.HandlerFunc(s.handleSubsonicPlaylists)))
	mux.Handle("GET /api/sources/subsonic/playlists/{id}", mediaReadMW(http.HandlerFunc(s.handleSubsonicPlaylistTracks)))
	mux.Handle("GET /api/sources/subsonic/stream/{id}", mediaReadMW(http.HandlerFunc(s.handleSubsonicStream)))
	mux.Handle("GET /api/sources/discover", s.auth.RequireAuth(http.HandlerFunc(s.handleDiscoverServers)))
	mux.Handle("GET /api/sources/dlna/browse", s.auth.RequireAuth(http.HandlerFunc(s.handleDLNABrowse)))
	mux.Handle("GET /api/sources/dlna/stream/{token}", s.auth.RequireAuth(http.HandlerFunc(s.handleDLNAStream)))

	// User-scoped mutation endpoints (RequireUserMutation)
	mux.Handle("POST /api/crates", s.auth.RequireUserMutation(http.HandlerFunc(s.handleSaveCrate)))
	mux.Handle("PUT /api/crates/{id}", s.auth.RequireUserMutation(http.HandlerFunc(s.handleSaveCrate)))
	mux.Handle("DELETE /api/crates/{id}", s.auth.RequireUserMutation(http.HandlerFunc(s.handleDeleteCrate)))

	mux.Handle("PUT /api/dj/analysis/{id}", s.auth.RequireUserMutation(http.HandlerFunc(s.handlePutAnalysis)))
	mux.Handle("PUT /api/dj/peaks/{id}", s.auth.RequireUserMutation(http.HandlerFunc(s.handlePutPeaks)))

	// Authenticated per-user Profile, Cloud Crates & Track Cues endpoints
	// Strictly gated with RequireUserMutation so unauthenticated Demo visitors receive 401/403 (zero Firestore reads).
	mux.Handle("GET /api/profile", s.auth.RequireUserMutation(http.HandlerFunc(s.handleGetProfile)))
	mux.Handle("PUT /api/profile", s.auth.RequireUserMutation(http.HandlerFunc(s.handlePutProfile)))
	mux.Handle("DELETE /api/profile", s.auth.RequireUserMutation(http.HandlerFunc(s.handleDeleteProfile)))
	mux.Handle("GET /api/profile/export", s.auth.RequireUserMutation(http.HandlerFunc(s.handleExportProfile)))
	mux.Handle("GET /api/profile/crates", s.auth.RequireUserMutation(http.HandlerFunc(s.handleListProfileCrates)))
	mux.Handle("POST /api/profile/crates", s.auth.RequireUserMutation(http.HandlerFunc(s.handleSaveProfileCrate)))
	mux.Handle("PUT /api/profile/crates/{id}", s.auth.RequireUserMutation(http.HandlerFunc(s.handleSaveProfileCrate)))
	mux.Handle("DELETE /api/profile/crates/{id}", s.auth.RequireUserMutation(http.HandlerFunc(s.handleDeleteProfileCrate)))
	mux.Handle("GET /api/profile/cues", s.auth.RequireUserMutation(http.HandlerFunc(s.handleListTrackCues)))
	mux.Handle("GET /api/profile/cues/{key}", s.auth.RequireUserMutation(http.HandlerFunc(s.handleGetTrackCues)))
	mux.Handle("PUT /api/profile/cues/{key}", s.auth.RequireUserMutation(http.HandlerFunc(s.handlePutTrackCues)))
	mux.Handle("DELETE /api/profile/cues/{key}", s.auth.RequireUserMutation(http.HandlerFunc(s.handleDeleteTrackCues)))

	// Server-admin mutation endpoints (RequireMutation)
	mux.Handle("POST /api/library/scan", s.auth.RequireMutation(http.HandlerFunc(s.handleLibraryScan)))

	// Playback/output mutation endpoints (RequirePlaybackMutation: admin or local LAN/Tailnet when enabled)
	mux.Handle("POST /api/outputs/select", s.auth.RequirePlaybackMutation(http.HandlerFunc(s.handleOutputsSelect)))
	mux.Handle("POST /api/outputs/stop", s.auth.RequirePlaybackMutation(http.HandlerFunc(s.handleOutputsStop)))
	mux.Handle("POST /api/outputs/volume", s.auth.RequirePlaybackMutation(http.HandlerFunc(s.handleOutputsVolume)))
	mux.Handle("POST /api/outputs/sonos/group", s.auth.RequirePlaybackMutation(http.HandlerFunc(s.handleOutputsSonosGroup)))
	mux.Handle("POST /api/outputs/cast/rescan", s.auth.RequirePlaybackMutation(http.HandlerFunc(s.handleOutputsCastRescan)))
	mux.Handle("POST /api/outputs/cast/wake", s.auth.RequirePlaybackMutation(http.HandlerFunc(s.handleOutputsCastWake)))

	mux.Handle("POST /api/stream/token", s.auth.RequirePlaybackMutation(http.HandlerFunc(s.handleCreateStreamToken)))
	mux.Handle("DELETE /api/stream/token/{token}", s.auth.RequirePlaybackMutation(http.HandlerFunc(s.handleDeleteStreamToken)))

	mux.Handle("POST /api/relay/start", s.auth.RequirePlaybackMutation(http.HandlerFunc(s.handleRelayStart)))
	mux.Handle("POST /api/relay/{sid}/chunk", s.auth.RequirePlaybackMutation(http.HandlerFunc(s.handleRelayChunk)))
	mux.Handle("POST /api/relay/{sid}/stop", s.auth.RequirePlaybackMutation(http.HandlerFunc(s.handleRelayStop)))

	// Fallback: JSON 404 for unknown /api/* or /auth/* paths, static embedded assets otherwise.
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/api" ||
			strings.HasPrefix(r.URL.Path, "/auth/") || r.URL.Path == "/auth" {
			security.WriteJSONError(w, http.StatusNotFound, "not found")
			return
		}
		s.static.ServeHTTP(w, r)
	})

	csrfMW := security.CSRFMiddlewareWithBase(s.trustedProxies, s.cfg.PublicBaseURL)
	var h http.Handler = csrfMW(mux)
	h = s.rateLimitMiddleware(h)
	h = s.basePathMiddleware(h)

	isHTTPS := strings.HasPrefix(strings.ToLower(s.cfg.PublicBaseURL), "https://")
	allowAnalytics := security.IsAnalyticsEstateHost(s.cfg.PublicBaseURL)
	h = security.SecurityHeadersMiddlewareWithOptions(h, isHTTPS, allowAnalytics)
	return h
}

func (s *Server) basePathMiddleware(next http.Handler) http.Handler {
	bp := normalizeBasePath(s.cfg.BasePath)
	if bp == "/" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == bp {
			r2 := r.Clone(r.Context())
			r2.URL.Path = "/"
			next.ServeHTTP(w, r2)
			return
		}
		if strings.HasPrefix(r.URL.Path, bp+"/") {
			r2 := r.Clone(r.Context())
			r2.URL.Path = strings.TrimPrefix(r.URL.Path, bp)
			if r2.URL.Path == "" {
				r2.URL.Path = "/"
			}
			next.ServeHTTP(w, r2)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) rateLimitMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		var limiter *security.RateLimiter
		switch {
		case p == "/auth/login" || p == "/auth/callback" || p == "/auth/logout" ||
			p == "/api/stream/token" || p == "/api/relay/start" || p == "/api/sources/spotify/resolve":
			limiter = s.rateStrict
		case strings.HasPrefix(p, "/api/relay/") && strings.HasSuffix(p, "/chunk"):
			limiter = s.rateRelay
		case strings.HasPrefix(p, "/api/"):
			limiter = s.rateAPI
		}
		if limiter == nil {
			next.ServeHTTP(w, r)
			return
		}
		ip := security.ClientIP(r, s.trustedProxies)
		if !limiter.Allow(ip) {
			w.Header().Set("Retry-After", "1")
			security.WriteJSONError(w, http.StatusTooManyRequests, "rate limit exceeded")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func readJSONBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(dst); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			security.WriteJSONError(w, http.StatusRequestEntityTooLarge, "request body too large")
			return false
		}
		security.WriteJSONError(w, http.StatusBadRequest, "invalid JSON payload")
		return false
	}
	return true
}
