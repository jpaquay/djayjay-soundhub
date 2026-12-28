package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"cloud.google.com/go/storage"

	"github.com/jpaquay/djayjay-soundhub/internal/api"
	"github.com/jpaquay/djayjay-soundhub/internal/auth"
	"github.com/jpaquay/djayjay-soundhub/internal/catalog"
	"github.com/jpaquay/djayjay-soundhub/internal/config"
	"github.com/jpaquay/djayjay-soundhub/internal/events"
	"github.com/jpaquay/djayjay-soundhub/internal/media"
	"github.com/jpaquay/djayjay-soundhub/internal/outputs"
	"github.com/jpaquay/djayjay-soundhub/internal/profile"
	"github.com/jpaquay/djayjay-soundhub/internal/security"
	"github.com/jpaquay/djayjay-soundhub/internal/sources"
	"github.com/jpaquay/djayjay-soundhub/internal/stream"
	"github.com/jpaquay/djayjay-soundhub/web"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "djayjay: %s\n", security.RedactTokens(err.Error()))
		os.Exit(1)
	}
}

func run(args []string) error {
	sigCtx, stopSig := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stopSig()
	return runWithContext(sigCtx, args)
}

func runWithContext(sigCtx context.Context, args []string) error {
	cfg, err := config.Load(args)
	if err != nil {
		return err
	}

	logger := newRedactingLogger(os.Getenv("DJAYJAY_LOG_LEVEL"))

	dataDir := cfg.DataDir
	if dataDir == "" {
		dataDir = config.DefaultDataDir
	}
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		return fmt.Errorf("create data dir: %w", err)
	}

	cacheDir := strings.TrimSpace(os.Getenv("DJAYJAY_CACHE_DIR"))
	if cacheDir == "" {
		cacheDir = filepath.Join(dataDir, "cache")
	}
	artDir := filepath.Join(cacheDir, "art")
	audioCacheDir := filepath.Join(cacheDir, "audio")
	if err := os.MkdirAll(artDir, 0o750); err != nil {
		return fmt.Errorf("create art dir: %w", err)
	}

	catalogDB := strings.TrimSpace(os.Getenv("DJAYJAY_CATALOG_DB"))
	if catalogDB == "" {
		catalogDB = filepath.Join(dataDir, "music_catalog.sqlite")
	}
	store, err := catalog.Open(catalogDB)
	if err != nil {
		return fmt.Errorf("open catalog store: %w", err)
	}
	defer func() { _ = store.Close() }()

	bus := events.NewBus(16)
	defer bus.Close()

	var profileStore profile.Store
	if cfg.ProfileBackend == "firestore" {
		fsCtx, fsCancel := context.WithTimeout(context.Background(), 10*time.Second)
		fsStore, ferr := profile.OpenFirestore(fsCtx, cfg.FirestoreProjectID, cfg.FirestoreDatabaseID, cfg.FirestoreCollection)
		if ferr != nil {
			fsCancel()
			return fmt.Errorf("init firestore profile store: %w", ferr)
		}
		if perr := fsStore.Ping(fsCtx); perr != nil {
			fsCancel()
			_ = fsStore.Close()
			return fmt.Errorf("ping firestore profile store: %w", perr)
		}
		fsCancel()
		profileStore = fsStore
		logger.Info("Firestore user profile store connected",
			"project", cfg.FirestoreProjectID,
			"database", cfg.FirestoreDatabaseID,
			"collection", cfg.FirestoreCollection,
		)
	} else {
		profileDB := strings.TrimSpace(os.Getenv("DJAYJAY_PROFILE_DB"))
		if profileDB == "" {
			profileDB = filepath.Join(dataDir, "profiles.sqlite")
		}
		sqStore, serr := profile.OpenSQLite(profileDB)
		if serr != nil {
			return fmt.Errorf("open sqlite profile store: %w", serr)
		}
		profileStore = sqStore
	}
	defer func() { _ = profileStore.Close() }()

	authenticator, err := auth.NewAuthenticator(cfg)
	if err != nil {
		return fmt.Errorf("init auth: %w", err)
	}
	authenticator.SetRevocationHooks(
		func(ctx context.Context, p *auth.Principal, issuedAtNano int64) bool {
			uid, terr := profile.TenantID(p)
			if terr != nil {
				return false
			}
			return profileStore.IsSessionRevoked(ctx, uid, issuedAtNano)
		},
		func(ctx context.Context, p *auth.Principal, revokedAtNano int64) {
			uid, terr := profile.TenantID(p)
			if terr != nil {
				return
			}
			if rerr := profileStore.RevokeSessionsBefore(ctx, uid, revokedAtNano); rerr != nil {
				logger.Warn("persist session revocation failed", "err", security.SanitizeError(rerr, 120))
			}
		},
	)

	cache, err := media.NewLRUCache(audioCacheDir, cfg.CacheMaxBytes)
	if err != nil {
		return fmt.Errorf("init lru cache: %w", err)
	}
	defer func() { _ = cache.Close() }()
	if minFreeStr := strings.TrimSpace(os.Getenv("DJAYJAY_CACHE_MIN_FREE_GIB")); minFreeStr != "" {
		if gib, perr := strconv.ParseInt(minFreeStr, 10, 64); perr == nil && gib >= 0 {
			cache.SetMinFreeBytes(gib * 1024 * 1024 * 1024)
		}
	}

	var activeMusicDirs []string
	for _, dir := range cfg.MusicDirs {
		if info, serr := os.Stat(dir); serr == nil && info.IsDir() {
			activeMusicDirs = append(activeMusicDirs, dir)
		}
	}

	ffmpegBin := strings.TrimSpace(os.Getenv("DJAYJAY_FFMPEG_BIN"))
	localProv, err := media.NewLocalProvider(media.LocalConfig{
		Roots:         activeMusicDirs,
		ArtDir:        artDir,
		Cache:         cache,
		FFmpegBin:     ffmpegBin,
		DisableFFmpeg: cfg.DisableFFmpeg,
	})
	if err != nil {
		return fmt.Errorf("init local media provider: %w", err)
	}
	defer func() { _ = localProv.Close() }()

	var gcsProv *media.GCSProvider
	var gcsClient *storage.Client
	if cfg.GCSBucket != "" {
		var gerr error
		gcsClient, gerr = storage.NewClient(context.Background())
		if gerr != nil {
			logger.Warn("GCS client unavailable, disabling GCS media source", "err", security.SanitizeError(gerr, 120))
		} else {
			defer func() { _ = gcsClient.Close() }()
			gcsProv, gerr = media.NewGCSProvider(media.GCSConfig{
				Bucket:        cfg.GCSBucket,
				Prefix:        cfg.GCSPrefix,
				Client:        media.NewStorageBucketClient(gcsClient),
				Cache:         cache,
				FFmpegBin:     ffmpegBin,
				DisableFFmpeg: cfg.DisableFFmpeg,
			})
			if gerr != nil {
				logger.Warn("GCS provider init failed", "err", security.SanitizeError(gerr, 120))
			}
		}
	}

	provider := media.NewCompositeProvider(localProv, gcsProv)
	if cfg.Mode != "cloud" && cfg.SFTPHost != "" {
		sftpProv, serr := media.NewSFTPProvider(media.SFTPConfig{
			Host:           cfg.SFTPHost,
			Port:           cfg.SFTPPort,
			User:           cfg.SFTPUser,
			Root:           cfg.SFTPRoot,
			KeyFile:        cfg.SFTPKeyFile,
			KnownHostsFile: cfg.SFTPKnownHosts,
			Cache:          cache,
			FFmpegBin:      ffmpegBin,
			DisableFFmpeg:  cfg.DisableFFmpeg,
		})
		if serr != nil {
			logger.Warn("SFTP provider init failed", "err", security.SanitizeError(serr, 120))
		} else {
			defer func() { _ = sftpProv.Close() }()
			provider.SetSFTP(sftpProv)
			logger.Info("SFTP media provider configured",
				"host", cfg.SFTPHost,
				"port", cfg.SFTPPort,
				"root", cfg.SFTPRoot,
				"ready", sftpProv.Capabilities().SFTP,
			)
		}
	}

	tokCfg := stream.DefaultTokenConfig()
	if ttlStr := strings.TrimSpace(os.Getenv("DJAYJAY_STREAM_TOKEN_TTL")); ttlStr != "" {
		if ttl, terr := time.ParseDuration(ttlStr); terr == nil && ttl > 0 {
			tokCfg.TrackTTL = ttl
		}
	}
	tokens := stream.NewTokenStore(tokCfg)

	var relay *stream.RelayManager
	if !cfg.DisableFFmpeg {
		relay = stream.NewRelayManager(tokens, stream.RelayConfig{
			FFmpegBin: ffmpegBin,
		})
		defer relay.CloseAll()
	}

	var sonosClient *outputs.SonosClient
	if cfg.EnableSonos || len(cfg.SonosSeedIPs) > 0 {
		sonosAllow := splitCSVEnv("DJAYJAY_SONOS_ALLOWLIST_IPS")
		sonosClient = outputs.NewSonosClient(outputs.SonosConfig{
			Enabled:          true,
			SeedIPs:          cfg.SonosSeedIPs,
			AllowlistIPs:     sonosAllow,
			RequireAllowlist: len(sonosAllow) > 0,
			StreamBaseURL:    cfg.StreamPublicBaseURL,
		})
	}

	var castClient *outputs.CastClient
	if cfg.EnableCast || cfg.CastBridgeURL != "" {
		castAllow := splitCSVEnv("DJAYJAY_CAST_ALLOWLIST_IPS")
		castClient = outputs.NewCastClient(outputs.CastConfig{
			BridgeURL:        cfg.CastBridgeURL,
			AllowlistIPs:     castAllow,
			RequireAllowlist: len(castAllow) > 0,
			StreamBaseURL:    cfg.StreamPublicBaseURL,
		})
	}

	trackLookupInt := func(ctx context.Context, id int64) (*catalog.Track, error) {
		return store.GetTrack(ctx, id)
	}
	trackLookupStr := func(ctx context.Context, idStr string) (*catalog.Track, error) {
		id, perr := strconv.ParseInt(idStr, 10, 64)
		if perr != nil || id <= 0 {
			return nil, catalog.ErrNotFound
		}
		return store.GetTrack(ctx, id)
	}

	var sonosDriver outputs.SonosDriver
	if sonosClient != nil {
		sonosDriver = sonosClient
	}
	var castDriver outputs.CastDriver
	if castClient != nil {
		castDriver = castClient
	}

	router := outputs.NewOutputRouter(outputs.OutputRouterConfig{
		Sonos:         sonosDriver,
		Cast:          castDriver,
		Relay:         relay,
		Tokens:        tokens,
		Provider:      provider,
		Cache:         cache,
		TrackLookup:   trackLookupInt,
		EventBus:      bus,
		StreamBaseURL: cfg.StreamPublicBaseURL,
	})
	router.StartPoller()
	defer router.StopPoller()

	apiServer, err := api.NewServer(api.Dependencies{
		Config:    cfg,
		Auth:      authenticator,
		Bus:       bus,
		Store:     store,
		Profiles:  profileStore,
		Provider:  provider,
		Cache:     cache,
		Tokens:    tokens,
		Relay:     relay,
		Sonos:     sonosClient,
		Cast:      castClient,
		Router:    router,
		Sources:   sources.NewService(cfg, store),
		StaticFS:  web.StaticFS,
		ArtDir:    artDir,
		MusicDirs: activeMusicDirs,
		Logger:    logger,
	})
	if err != nil {
		return fmt.Errorf("init api server: %w", err)
	}

	controlSrv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           apiServer.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	var streamSrv *http.Server
	if cfg.StreamListenAddr != "" && cfg.Mode != "cloud" {
		streamHandler := stream.NewStreamOnlyHandler(tokens, provider, trackLookupStr, relay)
		streamSrv = &http.Server{
			Addr:              cfg.StreamListenAddr,
			Handler:           streamHandler,
			ReadHeaderTimeout: 10 * time.Second,
			ReadTimeout:       30 * time.Second,
			WriteTimeout:      30 * time.Second,
			IdleTimeout:       120 * time.Second,
		}
	}

	errCh := make(chan error, 2)
	go func() {
		logger.Info("DJayJay SoundHub control server listening",
			"addr", cfg.ListenAddr,
			"mode", cfg.Mode,
			"auth", cfg.AuthMode,
			"asset_v", "ready",
		)
		if serr := controlSrv.ListenAndServe(); serr != nil && !errors.Is(serr, http.ErrServerClosed) {
			errCh <- fmt.Errorf("control server: %w", serr)
		}
	}()

	if streamSrv != nil {
		go func() {
			logger.Info("DJayJay SoundHub isolated stream server listening", "addr", cfg.StreamListenAddr)
			if serr := streamSrv.ListenAndServe(); serr != nil && !errors.Is(serr, http.ErrServerClosed) {
				errCh <- fmt.Errorf("stream server: %w", serr)
			}
		}()
	}

	if cfg.Mode != "cloud" && cfg.ExternalCatalogDB != "" {
		go func() {
			importCtx, cancel := context.WithTimeout(sigCtx, 5*time.Minute)
			defer cancel()
			importSrc := "local"
			if cfg.SFTPHost != "" || cfg.MediaSource == "sftp" {
				importSrc = "sftp"
			}
			rep, ierr := store.ImportExternalCatalog(importCtx, catalog.ExternalImportOpts{
				DBPath:          cfg.ExternalCatalogDB,
				Source:          importSrc,
				OnlyBestQuality: true,
			})
			if ierr != nil {
				logger.Warn("external catalog import skipped", "reason", security.SanitizeError(ierr, 120))
				return
			}
			logger.Info("external catalog sync complete",
				"source", importSrc,
				"imported", rep.Imported,
				"skipped", rep.Skipped,
				"pruned", rep.Pruned,
				"unchanged", rep.Unchanged,
				"elapsed_ms", rep.ElapsedMs,
			)
			bus.Publish("status", apiServer.StatusSnapshot(importCtx))
		}()
	} else if len(activeMusicDirs) > 0 {
		go func() {
			scanCtx, cancel := context.WithTimeout(sigCtx, 10*time.Minute)
			defer cancel()
			if rep, serr := apiServer.TriggerScan(scanCtx); serr != nil {
				logger.Warn("initial library scan skipped", "reason", security.SanitizeError(serr, 120))
			} else {
				logger.Info("initial library scan complete", "scanned", rep.Scanned, "added", rep.Added, "skipped", rep.Skipped)
			}
		}()
	}

	var runErr error
	select {
	case <-sigCtx.Done():
		logger.Info("shutdown signal received")
	case runErr = <-errCh:
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if streamSrv != nil {
		logger.Debug("shutting down stream server")
		_ = streamSrv.Shutdown(shutdownCtx)
	}
	logger.Debug("shutting down control server")
	_ = controlSrv.Shutdown(shutdownCtx)
	logger.Debug("stopping output router")
	_, _ = router.Stop(shutdownCtx, "", false)
	router.StopPoller()
	if relay != nil {
		logger.Debug("closing relay")
		relay.CloseAll()
	}
	logger.Debug("closing event bus")
	bus.Close()
	logger.Debug("shutdown complete")

	return runErr
}

func newRedactingLogger(levelStr string) *slog.Logger {
	var lvl slog.Level
	switch strings.ToLower(strings.TrimSpace(levelStr)) {
	case "debug":
		lvl = slog.LevelDebug
	case "warn":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	default:
		lvl = slog.LevelInfo
	}
	h := slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		Level: lvl,
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			if a.Value.Kind() == slog.KindString {
				return slog.String(a.Key, security.RedactTokens(a.Value.String()))
			}
			return a
		},
	})
	return slog.New(h)
}

func splitCSVEnv(key string) []string {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if s := strings.TrimSpace(p); s != "" {
			out = append(out, s)
		}
	}
	return out
}
