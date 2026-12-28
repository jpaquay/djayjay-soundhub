package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadDefaultsAndEnvFlags(t *testing.T) {
	t.Setenv("PORT", "")
	t.Setenv("DJAYJAY_MODE", "")
	t.Setenv("DJAYJAY_LISTEN_ADDR", "")
	t.Setenv("DJAYJAY_AUTH_MODE", "")
	t.Setenv("DJAYJAY_DISABLE_FFMPEG", "true")

	cfg, err := Load(nil)
	if err != nil {
		t.Fatalf("Load(nil) error = %v", err)
	}
	if cfg.Mode != "local" {
		t.Fatalf("Mode = %q, want local", cfg.Mode)
	}
	if cfg.ListenAddr != "127.0.0.1:8888" {
		t.Fatalf("ListenAddr = %q, want 127.0.0.1:8888", cfg.ListenAddr)
	}
	if cfg.AuthMode != "none" {
		t.Fatalf("AuthMode = %q, want none", cfg.AuthMode)
	}
	if cfg.BasePath != "/" {
		t.Fatalf("BasePath = %q, want /", cfg.BasePath)
	}

	// Env + CLI flag overrides.
	t.Setenv("PORT", "9090")
	t.Setenv("DJAYJAY_MODE", "cloud")
	t.Setenv("DJAYJAY_AUTH_MODE", "token")
	t.Setenv("DJAYJAY_AUTH_TOKEN", "0123456789abcdef0123")
	t.Setenv("DJAYJAY_ALLOWED_EMAILS", "alice@example.com, bob@example.org")
	t.Setenv("DJAYJAY_ADMIN_EMAILS", "admin@example.com")

	cfg, err = Load([]string{"-base-path", "soundhub/", "-cache-max-bytes", "4096"})
	if err != nil {
		t.Fatalf("Load(flags) error = %v", err)
	}
	if cfg.ListenAddr != ":9090" {
		t.Fatalf("ListenAddr = %q, want :9090", cfg.ListenAddr)
	}
	if cfg.StreamListenAddr != "" {
		t.Fatalf("StreamListenAddr in cloud mode = %q, want empty", cfg.StreamListenAddr)
	}
	if cfg.BasePath != "/soundhub" {
		t.Fatalf("BasePath = %q, want /soundhub", cfg.BasePath)
	}
	if cfg.CacheMaxBytes != 4096 {
		t.Fatalf("CacheMaxBytes = %d, want 4096", cfg.CacheMaxBytes)
	}
	if len(cfg.AllowedEmails) != 2 || cfg.AllowedEmails[1] != "bob@example.org" {
		t.Fatalf("AllowedEmails = %v", cfg.AllowedEmails)
	}
	if len(cfg.AdminEmails) != 1 || cfg.AdminEmails[0] != "admin@example.com" {
		t.Fatalf("AdminEmails = %v", cfg.AdminEmails)
	}
}

func TestValidateFailClosedNonLoopbackAndAuth(t *testing.T) {
	tests := []struct {
		name    string
		cfg     Config
		wantErr bool
	}{
		{
			name: "loopback_none_ok",
			cfg: Config{
				Mode:          "local",
				ListenAddr:    "127.0.0.1:8888",
				AuthMode:      "none",
				DisableFFmpeg: true,
			},
			wantErr: false,
		},
		{
			name: "localhost_none_ok",
			cfg: Config{
				Mode:          "local",
				ListenAddr:    "localhost:8888",
				AuthMode:      "none",
				DisableFFmpeg: true,
			},
			wantErr: false,
		},
		{
			name: "ipv6_loopback_none_ok",
			cfg: Config{
				Mode:          "local",
				ListenAddr:    "[::1]:8888",
				AuthMode:      "none",
				DisableFFmpeg: true,
			},
			wantErr: false,
		},
		{
			name: "wildcard_none_fail_closed",
			cfg: Config{
				Mode:          "local",
				ListenAddr:    "0.0.0.0:8888",
				AuthMode:      "none",
				DisableFFmpeg: true,
			},
			wantErr: true,
		},
		{
			name: "port_only_none_fail_closed",
			cfg: Config{
				Mode:          "local",
				ListenAddr:    ":8888",
				AuthMode:      "none",
				DisableFFmpeg: true,
			},
			wantErr: true,
		},
		{
			name: "wildcard_none_public_demo_allowed",
			cfg: Config{
				Mode:            "cloud",
				ListenAddr:      ":8080",
				AuthMode:        "none",
				AllowPublicDemo: true,
				DisableFFmpeg:   true,
			},
			wantErr: false,
		},
		{
			name: "short_token_rejected",
			cfg: Config{
				Mode:          "local",
				ListenAddr:    "0.0.0.0:8888",
				AuthMode:      "token",
				AuthToken:     "short",
				DisableFFmpeg: true,
			},
			wantErr: true,
		},
		{
			name: "valid_token_accepted",
			cfg: Config{
				Mode:          "cloud",
				ListenAddr:    ":8080",
				AuthMode:      "token",
				AuthToken:     "0123456789abcdef",
				DisableFFmpeg: true,
			},
			wantErr: false,
		},
		{
			name: "google_oauth_missing_creds",
			cfg: Config{
				Mode:          "cloud",
				ListenAddr:    ":8080",
				AuthMode:      "google-oauth",
				DisableFFmpeg: true,
			},
			wantErr: true,
		},
		{
			name: "google_oauth_cloud_short_session_secret_rejected",
			cfg: Config{
				Mode:               "cloud",
				ListenAddr:         ":8080",
				AuthMode:           "google-oauth",
				GoogleClientID:     "client-id",
				GoogleClientSecret: "client-secret",
				SessionSecret:      "too-short-secret",
				DisableFFmpeg:      true,
			},
			wantErr: true,
		},
		{
			name: "iap_oauth_valid_cloud",
			cfg: Config{
				Mode:               "cloud",
				ListenAddr:         ":8080",
				AuthMode:           "iap-oauth",
				AllowPublicDemo:    true,
				GoogleClientID:     "client-id",
				GoogleClientSecret: "client-secret",
				SessionSecret:      "0123456789abcdef0123456789abcdef",
				DisableFFmpeg:      true,
			},
			wantErr: false,
		},
		{
			name: "iap_oauth_short_session_secret_rejected",
			cfg: Config{
				Mode:               "cloud",
				ListenAddr:         ":8080",
				AuthMode:           "iap-oauth",
				GoogleClientID:     "client-id",
				GoogleClientSecret: "client-secret",
				SessionSecret:      "short",
				DisableFFmpeg:      true,
			},
			wantErr: true,
		},
		{
			name: "firestore_profile_missing_project_rejected",
			cfg: Config{
				Mode:                "local",
				ListenAddr:          "127.0.0.1:8888",
				AuthMode:            "none",
				ProfileBackend:      "firestore",
				FirestoreCollection: "djayjay_users",
				DisableFFmpeg:       true,
			},
			wantErr: true,
		},
		{
			name: "firestore_profile_invalid_collection_rejected",
			cfg: Config{
				Mode:                "local",
				ListenAddr:          "127.0.0.1:8888",
				AuthMode:            "none",
				ProfileBackend:      "firestore",
				FirestoreProjectID:  "demo-project",
				FirestoreCollection: "bad/collection",
				DisableFFmpeg:       true,
			},
			wantErr: true,
		},
		{
			name: "firestore_profile_valid",
			cfg: Config{
				Mode:                "cloud",
				ListenAddr:          ":8080",
				AuthMode:            "iap-oauth",
				AllowPublicDemo:     true,
				GoogleClientID:      "client-id",
				GoogleClientSecret:  "client-secret",
				SessionSecret:       "0123456789abcdef0123456789abcdef",
				ProfileBackend:      "firestore",
				FirestoreProjectID:  "demo-project",
				FirestoreDatabaseID: "(default)",
				FirestoreCollection: "djayjay_users",
				DisableFFmpeg:       true,
			},
			wantErr: false,
		},
		{
			name: "iap_missing_audience",
			cfg: Config{
				Mode:          "cloud",
				ListenAddr:    ":8080",
				AuthMode:      "iap",
				DisableFFmpeg: true,
			},
			wantErr: true,
		},
		{
			name: "invalid_trusted_proxy_cidr",
			cfg: Config{
				Mode:              "local",
				ListenAddr:        "127.0.0.1:8888",
				AuthMode:          "none",
				TrustedProxyCIDRs: []string{"not-a-cidr"},
				DisableFFmpeg:     true,
			},
			wantErr: true,
		},
		{
			name: "allow_lan_playback_rejected_in_cloud_mode",
			cfg: Config{
				Mode:             "cloud",
				ListenAddr:       ":8080",
				AuthMode:         "token",
				AuthToken:        "0123456789abcdef",
				AllowLANPlayback: true,
				DisableFFmpeg:    true,
			},
			wantErr: true,
		},
		{
			name: "allow_lan_playback_allowed_in_local_mode",
			cfg: Config{
				Mode:              "local",
				ListenAddr:        ":8888",
				AuthMode:          "tailscale",
				TrustedProxyCIDRs: []string{"127.0.0.1/32"},
				AllowLANPlayback:  true,
				DisableFFmpeg:     true,
			},
			wantErr: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.cfg.Validate()
			if (err != nil) != tc.wantErr {
				t.Fatalf("Validate() err = %v, wantErr = %v", err, tc.wantErr)
			}
		})
	}
}

func TestValidateFFmpegCheck(t *testing.T) {
	// Empty PATH: EnableTranscode=true & DisableFFmpeg=false must fail.
	t.Setenv("PATH", t.TempDir())
	cfg := Config{
		Mode:            "local",
		ListenAddr:      "127.0.0.1:8888",
		AuthMode:        "none",
		EnableTranscode: true,
		DisableFFmpeg:   false,
	}
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected error when ffmpeg missing and EnableTranscode=true")
	}

	// DisableFFmpeg=true bypasses PATH check and forces EnableTranscode=false.
	cfg.DisableFFmpeg = true
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate() with DisableFFmpeg=true failed: %v", err)
	}
	if cfg.EnableTranscode {
		t.Fatal("expected EnableTranscode to be forced false when DisableFFmpeg=true")
	}

	// Fake executable ffmpeg in temp PATH succeeds.
	binDir := t.TempDir()
	fakeFFmpeg := filepath.Join(binDir, "ffmpeg")
	if err := os.WriteFile(fakeFFmpeg, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("write fake ffmpeg: %v", err)
	}
	t.Setenv("PATH", binDir)
	cfg = Config{
		Mode:            "local",
		ListenAddr:      "127.0.0.1:8888",
		AuthMode:        "none",
		EnableTranscode: true,
		DisableFFmpeg:   false,
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate() with fake ffmpeg failed: %v", err)
	}
}

func TestSFTPAndExternalCatalogConfigAndCloudIsolation(t *testing.T) {
	t.Setenv("DJAYJAY_MODE", "local")
	t.Setenv("DJAYJAY_AUTH_MODE", "none")
	t.Setenv("DJAYJAY_LISTEN_ADDR", "127.0.0.1:8888")
	t.Setenv("DJAYJAY_DISABLE_FFMPEG", "true")
	t.Setenv("DJAYJAY_MEDIA_SOURCE", "sftp")
	t.Setenv("DJAYJAY_SFTP_HOST", "192.168.10.50")
	t.Setenv("DJAYJAY_SFTP_PORT", "2222")
	t.Setenv("DJAYJAY_SFTP_USER", "media")
	t.Setenv("DJAYJAY_SFTP_ROOT", "/volume1/music/")
	t.Setenv("DJAYJAY_SFTP_KEY_FILE", "/etc/ssh-key/id_ed25519")
	t.Setenv("DJAYJAY_SFTP_KNOWN_HOSTS", "/etc/ssh-key/known_hosts")
	t.Setenv("DJAYJAY_EXTERNAL_CATALOG_DB", "/external-catalog/catalog.sqlite")

	cfg, err := Load(nil)
	if err != nil {
		t.Fatalf("Load local SFTP config: %v", err)
	}
	if cfg.MediaSource != "sftp" || cfg.SFTPHost != "192.168.10.50" || cfg.SFTPPort != 2222 || cfg.SFTPUser != "media" {
		t.Fatalf("unexpected SFTP config: %+v", cfg)
	}
	if cfg.SFTPRoot != "/volume1/music" {
		t.Fatalf("SFTPRoot = %q, want /volume1/music", cfg.SFTPRoot)
	}
	if cfg.ExternalCatalogDB != "/external-catalog/catalog.sqlite" {
		t.Fatalf("ExternalCatalogDB = %q", cfg.ExternalCatalogDB)
	}

	// Cloud mode must reject DJAYJAY_MEDIA_SOURCE=sftp.
	t.Setenv("DJAYJAY_MODE", "cloud")
	t.Setenv("DJAYJAY_ALLOW_PUBLIC_DEMO", "true")
	if _, err := Load(nil); err == nil {
		t.Fatal("expected error when MediaSource=sftp in cloud mode")
	}

	// Cloud mode with MediaSource=gcs strips personal SFTP/external catalog/Subsonic settings.
	t.Setenv("DJAYJAY_MEDIA_SOURCE", "gcs")
	t.Setenv("DJAYJAY_SUBSONIC_URL", "http://192.168.10.20:4533")
	cloudCfg, err := Load(nil)
	if err != nil {
		t.Fatalf("Load cloud gcs config: %v", err)
	}
	if cloudCfg.SFTPHost != "" || cloudCfg.SFTPKeyFile != "" || cloudCfg.ExternalCatalogDB != "" || cloudCfg.SubsonicURL != "" {
		t.Fatalf("cloud mode failed to strip private SFTP/external catalog/Subsonic config: %+v", cloudCfg)
	}
}
