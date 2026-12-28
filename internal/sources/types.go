package sources

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/jpaquay/djayjay-soundhub/internal/security"
)

const (
	maxTokenRegistryEntries = 500
	tokenRegistryTTL        = 30 * time.Minute
	maxMetadataBodyBytes    = 4 << 20 // 4 MiB
)

var (
	ErrDisabled       = errors.New("sources: provider disabled")
	ErrInvalidInput   = errors.New("sources: invalid input")
	ErrNotConnected   = errors.New("sources: personal media server not connected")
	ErrNotFound       = errors.New("sources: item not found")
	ErrUpstreamFailed = errors.New("sources: upstream request failed")
)

// RemoteTrack represents a playable or matched track from Audius, OpenSubsonic, DLNA, or Preview fallback.
type RemoteTrack struct {
	ID             string  `json:"id"`
	Source         string  `json:"source"`
	Title          string  `json:"title"`
	Artist         string  `json:"artist"`
	Album          string  `json:"album,omitempty"`
	Genre          string  `json:"genre,omitempty"`
	BPM            float64 `json:"bpm,omitempty"`
	KeyCamelot     string  `json:"key_camelot,omitempty"`
	DurationSec    float64 `json:"duration_sec,omitempty"`
	StreamURL      string  `json:"stream_url,omitempty"`
	ArtworkURL     string  `json:"artwork_url,omitempty"`
	PlayableReason string  `json:"playable_reason"`
	ExternalID     string  `json:"external_id,omitempty"`
	MatchSource    string  `json:"match_source,omitempty"`
	SpotifyURI     string  `json:"spotify_uri,omitempty"`
}

// PlaylistSummary describes a remote or media-server playlist.
type PlaylistSummary struct {
	ID          string `json:"id"`
	Source      string `json:"source"`
	Name        string `json:"name"`
	Creator     string `json:"creator,omitempty"`
	TrackCount  int    `json:"track_count,omitempty"`
	Description string `json:"description,omitempty"`
}

// DiscoveredServer describes a plug-and-play LAN/local media server.
type DiscoveredServer struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Kind          string `json:"kind"` // subsonic | dlna | local_dir
	URL           string `json:"url,omitempty"`
	Host          string `json:"host,omitempty"`
	Port          int    `json:"port,omitempty"`
	DiscoveredVia string `json:"discovered_via"`
	Browseable    bool   `json:"browseable"`
	Connected     bool   `json:"connected,omitempty"`
}

// Capabilities advertises active source integrations.
type Capabilities struct {
	AudiusEnabled       bool `json:"audius_enabled"`
	SpotifyMatchEnabled bool `json:"spotify_match_enabled"`
	SubsonicEnabled     bool `json:"subsonic_enabled"`
	SubsonicConnected   bool `json:"subsonic_connected"`
	LANDiscoveryEnabled bool `json:"lan_discovery_enabled"`
}

type tokenEntry struct {
	TargetURL string
	Extra     string
	CreatedAt time.Time
}

// StreamTokenRegistry maps opaque CSPRNG tokens (pv_<hex>, dlna_<hex>) to validated URLs.
type StreamTokenRegistry struct {
	mu      sync.Mutex
	prefix  string
	entries map[string]tokenEntry
	order   []string
	now     func() time.Time
}

// NewStreamTokenRegistry creates a bounded TTL registry for opaque stream/server tokens.
func NewStreamTokenRegistry(prefix string) *StreamTokenRegistry {
	return &StreamTokenRegistry{
		prefix:  prefix,
		entries: make(map[string]tokenEntry),
		now:     time.Now,
	}
}

// Put stores targetURL under an opaque random token and returns the token.
func (r *StreamTokenRegistry) Put(targetURL, extra string) string {
	r.mu.Lock()
	defer r.mu.Unlock()

	now := r.now()
	r.evictExpiredLocked(now)

	for k, e := range r.entries {
		if e.TargetURL == targetURL && e.Extra == extra {
			return k
		}
	}

	var b [12]byte
	_, _ = rand.Read(b[:])
	tok := r.prefix + hex.EncodeToString(b[:])

	for len(r.order) >= maxTokenRegistryEntries {
		oldest := r.order[0]
		r.order = r.order[1:]
		delete(r.entries, oldest)
	}

	r.entries[tok] = tokenEntry{
		TargetURL: targetURL,
		Extra:     extra,
		CreatedAt: now,
	}
	r.order = append(r.order, tok)
	return tok
}

// Get looks up a non-expired token entry.
func (r *StreamTokenRegistry) Get(tok string) (tokenEntry, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()

	now := r.now()
	e, ok := r.entries[tok]
	if !ok {
		return tokenEntry{}, false
	}
	if now.Sub(e.CreatedAt) > tokenRegistryTTL {
		delete(r.entries, tok)
		return tokenEntry{}, false
	}
	return e, true
}

func (r *StreamTokenRegistry) evictExpiredLocked(now time.Time) {
	kept := r.order[:0]
	for _, k := range r.order {
		e, ok := r.entries[k]
		if !ok || now.Sub(e.CreatedAt) > tokenRegistryTTL {
			delete(r.entries, k)
			continue
		}
		kept = append(kept, k)
	}
	r.order = kept
}

func newSSRFProtectedClient(allowLAN bool, requireHTTPS bool, timeout time.Duration) *http.Client {
	dialer := security.SafeOutboundDialer(allowLAN)
	tr := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			if ip := net.ParseIP(host); ip != nil {
				if err := security.ValidateDialAddress(net.JoinHostPort(ip.String(), port), allowLAN); err != nil {
					return nil, err
				}
				return dialer.DialContext(ctx, network, addr)
			}
			ips, err := net.DefaultResolver.LookupIP(ctx, "ip", host)
			if err != nil {
				return nil, err
			}
			for _, ip := range ips {
				target := net.JoinHostPort(ip.String(), port)
				if err := security.ValidateDialAddress(target, allowLAN); err != nil {
					continue
				}
				conn, derr := dialer.DialContext(ctx, network, target)
				if derr == nil {
					return conn, nil
				}
			}
			return nil, security.ErrSSRFBlocked
		},
		MaxIdleConns:          16,
		IdleConnTimeout:       30 * time.Second,
		TLSHandshakeTimeout:   6 * time.Second,
		ResponseHeaderTimeout: 10 * time.Second,
	}

	return &http.Client{
		Transport: tr,
		Timeout:   timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			scheme := strings.ToLower(req.URL.Scheme)
			if requireHTTPS && scheme != "https" {
				return security.ErrSSRFBlocked
			}
			if !requireHTTPS && scheme != "http" && scheme != "https" {
				return security.ErrSSRFBlocked
			}
			if ip := net.ParseIP(req.URL.Hostname()); ip != nil {
				if err := security.ValidateDialAddress(ip.String(), allowLAN); err != nil {
					return err
				}
			}
			return nil
		},
	}
}

func validatePublicHTTPSURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Hostname() == "" {
		return nil, ErrInvalidInput
	}
	if ip := net.ParseIP(u.Hostname()); ip != nil {
		if err := security.ValidateDialAddress(ip.String(), false); err != nil {
			return nil, err
		}
	}
	return u, nil
}

func isSafeID(s string, maxLen int) bool {
	if s == "" || len(s) > maxLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		ok := (c >= 'a' && c <= 'z') ||
			(c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') ||
			c == '_' || c == '-' || c == '.' || c == ':'
		if !ok {
			return false
		}
	}
	return true
}

func sanitizeLabel(s string, maxLen int) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(s) {
		if r < 0x20 || r == 0x7f {
			continue
		}
		b.WriteRune(r)
		if b.Len() >= maxLen {
			break
		}
	}
	return strings.TrimSpace(b.String())
}

func copyStreamHeaders(dst, src http.Header) {
	for _, h := range []string{"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges"} {
		if v := src.Get(h); v != "" {
			dst.Set(h, v)
		}
	}
}
