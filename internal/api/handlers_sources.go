package api

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/jpaquay/djayjay-soundhub/internal/security"
	"github.com/jpaquay/djayjay-soundhub/internal/sources"
	"github.com/jpaquay/djayjay-soundhub/internal/stream"
)

func (s *Server) handleSourcesCapabilities(w http.ResponseWriter, r *http.Request) {
	caps := s.sources.Capabilities()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                    true,
		"audius_enabled":        caps.AudiusEnabled,
		"spotify_match_enabled": caps.SpotifyMatchEnabled,
		"subsonic_enabled":      caps.SubsonicEnabled,
		"subsonic_connected":    caps.SubsonicConnected,
		"lan_discovery_enabled": caps.LANDiscoveryEnabled,
		"subsonic":              s.sources.Subsonic.Status(),
	})
}

func (s *Server) handleAudiusTrending(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	genre := strings.TrimSpace(q.Get("genre"))
	limit := parseIntQuery(q.Get("limit"), 20)
	tracks, err := s.sources.Audius.TrendingTracks(r.Context(), genre, limit)
	if err != nil {
		writeSourceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"tracks": tracks,
	})
}

func (s *Server) handleAudiusSearch(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	query := strings.TrimSpace(q.Get("q"))
	limit := parseIntQuery(q.Get("limit"), 24)
	tracks, err := s.sources.Audius.SearchTracks(r.Context(), query, limit)
	if err != nil {
		writeSourceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"tracks": tracks,
	})
}

func (s *Server) handleAudiusPlaylists(w http.ResponseWriter, r *http.Request) {
	limit := parseIntQuery(r.URL.Query().Get("limit"), 10)
	playlists, err := s.sources.Audius.TrendingPlaylists(r.Context(), limit)
	if err != nil {
		writeSourceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"playlists": playlists,
	})
}

func (s *Server) handleAudiusPlaylistTracks(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	tracks, err := s.sources.Audius.PlaylistTracks(r.Context(), id)
	if err != nil {
		writeSourceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"tracks": tracks,
	})
}

func (s *Server) handleAudiusStream(w http.ResponseWriter, r *http.Request) {
	rangeHdr, ok := validatedProxyRange(w, r)
	if !ok {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	resp, err := s.sources.Audius.OpenStream(r.Context(), id, rangeHdr)
	if err != nil {
		writeSourceError(w, err)
		return
	}
	defer resp.Body.Close()
	proxyMediaStream(w, r, resp)
}

func (s *Server) handleSpotifyResolve(w http.ResponseWriter, r *http.Request) {
	var body struct {
		URL string `json:"url"`
	}
	if !readJSONBody(w, r, &body) {
		return
	}
	res, err := s.sources.Spotify.Resolve(r.Context(), body.URL)
	if err != nil {
		writeSourceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handlePreviewStream(w http.ResponseWriter, r *http.Request) {
	rangeHdr, ok := validatedProxyRange(w, r)
	if !ok {
		return
	}
	tok := strings.TrimSpace(r.PathValue("token"))
	resp, err := s.sources.Spotify.OpenPreviewStream(r.Context(), tok, rangeHdr)
	if err != nil {
		writeSourceError(w, err)
		return
	}
	defer resp.Body.Close()
	proxyMediaStream(w, r, resp)
}

func (s *Server) requirePersonalMediaServerEnabled(w http.ResponseWriter) bool {
	if s.cfg.Mode == "cloud" || s.sources == nil || s.sources.Subsonic == nil || !s.sources.Subsonic.Enabled() {
		security.WriteJSONError(w, http.StatusForbidden, "personal media server disabled in cloud mode")
		return false
	}
	return true
}

func (s *Server) handleMediaServerStatus(w http.ResponseWriter, r *http.Request) {
	if !s.requirePersonalMediaServerEnabled(w) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"subsonic": s.sources.Subsonic.Status(),
	})
}

func (s *Server) handleMediaServerConnect(w http.ResponseWriter, r *http.Request) {
	if !s.requirePersonalMediaServerEnabled(w) {
		return
	}
	var body struct {
		URL      string `json:"url"`
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if !readJSONBody(w, r, &body) {
		return
	}
	st, err := s.sources.Subsonic.Connect(r.Context(), body.URL, body.Username, body.Password)
	if err != nil {
		writeSourceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"subsonic": st,
	})
}

func (s *Server) handleMediaServerDisconnect(w http.ResponseWriter, r *http.Request) {
	if !s.requirePersonalMediaServerEnabled(w) {
		return
	}
	st := s.sources.Subsonic.Disconnect()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"subsonic": st,
	})
}

func (s *Server) handleSubsonicTracks(w http.ResponseWriter, r *http.Request) {
	if !s.requirePersonalMediaServerEnabled(w) {
		return
	}
	q := r.URL.Query()
	query := strings.TrimSpace(q.Get("q"))
	limit := parseIntQuery(q.Get("limit"), 30)
	tracks, err := s.sources.Subsonic.SearchTracks(r.Context(), query, limit)
	if err != nil {
		writeSourceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"tracks": tracks,
	})
}

func (s *Server) handleSubsonicPlaylists(w http.ResponseWriter, r *http.Request) {
	if !s.requirePersonalMediaServerEnabled(w) {
		return
	}
	playlists, err := s.sources.Subsonic.Playlists(r.Context())
	if err != nil {
		writeSourceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"playlists": playlists,
	})
}

func (s *Server) handleSubsonicPlaylistTracks(w http.ResponseWriter, r *http.Request) {
	if !s.requirePersonalMediaServerEnabled(w) {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	tracks, err := s.sources.Subsonic.PlaylistTracks(r.Context(), id)
	if err != nil {
		writeSourceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"tracks": tracks,
	})
}

func (s *Server) handleSubsonicStream(w http.ResponseWriter, r *http.Request) {
	if !s.requirePersonalMediaServerEnabled(w) {
		return
	}
	rangeHdr, ok := validatedProxyRange(w, r)
	if !ok {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	resp, err := s.sources.Subsonic.OpenStream(r.Context(), id, rangeHdr)
	if err != nil {
		writeSourceError(w, err)
		return
	}
	defer resp.Body.Close()
	proxyMediaStream(w, r, resp)
}

func (s *Server) handleDiscoverServers(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Mode == "cloud" || !s.sources.Discovery.Enabled() {
		security.WriteJSONError(w, http.StatusForbidden, "LAN discovery disabled in cloud mode")
		return
	}
	servers, err := s.sources.Discovery.Discover(r.Context())
	if err != nil {
		writeSourceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"servers": servers,
	})
}

func (s *Server) handleDLNABrowse(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Mode == "cloud" || !s.sources.Discovery.Enabled() {
		security.WriteJSONError(w, http.StatusForbidden, "LAN discovery disabled in cloud mode")
		return
	}
	q := r.URL.Query()
	serverID := strings.TrimSpace(q.Get("server_id"))
	objectID := strings.TrimSpace(q.Get("object_id"))
	res, err := s.sources.Discovery.BrowseDLNA(r.Context(), serverID, objectID)
	if err != nil {
		writeSourceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleDLNAStream(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Mode == "cloud" || !s.sources.Discovery.Enabled() {
		security.WriteJSONError(w, http.StatusForbidden, "LAN discovery disabled in cloud mode")
		return
	}
	rangeHdr, ok := validatedProxyRange(w, r)
	if !ok {
		return
	}
	tok := strings.TrimSpace(r.PathValue("token"))
	resp, err := s.sources.Discovery.OpenDLNAStream(r.Context(), tok, rangeHdr)
	if err != nil {
		writeSourceError(w, err)
		return
	}
	defer resp.Body.Close()
	proxyMediaStream(w, r, resp)
}

func validatedProxyRange(w http.ResponseWriter, r *http.Request) (string, bool) {
	raw := r.Header.Get("Range")
	if raw == "" {
		return "", true
	}
	_, _, hasRange, err := stream.ParseSingleByteRange(raw, -1)
	if err != nil {
		stream.WriteRangeNotSatisfiable(w, r, -1)
		return "", false
	}
	if !hasRange {
		return "", true
	}
	return strings.TrimSpace(raw), true
}

func proxyMediaStream(w http.ResponseWriter, r *http.Request, resp *http.Response) {
	_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
	sources.CopyStreamHeaders(w, resp)
	if w.Header().Get("Content-Type") == "" {
		w.Header().Set("Content-Type", "audio/mpeg")
	}
	w.Header().Set("Cache-Control", "private, no-store")
	w.WriteHeader(resp.StatusCode)
	if r.Method == http.MethodHead {
		return
	}
	var buf [32 * 1024]byte
	_, _ = io.CopyBuffer(w, resp.Body, buf[:])
}

func writeSourceError(w http.ResponseWriter, err error) {
	status := http.StatusBadGateway
	switch {
	case errors.Is(err, sources.ErrInvalidInput):
		status = http.StatusBadRequest
	case errors.Is(err, sources.ErrNotFound):
		status = http.StatusNotFound
	case errors.Is(err, sources.ErrNotConnected):
		status = http.StatusConflict
	case errors.Is(err, sources.ErrDisabled):
		status = http.StatusForbidden
	case errors.Is(err, security.ErrSSRFBlocked):
		status = http.StatusForbidden
	}
	security.WriteJSONError(w, status, security.SanitizeError(err, 180))
}
