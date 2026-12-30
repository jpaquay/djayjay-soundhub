package sources

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultAudiusBaseURL = "https://api.audius.co/v1"
	audiusAppName        = "djayjay-soundhub"
	audiusCacheTTL       = 60 * time.Second
	audiusCacheMax       = 64
)

type audiusCacheEntry struct {
	expiresAt time.Time
	tracks    []RemoteTrack
	playlists []PlaylistSummary
}

// AudiusClient queries the public zero-login Audius discovery REST API and proxies audio streams.
type AudiusClient struct {
	enabled    bool
	baseURL    string
	httpClient *http.Client
	now        func() time.Time

	mu    sync.Mutex
	cache map[string]audiusCacheEntry
	order []string
}

// NewAudiusClient builds an AudiusClient protected by public-only SSRF controls.
func NewAudiusClient(enabled bool) *AudiusClient {
	return &AudiusClient{
		enabled:    enabled,
		baseURL:    defaultAudiusBaseURL,
		httpClient: newSSRFProtectedClient(false, true, 12*time.Second),
		now:        time.Now,
		cache:      make(map[string]audiusCacheEntry),
	}
}

func (c *AudiusClient) Enabled() bool {
	return c != nil && c.enabled
}

type audiusUser struct {
	Name   string `json:"name"`
	Handle string `json:"handle"`
}

type audiusTrackRaw struct {
	ID       string     `json:"id"`
	Title    string     `json:"title"`
	Genre    string     `json:"genre"`
	Duration float64    `json:"duration"`
	BPM      float64    `json:"bpm"`
	Key      string     `json:"musical_key"`
	User     audiusUser `json:"user"`
}

type audiusPlaylistRaw struct {
	ID           string           `json:"id"`
	PlaylistName string           `json:"playlist_name"`
	Description  string           `json:"description"`
	TrackCount   int              `json:"track_count"`
	User         audiusUser       `json:"user"`
	Tracks       []audiusTrackRaw `json:"tracks"`
}

func (c *AudiusClient) convertTrack(raw audiusTrackRaw) RemoteTrack {
	artist := strings.TrimSpace(raw.User.Name)
	if artist == "" {
		artist = strings.TrimSpace(raw.User.Handle)
	}
	if artist == "" {
		artist = "Audius Artist"
	}
	title := sanitizeLabel(raw.Title, 140)
	if title == "" {
		title = "Untitled Track"
	}
	id := sanitizeLabel(raw.ID, 32)
	return RemoteTrack{
		ID:             "audius-" + id,
		ExternalID:     id,
		Source:         "audius",
		Title:          title,
		Artist:         sanitizeLabel(artist, 100),
		Genre:          sanitizeLabel(raw.Genre, 48),
		BPM:            raw.BPM,
		DurationSec:    raw.Duration,
		StreamURL:      fmt.Sprintf("./api/sources/audius/stream/%s", url.PathEscape(id)),
		PlayableReason: "stream_audius",
	}
}

func (c *AudiusClient) getJSON(ctx context.Context, pathAndQuery string, dst any) error {
	if !c.Enabled() {
		return ErrDisabled
	}
	sep := "?"
	if strings.Contains(pathAndQuery, "?") {
		sep = "&"
	}
	fullURL := strings.TrimRight(c.baseURL, "/") + pathAndQuery + sep + "app_name=" + url.QueryEscape(audiusAppName)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fullURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "DJayJay-SoundHub/2.0")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUpstreamFailed, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%w: audius status %d", ErrUpstreamFailed, resp.StatusCode)
	}
	dec := json.NewDecoder(io.LimitReader(resp.Body, maxMetadataBodyBytes))
	return dec.Decode(dst)
}

func (c *AudiusClient) getCached(key string) (audiusCacheEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.cache[key]
	if !ok || c.now().After(e.expiresAt) {
		delete(c.cache, key)
		return audiusCacheEntry{}, false
	}
	return e, true
}

func (c *AudiusClient) putCached(key string, entry audiusCacheEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry.expiresAt = c.now().Add(audiusCacheTTL)
	if len(c.order) >= audiusCacheMax {
		oldest := c.order[0]
		c.order = c.order[1:]
		delete(c.cache, oldest)
	}
	c.cache[key] = entry
	c.order = append(c.order, key)
}

// TrendingTracks returns trending playable Audius tracks.
func (c *AudiusClient) TrendingTracks(ctx context.Context, genre string, limit int) ([]RemoteTrack, error) {
	if !c.Enabled() {
		return nil, ErrDisabled
	}
	if limit <= 0 || limit > 40 {
		limit = 20
	}
	genreClean := strings.TrimSpace(genre)
	cacheKey := "trending:" + genreClean + ":" + strconv.Itoa(limit)
	if cached, ok := c.getCached(cacheKey); ok {
		return cached.tracks, nil
	}

	q := "/tracks/trending?limit=" + strconv.Itoa(limit)
	if genreClean != "" {
		q += "&genre=" + url.QueryEscape(genreClean)
	}
	var payload struct {
		Data []audiusTrackRaw `json:"data"`
	}
	if err := c.getJSON(ctx, q, &payload); err != nil {
		return nil, err
	}

	tracks := make([]RemoteTrack, 0, len(payload.Data))
	for _, raw := range payload.Data {
		if !isSafeID(raw.ID, 32) {
			continue
		}
		tracks = append(tracks, c.convertTrack(raw))
	}
	c.putCached(cacheKey, audiusCacheEntry{tracks: tracks})
	return tracks, nil
}

// SearchTracks searches Audius tracks by query.
func (c *AudiusClient) SearchTracks(ctx context.Context, query string, limit int) ([]RemoteTrack, error) {
	if !c.Enabled() {
		return nil, ErrDisabled
	}
	qStr := strings.TrimSpace(query)
	if qStr == "" {
		return c.TrendingTracks(ctx, "", limit)
	}
	if limit <= 0 || limit > 40 {
		limit = 24
	}
	cacheKey := "search:" + strings.ToLower(qStr) + ":" + strconv.Itoa(limit)
	if cached, ok := c.getCached(cacheKey); ok {
		return cached.tracks, nil
	}

	var payload struct {
		Data []audiusTrackRaw `json:"data"`
	}
	path := fmt.Sprintf("/tracks/search?query=%s&limit=%d", url.QueryEscape(qStr), limit)
	if err := c.getJSON(ctx, path, &payload); err != nil {
		return nil, err
	}

	tracks := make([]RemoteTrack, 0, len(payload.Data))
	for _, raw := range payload.Data {
		if !isSafeID(raw.ID, 32) {
			continue
		}
		tracks = append(tracks, c.convertTrack(raw))
	}
	c.putCached(cacheKey, audiusCacheEntry{tracks: tracks})
	return tracks, nil
}

// TrendingPlaylists returns curated/trending Audius playlists.
func (c *AudiusClient) TrendingPlaylists(ctx context.Context, limit int) ([]PlaylistSummary, error) {
	if !c.Enabled() {
		return nil, ErrDisabled
	}
	if limit <= 0 || limit > 20 {
		limit = 10
	}
	cacheKey := "playlists:trending:" + strconv.Itoa(limit)
	if cached, ok := c.getCached(cacheKey); ok {
		return cached.playlists, nil
	}

	var payload struct {
		Data []audiusPlaylistRaw `json:"data"`
	}
	if err := c.getJSON(ctx, "/playlists/trending?limit="+strconv.Itoa(limit), &payload); err != nil {
		return nil, err
	}

	out := make([]PlaylistSummary, 0, len(payload.Data))
	for _, pl := range payload.Data {
		if !isSafeID(pl.ID, 32) {
			continue
		}
		cnt := pl.TrackCount
		if cnt == 0 && len(pl.Tracks) > 0 {
			cnt = len(pl.Tracks)
		}
		creator := pl.User.Name
		if creator == "" {
			creator = pl.User.Handle
		}
		out = append(out, PlaylistSummary{
			ID:          pl.ID,
			Source:      "audius",
			Name:        sanitizeLabel(pl.PlaylistName, 120),
			Creator:     sanitizeLabel(creator, 80),
			TrackCount:  cnt,
			Description: sanitizeLabel(pl.Description, 180),
		})
	}
	c.putCached(cacheKey, audiusCacheEntry{playlists: out})
	return out, nil
}

// PlaylistTracks loads the playable tracks inside an Audius playlist.
func (c *AudiusClient) PlaylistTracks(ctx context.Context, playlistID string) ([]RemoteTrack, error) {
	if !c.Enabled() {
		return nil, ErrDisabled
	}
	id := strings.TrimSpace(playlistID)
	if !isSafeID(id, 32) {
		return nil, ErrInvalidInput
	}
	cacheKey := "pl:" + id
	if cached, ok := c.getCached(cacheKey); ok {
		return cached.tracks, nil
	}

	var payload struct {
		Data []audiusPlaylistRaw `json:"data"`
	}
	if err := c.getJSON(ctx, "/playlists/"+url.PathEscape(id)+"/tracks", &payload); err != nil {
		// Some discovery nodes return {data: [tracks]} directly.
		var alt struct {
			Data []audiusTrackRaw `json:"data"`
		}
		if err2 := c.getJSON(ctx, "/playlists/"+url.PathEscape(id)+"/tracks", &alt); err2 != nil {
			return nil, err
		}
		tracks := make([]RemoteTrack, 0, len(alt.Data))
		for _, raw := range alt.Data {
			if isSafeID(raw.ID, 32) {
				tracks = append(tracks, c.convertTrack(raw))
			}
		}
		c.putCached(cacheKey, audiusCacheEntry{tracks: tracks})
		return tracks, nil
	}

	var rawTracks []audiusTrackRaw
	if len(payload.Data) > 0 && len(payload.Data[0].Tracks) > 0 {
		rawTracks = payload.Data[0].Tracks
	} else {
		var alt struct {
			Data []audiusTrackRaw `json:"data"`
		}
		if err := c.getJSON(ctx, "/playlists/"+url.PathEscape(id)+"/tracks", &alt); err == nil {
			rawTracks = alt.Data
		}
	}

	tracks := make([]RemoteTrack, 0, len(rawTracks))
	for _, raw := range rawTracks {
		if isSafeID(raw.ID, 32) {
			tracks = append(tracks, c.convertTrack(raw))
		}
	}
	c.putCached(cacheKey, audiusCacheEntry{tracks: tracks})
	return tracks, nil
}

// OpenStream opens a streaming HTTP response from Audius for trackID, forwarding Range if present.
func (c *AudiusClient) OpenStream(ctx context.Context, trackID string, rangeHeader string) (*http.Response, error) {
	if !c.Enabled() {
		return nil, ErrDisabled
	}
	id := strings.TrimSpace(trackID)
	if !isSafeID(id, 32) {
		return nil, ErrInvalidInput
	}
	streamURL := fmt.Sprintf("%s/tracks/%s/stream?app_name=%s", strings.TrimRight(c.baseURL, "/"), url.PathEscape(id), url.QueryEscape(audiusAppName))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, streamURL, nil)
	if err != nil {
		return nil, err
	}
	if rangeHeader != "" {
		req.Header.Set("Range", rangeHeader)
	}
	req.Header.Set("User-Agent", "DJayJay-SoundHub/2.0")

	streamClient := *c.httpClient
	streamClient.Timeout = 0 // streaming responses can last minutes
	resp, err := streamClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUpstreamFailed, err)
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent && resp.StatusCode != http.StatusRequestedRangeNotSatisfiable {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("%w: audius stream status %d", ErrUpstreamFailed, resp.StatusCode)
	}
	return resp, nil
}
