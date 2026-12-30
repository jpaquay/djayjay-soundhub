package sources

import (
	"context"
	"crypto/md5"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jpaquay/djayjay-soundhub/internal/security"
)

const subsonicAPIVersion = "1.16.1"

// SubsonicStatus summarizes the connected OpenSubsonic/Navidrome server without leaking credentials.
type SubsonicStatus struct {
	Connected     bool   `json:"connected"`
	URL           string `json:"url,omitempty"`
	Host          string `json:"host,omitempty"`
	Username      string `json:"username,omitempty"`
	ServerVersion string `json:"server_version,omitempty"`
	Type          string `json:"type,omitempty"`
}

type subsonicConfig struct {
	BaseURL       string
	Username      string
	Password      string
	ServerVersion string
	Type          string
}

// SubsonicManager manages a runtime-configurable OpenSubsonic/Navidrome client with SSRF guards.
type SubsonicManager struct {
	enabled           bool
	allowLAN          bool
	allowTestLoopback bool
	httpClient        *http.Client

	mu  sync.RWMutex
	cfg *subsonicConfig
}

// NewSubsonicManager builds a SubsonicManager; when allowLAN is false (cloud mode), private LAN targets are blocked.
func NewSubsonicManager(allowLAN bool, initialURL, initialUser, initialPass string) *SubsonicManager {
	m := &SubsonicManager{
		enabled:    true,
		allowLAN:   allowLAN,
		httpClient: newSSRFProtectedClient(allowLAN, false, 10*time.Second),
	}
	if strings.TrimSpace(initialURL) != "" && strings.TrimSpace(initialUser) != "" && initialPass != "" {
		if normalized, err := m.validateServerURL(initialURL); err == nil {
			m.cfg = &subsonicConfig{
				BaseURL:  normalized,
				Username: strings.TrimSpace(initialUser),
				Password: initialPass,
				Type:     "subsonic",
			}
		}
	}
	return m
}

// SetEnabled enables or disables the OpenSubsonic integration (fail-closed in multi-tenant cloud mode).
func (m *SubsonicManager) SetEnabled(enabled bool) {
	m.mu.Lock()
	m.enabled = enabled
	if !enabled {
		m.cfg = nil
	}
	m.mu.Unlock()
}

// Enabled reports whether the OpenSubsonic integration is enabled.
func (m *SubsonicManager) Enabled() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.enabled
}

func (m *SubsonicManager) validateServerURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" {
		return "", ErrInvalidInput
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", ErrInvalidInput
	}
	if !m.allowLAN && scheme != "https" {
		return "", fmt.Errorf("%w: cloud mode requires HTTPS URLs", ErrInvalidInput)
	}
	if ip := net.ParseIP(u.Hostname()); ip != nil {
		if !(m.allowTestLoopback && ip.IsLoopback()) {
			if err := security.ValidateDialAddress(ip.String(), m.allowLAN); err != nil {
				return "", err
			}
		}
	}
	u.RawQuery = ""
	u.Fragment = ""
	return strings.TrimRight(u.String(), "/"), nil
}

// Status returns safe connection status (never includes password).
func (m *SubsonicManager) Status() SubsonicStatus {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if !m.enabled || m.cfg == nil {
		return SubsonicStatus{Connected: false}
	}
	host := m.cfg.BaseURL
	if u, err := url.Parse(m.cfg.BaseURL); err == nil {
		host = u.Host
	}
	return SubsonicStatus{
		Connected:     true,
		URL:           m.cfg.BaseURL,
		Host:          host,
		Username:      m.cfg.Username,
		ServerVersion: m.cfg.ServerVersion,
		Type:          m.cfg.Type,
	}
}

func (m *SubsonicManager) Connected() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.enabled && m.cfg != nil
}

func (m *SubsonicManager) buildAuthParams(cfg *subsonicConfig) url.Values {
	var saltBytes [8]byte
	_, _ = rand.Read(saltBytes[:])
	salt := hex.EncodeToString(saltBytes[:])
	sum := md5.Sum([]byte(cfg.Password + salt))
	token := hex.EncodeToString(sum[:])

	q := url.Values{}
	q.Set("u", cfg.Username)
	q.Set("t", token)
	q.Set("s", salt)
	q.Set("v", subsonicAPIVersion)
	q.Set("c", "djayjay-soundhub")
	q.Set("f", "json")
	return q
}

type subsonicEnvelope struct {
	SubsonicResponse struct {
		Status        string `json:"status"`
		Version       string `json:"version"`
		Type          string `json:"type"`
		ServerVersion string `json:"serverVersion"`
		Error         *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
		SearchResult3 *struct {
			Song []subsonicSong `json:"song"`
		} `json:"searchResult3"`
		RandomSongs *struct {
			Song []subsonicSong `json:"song"`
		} `json:"randomSongs"`
		Playlists *struct {
			Playlist []subsonicPlaylist `json:"playlist"`
		} `json:"playlists"`
		Playlist *struct {
			ID    string         `json:"id"`
			Name  string         `json:"name"`
			Entry []subsonicSong `json:"entry"`
		} `json:"playlist"`
	} `json:"subsonic-response"`
}

type subsonicSong struct {
	ID       string  `json:"id"`
	Title    string  `json:"title"`
	Artist   string  `json:"artist"`
	Album    string  `json:"album"`
	Genre    string  `json:"genre"`
	Duration float64 `json:"duration"`
	BPM      float64 `json:"bpm"`
	Suffix   string  `json:"suffix"`
}

type subsonicPlaylist struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Owner     string `json:"owner"`
	SongCount int    `json:"songCount"`
	Comment   string `json:"comment"`
}

func (m *SubsonicManager) callJSON(ctx context.Context, cfg *subsonicConfig, endpoint string, extra url.Values) (*subsonicEnvelope, error) {
	q := m.buildAuthParams(cfg)
	for k, vals := range extra {
		for _, v := range vals {
			q.Add(k, v)
		}
	}
	fullURL := fmt.Sprintf("%s/rest/%s?%s", cfg.BaseURL, endpoint, q.Encode())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fullURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")

	resp, err := m.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUpstreamFailed, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: subsonic HTTP %d", ErrUpstreamFailed, resp.StatusCode)
	}
	var env subsonicEnvelope
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxMetadataBodyBytes)).Decode(&env); err != nil {
		return nil, fmt.Errorf("%w: invalid subsonic JSON", ErrUpstreamFailed)
	}
	if strings.ToLower(env.SubsonicResponse.Status) != "ok" {
		msg := "subsonic error"
		if env.SubsonicResponse.Error != nil && env.SubsonicResponse.Error.Message != "" {
			msg = env.SubsonicResponse.Error.Message
		}
		return nil, fmt.Errorf("%w: %s", ErrUpstreamFailed, sanitizeLabel(msg, 120))
	}
	return &env, nil
}

// Connect verifies credentials with ping.view and saves the active OpenSubsonic connection.
func (m *SubsonicManager) Connect(ctx context.Context, rawURL, username, password string) (SubsonicStatus, error) {
	if !m.Enabled() {
		return SubsonicStatus{}, ErrDisabled
	}
	cleanURL, err := m.validateServerURL(rawURL)
	if err != nil {
		return SubsonicStatus{}, err
	}
	user := strings.TrimSpace(username)
	if user == "" || password == "" {
		return SubsonicStatus{}, ErrInvalidInput
	}
	candidate := &subsonicConfig{
		BaseURL:  cleanURL,
		Username: user,
		Password: password,
	}
	env, err := m.callJSON(ctx, candidate, "ping.view", nil)
	if err != nil {
		return SubsonicStatus{}, err
	}
	candidate.ServerVersion = sanitizeLabel(env.SubsonicResponse.ServerVersion, 48)
	if candidate.ServerVersion == "" {
		candidate.ServerVersion = sanitizeLabel(env.SubsonicResponse.Version, 48)
	}
	candidate.Type = sanitizeLabel(env.SubsonicResponse.Type, 48)
	if candidate.Type == "" {
		candidate.Type = "opensubsonic"
	}

	m.mu.Lock()
	m.cfg = candidate
	m.mu.Unlock()
	return m.Status(), nil
}

// Disconnect clears the active OpenSubsonic connection.
func (m *SubsonicManager) Disconnect() SubsonicStatus {
	m.mu.Lock()
	m.cfg = nil
	m.mu.Unlock()
	return SubsonicStatus{Connected: false}
}

func (m *SubsonicManager) snapshotCfg() (*subsonicConfig, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if !m.enabled {
		return nil, ErrDisabled
	}
	if m.cfg == nil {
		return nil, ErrNotConnected
	}
	cp := *m.cfg
	return &cp, nil
}

func convertSubsonicSong(s subsonicSong) RemoteTrack {
	id := sanitizeLabel(s.ID, 128)
	title := sanitizeLabel(s.Title, 140)
	if title == "" {
		title = "Untitled Track"
	}
	artist := sanitizeLabel(s.Artist, 100)
	if artist == "" {
		artist = "Unknown Artist"
	}
	return RemoteTrack{
		ID:             "subsonic-" + id,
		ExternalID:     id,
		Source:         "subsonic",
		Title:          title,
		Artist:         artist,
		Album:          sanitizeLabel(s.Album, 100),
		Genre:          sanitizeLabel(s.Genre, 48),
		BPM:            s.BPM,
		DurationSec:    s.Duration,
		StreamURL:      fmt.Sprintf("./api/sources/subsonic/stream/%s", url.PathEscape(id)),
		PlayableReason: "stream_subsonic",
	}
}

// SearchTracks queries search3.view (or getRandomSongs.view when query is empty).
func (m *SubsonicManager) SearchTracks(ctx context.Context, query string, limit int) ([]RemoteTrack, error) {
	cfg, err := m.snapshotCfg()
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 60 {
		limit = 30
	}
	qStr := strings.TrimSpace(query)
	var songs []subsonicSong
	if qStr == "" {
		extra := url.Values{"size": {strconv.Itoa(limit)}}
		env, err := m.callJSON(ctx, cfg, "getRandomSongs.view", extra)
		if err != nil {
			return nil, err
		}
		if env.SubsonicResponse.RandomSongs != nil {
			songs = env.SubsonicResponse.RandomSongs.Song
		}
	} else {
		extra := url.Values{
			"query":       {qStr},
			"songCount":   {strconv.Itoa(limit)},
			"artistCount": {"0"},
			"albumCount":  {"0"},
		}
		env, err := m.callJSON(ctx, cfg, "search3.view", extra)
		if err != nil {
			return nil, err
		}
		if env.SubsonicResponse.SearchResult3 != nil {
			songs = env.SubsonicResponse.SearchResult3.Song
		}
	}
	out := make([]RemoteTrack, 0, len(songs))
	for _, s := range songs {
		if isSafeID(s.ID, 128) {
			out = append(out, convertSubsonicSong(s))
		}
	}
	return out, nil
}

// Playlists returns the connected user's OpenSubsonic playlists.
func (m *SubsonicManager) Playlists(ctx context.Context) ([]PlaylistSummary, error) {
	cfg, err := m.snapshotCfg()
	if err != nil {
		return nil, err
	}
	env, err := m.callJSON(ctx, cfg, "getPlaylists.view", nil)
	if err != nil {
		return nil, err
	}
	var raw []subsonicPlaylist
	if env.SubsonicResponse.Playlists != nil {
		raw = env.SubsonicResponse.Playlists.Playlist
	}
	out := make([]PlaylistSummary, 0, len(raw))
	for _, p := range raw {
		if !isSafeID(p.ID, 128) {
			continue
		}
		out = append(out, PlaylistSummary{
			ID:          p.ID,
			Source:      "subsonic",
			Name:        sanitizeLabel(p.Name, 120),
			Creator:     sanitizeLabel(p.Owner, 80),
			TrackCount:  p.SongCount,
			Description: sanitizeLabel(p.Comment, 180),
		})
	}
	return out, nil
}

// PlaylistTracks loads tracks inside an OpenSubsonic playlist.
func (m *SubsonicManager) PlaylistTracks(ctx context.Context, playlistID string) ([]RemoteTrack, error) {
	cfg, err := m.snapshotCfg()
	if err != nil {
		return nil, err
	}
	id := strings.TrimSpace(playlistID)
	if !isSafeID(id, 128) {
		return nil, ErrInvalidInput
	}
	env, err := m.callJSON(ctx, cfg, "getPlaylist.view", url.Values{"id": {id}})
	if err != nil {
		return nil, err
	}
	if env.SubsonicResponse.Playlist == nil {
		return nil, ErrNotFound
	}
	out := make([]RemoteTrack, 0, len(env.SubsonicResponse.Playlist.Entry))
	for _, s := range env.SubsonicResponse.Playlist.Entry {
		if isSafeID(s.ID, 128) {
			out = append(out, convertSubsonicSong(s))
		}
	}
	return out, nil
}

// OpenStream opens a stream.view HTTP response for songID, forwarding Range if present.
func (m *SubsonicManager) OpenStream(ctx context.Context, songID string, rangeHeader string) (*http.Response, error) {
	cfg, err := m.snapshotCfg()
	if err != nil {
		return nil, err
	}
	id := strings.TrimSpace(songID)
	if !isSafeID(id, 128) {
		return nil, ErrInvalidInput
	}
	q := m.buildAuthParams(cfg)
	q.Set("id", id)
	fullURL := fmt.Sprintf("%s/rest/stream.view?%s", cfg.BaseURL, q.Encode())

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fullURL, nil)
	if err != nil {
		return nil, err
	}
	if rangeHeader != "" {
		req.Header.Set("Range", rangeHeader)
	}

	streamClient := *m.httpClient
	streamClient.Timeout = 0
	resp, err := streamClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUpstreamFailed, err)
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent && resp.StatusCode != http.StatusRequestedRangeNotSatisfiable {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("%w: subsonic stream HTTP %d", ErrUpstreamFailed, resp.StatusCode)
	}
	return resp, nil
}
