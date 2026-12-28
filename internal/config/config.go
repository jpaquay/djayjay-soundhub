package config

import (
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path"
	"strconv"
	"strings"
)

const (
	DefaultMode                = "local"
	DefaultListenAddr          = "127.0.0.1:8888"
	DefaultStreamListenAddr    = "127.0.0.1:8889"
	DefaultStreamPublicBase    = "http://127.0.0.1:8889"
	DefaultPublicBaseURL       = "http://localhost:8888"
	DefaultBasePath            = "/"
	DefaultDataDir             = "./data"
	DefaultCacheMaxBytes       = int64(2048) * 1024 * 1024 // 2 GiB
	DefaultAuthMode            = "none"
	DefaultProfileBackend      = "sqlite"
	DefaultFirestoreDatabaseID = "(default)"
	DefaultFirestoreCollection = "djayjay_users"
	minAuthTokenLength         = 16
	minCloudSessionSecretLen   = 32
)

var (
	defaultTrustedProxyCIDRs = []string{"127.0.0.1/32", "::1/128"}
	defaultLANAllowedCIDRs   = []string{
		"127.0.0.1/32",
		"::1/128",
		"10.0.0.0/8",
		"172.16.0.0/12",
		"192.168.0.0/16",
		"100.64.0.0/10",
	}
)

// Config holds the runtime configuration for DJayJay SoundHub.
type Config struct {
	Mode                string
	ListenAddr          string
	StreamListenAddr    string
	StreamPublicBaseURL string
	BasePath            string
	MediaSource         string
	MusicDirs           []string
	DataDir             string
	ExternalCatalogDB   string
	GCSBucket           string
	GCSPrefix           string
	SFTPHost            string
	SFTPPort            int
	SFTPUser            string
	SFTPRoot            string
	SFTPKeyFile         string
	SFTPKnownHosts      string
	CacheMaxBytes       int64
	AuthMode            string
	AuthToken           string
	SessionSecret       string
	AllowPublicDemo     bool
	AllowLANPlayback    bool
	GoogleClientID      string
	GoogleClientSecret  string
	GoogleRedirectURL   string
	PublicBaseURL       string
	GoogleAuthURL       string
	GoogleTokenURL      string
	GoogleUserInfoURL   string
	GoogleRevokeURL     string
	AllowedEmails       []string
	AllowedDomains      []string
	AdminEmails         []string
	IAPAudience         string
	IAPJWKsURL          string
	ProfileBackend      string
	FirestoreProjectID  string
	FirestoreDatabaseID string
	FirestoreCollection string
	TrustedProxyCIDRs   []string
	LANAllowedCIDRs     []string
	EnableSonos         bool
	EnableCast          bool
	SonosSeedIPs        []string
	CastBridgeURL       string
	DisableFFmpeg       bool
	EnableTranscode     bool
	SubsonicURL         string
	SubsonicUser        string
	SubsonicPass        string
	DisableAudius       bool
	EnableLANDiscovery  bool
}

// Load parses DJAYJAY_* and PORT environment variables followed by CLI flags,
// applies defaults, and validates the resulting configuration.
func Load(args []string) (*Config, error) {
	cfg := defaultConfig()
	applyEnv(cfg)

	if err := applyFlags(cfg, args); err != nil {
		return nil, err
	}

	cfg.Normalize()
	if !cfg.DisableFFmpeg && !envOrFlagSet("DJAYJAY_ENABLE_TRANSCODE", args, "enable-transcode") {
		if _, err := exec.LookPath("ffmpeg"); err == nil {
			cfg.EnableTranscode = true
		}
	}

	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

func defaultConfig() *Config {
	return &Config{
		Mode:                DefaultMode,
		ListenAddr:          DefaultListenAddr,
		StreamListenAddr:    DefaultStreamListenAddr,
		StreamPublicBaseURL: DefaultStreamPublicBase,
		BasePath:            DefaultBasePath,
		DataDir:             DefaultDataDir,
		SFTPPort:            22,
		SFTPRoot:            "/music",
		CacheMaxBytes:       DefaultCacheMaxBytes,
		AuthMode:            DefaultAuthMode,
		PublicBaseURL:       DefaultPublicBaseURL,
		ProfileBackend:      DefaultProfileBackend,
		FirestoreDatabaseID: DefaultFirestoreDatabaseID,
		FirestoreCollection: DefaultFirestoreCollection,
		TrustedProxyCIDRs:   append([]string(nil), defaultTrustedProxyCIDRs...),
		LANAllowedCIDRs:     append([]string(nil), defaultLANAllowedCIDRs...),
	}
}

func applyEnv(cfg *Config) {
	if v := env("DJAYJAY_MODE"); v != "" {
		cfg.Mode = strings.ToLower(v)
	} else if envVal := strings.ToLower(env("DJAYJAY_ENV")); envVal == "prod" || envVal == "staging" || envVal == "cloud" {
		cfg.Mode = "cloud"
	}

	if v := env("DJAYJAY_LISTEN_ADDR"); v != "" {
		cfg.ListenAddr = v
	} else if p := env("PORT"); p != "" {
		cfg.ListenAddr = ":" + p
	} else if p := env("DJAYJAY_PORT"); p != "" {
		cfg.ListenAddr = "127.0.0.1:" + p
	}

	if v, ok := os.LookupEnv("DJAYJAY_STREAM_LISTEN_ADDR"); ok {
		cfg.StreamListenAddr = strings.TrimSpace(v)
	} else if p, ok := os.LookupEnv("DJAYJAY_STREAM_PORT"); ok {
		p = strings.TrimSpace(p)
		if p == "" || p == "0" {
			cfg.StreamListenAddr = ""
		} else {
			cfg.StreamListenAddr = "127.0.0.1:" + p
		}
	} else if cfg.Mode == "cloud" {
		cfg.StreamListenAddr = ""
	}

	if v := env("DJAYJAY_STREAM_PUBLIC_BASE_URL"); v != "" {
		cfg.StreamPublicBaseURL = v
	} else if v := env("DJAYJAY_STREAM_BASE_URL"); v != "" {
		cfg.StreamPublicBaseURL = v
	}

	if v := env("DJAYJAY_BASE_PATH"); v != "" {
		cfg.BasePath = v
	}

	if v := env("DJAYJAY_MUSIC_DIRS"); v != "" {
		cfg.MusicDirs = splitCSV(v)
	} else if v := env("DJAYJAY_MEDIA_ROOT"); v != "" {
		cfg.MusicDirs = splitCSV(v)
	}

	if v := env("DJAYJAY_DATA_DIR"); v != "" {
		cfg.DataDir = v
	}
	if v := env("DJAYJAY_EXTERNAL_CATALOG_DB"); v != "" {
		cfg.ExternalCatalogDB = v
	}
	if v := env("DJAYJAY_MEDIA_SOURCE"); v != "" {
		cfg.MediaSource = strings.ToLower(v)
	}
	if v := env("DJAYJAY_GCS_BUCKET"); v != "" {
		cfg.GCSBucket = v
	}
	if v := env("DJAYJAY_GCS_PREFIX"); v != "" {
		cfg.GCSPrefix = v
	}
	if v := env("DJAYJAY_SFTP_HOST"); v != "" {
		cfg.SFTPHost = v
	}
	if v := env("DJAYJAY_SFTP_PORT"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			cfg.SFTPPort = n
		}
	}
	if v := env("DJAYJAY_SFTP_USER"); v != "" {
		cfg.SFTPUser = v
	}
	if v := env("DJAYJAY_SFTP_ROOT"); v != "" {
		cfg.SFTPRoot = v
	}
	if v := env("DJAYJAY_SFTP_KEY_FILE"); v != "" {
		cfg.SFTPKeyFile = v
	}
	if v := env("DJAYJAY_SFTP_KNOWN_HOSTS"); v != "" {
		cfg.SFTPKnownHosts = v
	}

	if v := env("DJAYJAY_CACHE_MAX_BYTES"); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			cfg.CacheMaxBytes = n
		}
	} else if v := env("DJAYJAY_AUDIO_CACHE_MAX_MIB"); v != "" {
		if mib, err := strconv.ParseInt(v, 10, 64); err == nil {
			cfg.CacheMaxBytes = mib * 1024 * 1024
		}
	}

	if v := env("DJAYJAY_AUTH_MODE"); v != "" {
		cfg.AuthMode = strings.ToLower(v)
	} else if parseBoolEnv("DJAYJAY_IAP_REQUIRED") {
		cfg.AuthMode = "iap"
	} else if parseBoolEnv("DJAYJAY_TAILSCALE_AUTH") {
		cfg.AuthMode = "tailscale"
	}

	if v := env("DJAYJAY_AUTH_TOKEN"); v != "" {
		cfg.AuthToken = v
	}
	if v := env("DJAYJAY_SESSION_SECRET"); v != "" {
		cfg.SessionSecret = v
	}
	if v, ok := os.LookupEnv("DJAYJAY_ALLOW_PUBLIC_DEMO"); ok {
		cfg.AllowPublicDemo = parseBoolStr(v)
	}
	if v, ok := os.LookupEnv("DJAYJAY_ALLOW_LAN_PLAYBACK"); ok {
		cfg.AllowLANPlayback = parseBoolStr(v)
	}

	if v := env("DJAYJAY_GOOGLE_CLIENT_ID"); v != "" {
		cfg.GoogleClientID = v
	}
	if v := env("DJAYJAY_GOOGLE_CLIENT_SECRET"); v != "" {
		cfg.GoogleClientSecret = v
	}
	if v := env("DJAYJAY_GOOGLE_REDIRECT_URL"); v != "" {
		cfg.GoogleRedirectURL = v
	}
	if v := env("DJAYJAY_PUBLIC_BASE_URL"); v != "" {
		cfg.PublicBaseURL = v
	}
	if v := env("DJAYJAY_GOOGLE_AUTH_URL"); v != "" {
		cfg.GoogleAuthURL = v
	}
	if v := env("DJAYJAY_GOOGLE_TOKEN_URL"); v != "" {
		cfg.GoogleTokenURL = v
	}
	if v := env("DJAYJAY_GOOGLE_USERINFO_URL"); v != "" {
		cfg.GoogleUserInfoURL = v
	}
	if v := env("DJAYJAY_GOOGLE_REVOKE_URL"); v != "" {
		cfg.GoogleRevokeURL = v
	}

	if v := env("DJAYJAY_ALLOWED_EMAILS"); v != "" {
		cfg.AllowedEmails = splitCSV(v)
	} else if v := env("DJAYJAY_ALLOWED_USERS"); v != "" {
		cfg.AllowedEmails = splitCSV(v)
	}
	if v := env("DJAYJAY_ALLOWED_DOMAINS"); v != "" {
		cfg.AllowedDomains = splitCSV(v)
	}
	if v := env("DJAYJAY_ADMIN_EMAILS"); v != "" {
		cfg.AdminEmails = splitCSV(v)
	}

	if v := env("DJAYJAY_IAP_AUDIENCE"); v != "" {
		cfg.IAPAudience = v
	}
	if v := env("DJAYJAY_IAP_JWKS_URL"); v != "" {
		cfg.IAPJWKsURL = v
	}

	if v := env("DJAYJAY_PROFILE_BACKEND"); v != "" {
		cfg.ProfileBackend = strings.ToLower(v)
	}
	if v := env("DJAYJAY_FIRESTORE_PROJECT"); v != "" {
		cfg.FirestoreProjectID = v
	} else if v := env("FIRESTORE_PROJECT_ID"); v != "" {
		cfg.FirestoreProjectID = v
	} else if cfg.ProfileBackend == "firestore" {
		if v := env("DJAYJAY_GCP_PROJECT"); v != "" {
			cfg.FirestoreProjectID = v
		}
	}
	if v := env("DJAYJAY_FIRESTORE_DATABASE"); v != "" {
		cfg.FirestoreDatabaseID = v
	} else if v := env("FIRESTORE_DATABASE_ID"); v != "" {
		cfg.FirestoreDatabaseID = v
	}
	if v := env("DJAYJAY_FIRESTORE_COLLECTION"); v != "" {
		cfg.FirestoreCollection = v
	}

	if v := env("DJAYJAY_TRUSTED_PROXY_CIDRS"); v != "" {
		cfg.TrustedProxyCIDRs = splitCSV(v)
	} else if v := env("DJAYJAY_TRUSTED_PROXIES"); v != "" {
		cfg.TrustedProxyCIDRs = splitCSV(v)
	}
	if v := env("DJAYJAY_LAN_ALLOWED_CIDRS"); v != "" {
		cfg.LANAllowedCIDRs = splitCSV(v)
	}

	if v, ok := os.LookupEnv("DJAYJAY_ENABLE_SONOS"); ok {
		cfg.EnableSonos = parseBoolStr(v)
	}
	if v, ok := os.LookupEnv("DJAYJAY_ENABLE_CAST"); ok {
		cfg.EnableCast = parseBoolStr(v)
	}
	if v := env("DJAYJAY_SONOS_SEED_IPS"); v != "" {
		cfg.SonosSeedIPs = splitCSV(v)
		if _, set := os.LookupEnv("DJAYJAY_ENABLE_SONOS"); !set {
			cfg.EnableSonos = true
		}
	}
	if v := env("DJAYJAY_CAST_BRIDGE_URL"); v != "" {
		cfg.CastBridgeURL = v
		if _, set := os.LookupEnv("DJAYJAY_ENABLE_CAST"); !set {
			cfg.EnableCast = true
		}
	}

	if v, ok := os.LookupEnv("DJAYJAY_DISABLE_FFMPEG"); ok {
		cfg.DisableFFmpeg = parseBoolStr(v)
	}
	if v, ok := os.LookupEnv("DJAYJAY_ENABLE_TRANSCODE"); ok {
		cfg.EnableTranscode = parseBoolStr(v)
	}
	if v := env("DJAYJAY_SUBSONIC_URL"); v != "" {
		cfg.SubsonicURL = v
	}
	if v := env("DJAYJAY_SUBSONIC_USER"); v != "" {
		cfg.SubsonicUser = v
	}
	if v := env("DJAYJAY_SUBSONIC_PASS"); v != "" {
		cfg.SubsonicPass = v
	}
	if v, ok := os.LookupEnv("DJAYJAY_DISABLE_AUDIUS"); ok {
		cfg.DisableAudius = parseBoolStr(v)
	}
	if v, ok := os.LookupEnv("DJAYJAY_ENABLE_LAN_DISCOVERY"); ok {
		cfg.EnableLANDiscovery = parseBoolStr(v)
	} else {
		cfg.EnableLANDiscovery = cfg.Mode != "cloud"
	}
}

func applyFlags(cfg *Config, args []string) error {
	if len(args) == 0 {
		return nil
	}
	fs := flag.NewFlagSet("djayjay", flag.ContinueOnError)
	var (
		musicDirs      = strings.Join(cfg.MusicDirs, ",")
		allowedEmails  = strings.Join(cfg.AllowedEmails, ",")
		allowedDomains = strings.Join(cfg.AllowedDomains, ",")
		adminEmails    = strings.Join(cfg.AdminEmails, ",")
		trustedProxies = strings.Join(cfg.TrustedProxyCIDRs, ",")
		lanCIDRs       = strings.Join(cfg.LANAllowedCIDRs, ",")
		sonosSeeds     = strings.Join(cfg.SonosSeedIPs, ",")
	)

	fs.StringVar(&cfg.Mode, "mode", cfg.Mode, "runtime mode (local|cloud)")
	fs.StringVar(&cfg.ListenAddr, "listen", cfg.ListenAddr, "HTTP listen address")
	fs.StringVar(&cfg.StreamListenAddr, "stream-listen", cfg.StreamListenAddr, "stream HTTP listen address")
	fs.StringVar(&cfg.StreamPublicBaseURL, "stream-public-base-url", cfg.StreamPublicBaseURL, "stream public base URL")
	fs.StringVar(&cfg.BasePath, "base-path", cfg.BasePath, "URL base path")
	fs.StringVar(&cfg.MediaSource, "media-source", cfg.MediaSource, "media source (local|gcs|sftp)")
	fs.StringVar(&musicDirs, "music-dirs", musicDirs, "comma-separated music directories")
	fs.StringVar(&cfg.DataDir, "data-dir", cfg.DataDir, "data directory")
	fs.StringVar(&cfg.ExternalCatalogDB, "external-catalog-db", cfg.ExternalCatalogDB, "read-only external SQLite catalog path")
	fs.StringVar(&cfg.GCSBucket, "gcs-bucket", cfg.GCSBucket, "GCS bucket name")
	fs.StringVar(&cfg.GCSPrefix, "gcs-prefix", cfg.GCSPrefix, "GCS object prefix")
	fs.StringVar(&cfg.SFTPHost, "sftp-host", cfg.SFTPHost, "SFTP/SSH media host")
	fs.IntVar(&cfg.SFTPPort, "sftp-port", cfg.SFTPPort, "SFTP/SSH media port")
	fs.StringVar(&cfg.SFTPUser, "sftp-user", cfg.SFTPUser, "SFTP/SSH media username")
	fs.StringVar(&cfg.SFTPRoot, "sftp-root", cfg.SFTPRoot, "SFTP/SSH remote POSIX music root")
	fs.StringVar(&cfg.SFTPKeyFile, "sftp-key-file", cfg.SFTPKeyFile, "SSH private key path for SFTP media source")
	fs.StringVar(&cfg.SFTPKnownHosts, "sftp-known-hosts", cfg.SFTPKnownHosts, "SSH known_hosts path for strict host key verification")
	fs.Int64Var(&cfg.CacheMaxBytes, "cache-max-bytes", cfg.CacheMaxBytes, "max cache size in bytes")
	fs.StringVar(&cfg.AuthMode, "auth-mode", cfg.AuthMode, "auth mode (none|token|google-oauth|iap|iap-oauth|tailscale)")
	fs.StringVar(&cfg.AuthToken, "auth-token", cfg.AuthToken, "bearer auth token")
	fs.StringVar(&cfg.SessionSecret, "session-secret", cfg.SessionSecret, "session secret")
	fs.BoolVar(&cfg.AllowPublicDemo, "allow-public-demo", cfg.AllowPublicDemo, "allow read-only public demo mode")
	fs.BoolVar(&cfg.AllowLANPlayback, "allow-lan-playback", cfg.AllowLANPlayback, "allow LAN/Tailnet clients to control playback/outputs without admin auth (local mode only)")
	fs.StringVar(&cfg.GoogleClientID, "google-client-id", cfg.GoogleClientID, "Google OAuth client ID")
	fs.StringVar(&cfg.GoogleClientSecret, "google-client-secret", cfg.GoogleClientSecret, "Google OAuth client secret")
	fs.StringVar(&cfg.GoogleRedirectURL, "google-redirect-url", cfg.GoogleRedirectURL, "Google OAuth redirect URL")
	fs.StringVar(&cfg.PublicBaseURL, "public-base-url", cfg.PublicBaseURL, "public base URL")
	fs.StringVar(&allowedEmails, "allowed-emails", allowedEmails, "comma-separated allowed user emails")
	fs.StringVar(&allowedDomains, "allowed-domains", allowedDomains, "comma-separated allowed email domains")
	fs.StringVar(&adminEmails, "admin-emails", adminEmails, "comma-separated admin user emails")
	fs.StringVar(&cfg.IAPAudience, "iap-audience", cfg.IAPAudience, "Cloud IAP JWT audience")
	fs.StringVar(&cfg.ProfileBackend, "profile-backend", cfg.ProfileBackend, "profile store backend (sqlite|firestore)")
	fs.StringVar(&cfg.FirestoreProjectID, "firestore-project", cfg.FirestoreProjectID, "Firestore GCP project ID")
	fs.StringVar(&cfg.FirestoreDatabaseID, "firestore-database", cfg.FirestoreDatabaseID, "Firestore database ID")
	fs.StringVar(&cfg.FirestoreCollection, "firestore-collection", cfg.FirestoreCollection, "Firestore root profile collection")
	fs.StringVar(&trustedProxies, "trusted-proxies", trustedProxies, "comma-separated trusted proxy CIDRs")
	fs.StringVar(&lanCIDRs, "lan-allowed-cidrs", lanCIDRs, "comma-separated LAN allowed CIDRs")
	fs.BoolVar(&cfg.EnableSonos, "enable-sonos", cfg.EnableSonos, "enable Sonos output")
	fs.BoolVar(&cfg.EnableCast, "enable-cast", cfg.EnableCast, "enable Cast output")
	fs.StringVar(&sonosSeeds, "sonos-seed-ips", sonosSeeds, "comma-separated Sonos seed IPs")
	fs.StringVar(&cfg.CastBridgeURL, "cast-bridge-url", cfg.CastBridgeURL, "Cast HTTP bridge URL")
	fs.BoolVar(&cfg.DisableFFmpeg, "disable-ffmpeg", cfg.DisableFFmpeg, "disable ffmpeg usage")
	fs.BoolVar(&cfg.EnableTranscode, "enable-transcode", cfg.EnableTranscode, "enable ffmpeg transcoding")
	fs.StringVar(&cfg.SubsonicURL, "subsonic-url", cfg.SubsonicURL, "OpenSubsonic / Navidrome server base URL")
	fs.StringVar(&cfg.SubsonicUser, "subsonic-user", cfg.SubsonicUser, "OpenSubsonic / Navidrome username")
	fs.StringVar(&cfg.SubsonicPass, "subsonic-pass", cfg.SubsonicPass, "OpenSubsonic / Navidrome password or token")
	fs.BoolVar(&cfg.DisableAudius, "disable-audius", cfg.DisableAudius, "disable zero-login Audius streaming proxy")
	fs.BoolVar(&cfg.EnableLANDiscovery, "enable-lan-discovery", cfg.EnableLANDiscovery, "enable LAN SSDP/mDNS media server discovery (local mode only)")

	if err := fs.Parse(args); err != nil {
		return err
	}

	seen := make(map[string]bool)
	fs.Visit(func(f *flag.Flag) { seen[f.Name] = true })
	if seen["music-dirs"] {
		cfg.MusicDirs = splitCSV(musicDirs)
	}
	if seen["allowed-emails"] {
		cfg.AllowedEmails = splitCSV(allowedEmails)
	}
	if seen["allowed-domains"] {
		cfg.AllowedDomains = splitCSV(allowedDomains)
	}
	if seen["admin-emails"] {
		cfg.AdminEmails = splitCSV(adminEmails)
	}
	if seen["trusted-proxies"] {
		cfg.TrustedProxyCIDRs = splitCSV(trustedProxies)
	}
	if seen["lan-allowed-cidrs"] {
		cfg.LANAllowedCIDRs = splitCSV(lanCIDRs)
	}
	if seen["sonos-seed-ips"] {
		cfg.SonosSeedIPs = splitCSV(sonosSeeds)
	}
	return nil
}

// Normalize canonicalizes config fields before validation.
func (c *Config) Normalize() {
	c.Mode = strings.ToLower(strings.TrimSpace(c.Mode))
	if c.Mode == "" {
		c.Mode = DefaultMode
	}
	c.ListenAddr = strings.TrimSpace(c.ListenAddr)
	if c.ListenAddr == "" {
		c.ListenAddr = DefaultListenAddr
	}
	c.StreamListenAddr = strings.TrimSpace(c.StreamListenAddr)
	c.StreamPublicBaseURL = strings.TrimRight(strings.TrimSpace(c.StreamPublicBaseURL), "/")
	c.PublicBaseURL = strings.TrimRight(strings.TrimSpace(c.PublicBaseURL), "/")
	c.BasePath = normalizeBasePath(c.BasePath)
	c.AuthMode = strings.ToLower(strings.TrimSpace(c.AuthMode))
	if c.AuthMode == "" {
		c.AuthMode = DefaultAuthMode
	}
	c.ProfileBackend = strings.ToLower(strings.TrimSpace(c.ProfileBackend))
	if c.ProfileBackend == "" {
		c.ProfileBackend = DefaultProfileBackend
	}
	c.FirestoreProjectID = strings.TrimSpace(c.FirestoreProjectID)
	c.FirestoreDatabaseID = strings.TrimSpace(c.FirestoreDatabaseID)
	if c.FirestoreDatabaseID == "" {
		c.FirestoreDatabaseID = DefaultFirestoreDatabaseID
	}
	c.FirestoreCollection = strings.TrimSpace(c.FirestoreCollection)
	if c.FirestoreCollection == "" {
		c.FirestoreCollection = DefaultFirestoreCollection
	}
	if c.DataDir == "" {
		c.DataDir = DefaultDataDir
	}
	c.MediaSource = strings.ToLower(strings.TrimSpace(c.MediaSource))
	c.ExternalCatalogDB = strings.TrimSpace(c.ExternalCatalogDB)
	c.SFTPHost = strings.TrimSpace(c.SFTPHost)
	if c.SFTPPort <= 0 {
		c.SFTPPort = 22
	}
	c.SFTPUser = strings.TrimSpace(c.SFTPUser)
	c.SFTPRoot = strings.TrimSpace(c.SFTPRoot)
	if c.SFTPRoot == "" {
		c.SFTPRoot = "/music"
	} else if c.SFTPRoot != "/" {
		c.SFTPRoot = strings.TrimRight(c.SFTPRoot, "/")
		if c.SFTPRoot == "" {
			c.SFTPRoot = "/"
		}
	}
	c.SFTPKeyFile = strings.TrimSpace(c.SFTPKeyFile)
	c.SFTPKnownHosts = strings.TrimSpace(c.SFTPKnownHosts)
	if c.DisableFFmpeg {
		c.EnableTranscode = false
	}
	c.SubsonicURL = strings.TrimRight(strings.TrimSpace(c.SubsonicURL), "/")
	c.SubsonicUser = strings.TrimSpace(c.SubsonicUser)
	if c.Mode == "cloud" {
		c.EnableLANDiscovery = false
		c.SFTPHost = ""
		c.SFTPUser = ""
		c.SFTPKeyFile = ""
		c.SFTPKnownHosts = ""
		c.ExternalCatalogDB = ""
		c.SubsonicURL = ""
		c.SubsonicUser = ""
		c.SubsonicPass = ""
	}
}

// Validate enforces fail-closed security, network, and binary constraints.
func (c *Config) Validate() error {
	c.Normalize()

	switch c.Mode {
	case "local", "cloud":
	default:
		return fmt.Errorf("invalid mode %q: must be local or cloud", c.Mode)
	}

	if _, _, err := net.SplitHostPort(c.ListenAddr); err != nil {
		return fmt.Errorf("invalid listen address %q: %w", c.ListenAddr, err)
	}
	if c.StreamListenAddr != "" {
		if _, _, err := net.SplitHostPort(c.StreamListenAddr); err != nil {
			return fmt.Errorf("invalid stream listen address %q: %w", c.StreamListenAddr, err)
		}
	}
	if c.CacheMaxBytes < 0 {
		return errors.New("cache_max_bytes must be >= 0")
	}

	switch c.AuthMode {
	case "none":
		if (!IsLoopbackListenAddr(c.ListenAddr) || c.Mode == "cloud") && !c.AllowPublicDemo {
			return fmt.Errorf("refusing unauthenticated auth_mode=none on non-loopback/cloud address %q unless AllowPublicDemo=true", c.ListenAddr)
		}
	case "token":
		if len(strings.TrimSpace(c.AuthToken)) < minAuthTokenLength {
			return fmt.Errorf("auth_mode=token requires AuthToken of at least %d characters", minAuthTokenLength)
		}
	case "google-oauth", "iap-oauth":
		if strings.TrimSpace(c.GoogleClientID) == "" || strings.TrimSpace(c.GoogleClientSecret) == "" {
			return fmt.Errorf("auth_mode=%s requires GoogleClientID and GoogleClientSecret", c.AuthMode)
		}
		if c.Mode == "cloud" && len(strings.TrimSpace(c.SessionSecret)) < minCloudSessionSecretLen {
			return fmt.Errorf("auth_mode=%s in cloud mode requires SessionSecret of at least %d characters", c.AuthMode, minCloudSessionSecretLen)
		}
	case "iap":
		if strings.TrimSpace(c.IAPAudience) == "" {
			return errors.New("auth_mode=iap requires IAPAudience")
		}
	case "tailscale":
		if len(c.TrustedProxyCIDRs) == 0 {
			return errors.New("auth_mode=tailscale requires TrustedProxyCIDRs")
		}
	default:
		return fmt.Errorf("invalid auth_mode %q", c.AuthMode)
	}

	switch c.ProfileBackend {
	case "sqlite":
	case "firestore":
		if c.FirestoreProjectID == "" {
			return errors.New("profile_backend=firestore requires FirestoreProjectID")
		}
		if !isValidFirestoreCollection(c.FirestoreCollection) {
			return fmt.Errorf("invalid firestore_collection %q: must match ^[a-zA-Z0-9_-]{1,64}$", c.FirestoreCollection)
		}
	default:
		return fmt.Errorf("invalid profile_backend %q: must be sqlite or firestore", c.ProfileBackend)
	}

	if c.AllowLANPlayback && c.Mode == "cloud" {
		return errors.New("allow_lan_playback cannot be enabled in cloud mode")
	}

	switch c.MediaSource {
	case "", "local", "gcs", "sftp":
	default:
		return fmt.Errorf("invalid media_source %q: must be local, gcs, or sftp", c.MediaSource)
	}
	if c.Mode == "cloud" && c.MediaSource == "sftp" {
		return errors.New("sftp media source cannot be enabled in cloud mode")
	}
	if c.SFTPHost != "" {
		if c.SFTPPort < 1 || c.SFTPPort > 65535 {
			return fmt.Errorf("invalid sftp_port %d: must be 1..65535", c.SFTPPort)
		}
		if !strings.HasPrefix(c.SFTPRoot, "/") {
			return fmt.Errorf("invalid sftp_root %q: must be an absolute POSIX path", c.SFTPRoot)
		}
	}

	if _, err := ParseCIDRs(c.TrustedProxyCIDRs); err != nil {
		return fmt.Errorf("invalid trusted_proxy_cidrs: %w", err)
	}
	if _, err := ParseCIDRs(c.LANAllowedCIDRs); err != nil {
		return fmt.Errorf("invalid lan_allowed_cidrs: %w", err)
	}

	if !c.DisableFFmpeg {
		if _, err := exec.LookPath("ffmpeg"); err != nil && c.EnableTranscode {
			return fmt.Errorf("ffmpeg required when EnableTranscode=true and DisableFFmpeg=false: %w", err)
		}
	}

	return nil
}

// IsLoopbackListenAddr reports whether addr binds strictly to a loopback host.
func IsLoopbackListenAddr(addr string) bool {
	host, _, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil {
		return false
	}
	host = strings.Trim(host, "[]")
	if host == "" {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// ParseCIDRs parses a slice of CIDR strings (or bare IPs, promoted to /32 or /128).
func ParseCIDRs(raw []string) ([]*net.IPNet, error) {
	out := make([]*net.IPNet, 0, len(raw))
	for _, item := range raw {
		s := strings.TrimSpace(item)
		if s == "" {
			continue
		}
		if !strings.Contains(s, "/") {
			ip := net.ParseIP(s)
			if ip == nil {
				return nil, fmt.Errorf("invalid IP/CIDR %q", s)
			}
			bits := 128
			if ip4 := ip.To4(); ip4 != nil {
				ip = ip4
				bits = 32
			}
			out = append(out, &net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)})
			continue
		}
		_, ipNet, err := net.ParseCIDR(s)
		if err != nil {
			return nil, fmt.Errorf("invalid CIDR %q: %w", s, err)
		}
		out = append(out, ipNet)
	}
	return out, nil
}

func normalizeBasePath(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "/" {
		return "/"
	}
	if !strings.HasPrefix(trimmed, "/") {
		trimmed = "/" + trimmed
	}
	cleaned := path.Clean(trimmed)
	if cleaned == "." {
		return "/"
	}
	return cleaned
}

func splitCSV(raw string) []string {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if s := strings.TrimSpace(p); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func env(key string) string {
	return strings.TrimSpace(os.Getenv(key))
}

func parseBoolEnv(key string) bool {
	return parseBoolStr(os.Getenv(key))
}

func parseBoolStr(raw string) bool {
	b, err := strconv.ParseBool(strings.TrimSpace(raw))
	return err == nil && b
}

func isValidFirestoreCollection(name string) bool {
	if len(name) == 0 || len(name) > 64 {
		return false
	}
	for i := 0; i < len(name); i++ {
		ch := name[i]
		if !((ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '_' || ch == '-') {
			return false
		}
	}
	return true
}

func envOrFlagSet(envKey string, args []string, flagName string) bool {
	if _, ok := os.LookupEnv(envKey); ok {
		return true
	}
	for _, arg := range args {
		if arg == "-"+flagName || arg == "--"+flagName ||
			strings.HasPrefix(arg, "-"+flagName+"=") ||
			strings.HasPrefix(arg, "--"+flagName+"=") {
			return true
		}
	}
	return false
}
