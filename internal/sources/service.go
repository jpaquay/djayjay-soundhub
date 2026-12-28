package sources

import (
	"net/http"

	"github.com/jpaquay/djayjay-soundhub/internal/catalog"
	"github.com/jpaquay/djayjay-soundhub/internal/config"
)

// Service bundles all remote & LAN audio sources behind one unified facade.
type Service struct {
	Audius    *AudiusClient
	Subsonic  *SubsonicManager
	Spotify   *SpotifyMatcher
	Discovery *LANDiscovery
}

// NewService constructs a Service configured from cfg and catalog store.
func NewService(cfg *config.Config, store *catalog.Store) *Service {
	if cfg == nil {
		cfg = &config.Config{Mode: config.DefaultMode}
	}
	allowLAN := cfg.Mode != "cloud"
	aud := NewAudiusClient(!cfg.DisableAudius)
	sub := NewSubsonicManager(allowLAN, cfg.SubsonicURL, cfg.SubsonicUser, cfg.SubsonicPass)
	sub.SetEnabled(allowLAN)
	sp := NewSpotifyMatcher(store, sub, aud)
	disc := NewLANDiscovery(allowLAN && cfg.EnableLANDiscovery, cfg.MusicDirs, sub)
	return &Service{
		Audius:    aud,
		Subsonic:  sub,
		Spotify:   sp,
		Discovery: disc,
	}
}

// Capabilities returns current availability flags for all external and LAN sources.
func (s *Service) Capabilities() Capabilities {
	if s == nil {
		return Capabilities{}
	}
	return Capabilities{
		AudiusEnabled:       s.Audius != nil && s.Audius.Enabled(),
		SpotifyMatchEnabled: s.Spotify != nil,
		SubsonicEnabled:     s.Subsonic != nil && s.Subsonic.Enabled(),
		SubsonicConnected:   s.Subsonic != nil && s.Subsonic.Connected(),
		LANDiscoveryEnabled: s.Discovery != nil && s.Discovery.Enabled(),
	}
}

// CopyStreamHeaders forwards safe HTTP media headers from upstream resp to w.
func CopyStreamHeaders(w http.ResponseWriter, resp *http.Response) {
	copyStreamHeaders(w.Header(), resp.Header)
}
