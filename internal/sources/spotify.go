package sources

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/jpaquay/djayjay-soundhub/internal/catalog"
)

const (
	defaultSpotifyBaseURL = "https://open.spotify.com"
	defaultITunesBaseURL  = "https://itunes.apple.com"
	maxSpotifyResolveRows = 30
)

var (
	reSpotifyURL   = regexp.MustCompile(`(?:https?://open\.spotify\.com/(?:intl-[a-z]{2}/)?|spotify:)(playlist|track|album)[/:]([A-Za-z0-9]{22})`)
	reNextDataHTML = regexp.MustCompile(`(?s)<script[^>]*id="__NEXT_DATA__"[^>]*>(.*?)</script>`)
)

// SpotifyResolveResult reports parsed playlist/track metadata and matched playable sources.
type SpotifyResolveResult struct {
	OK           bool          `json:"ok"`
	Kind         string        `json:"kind"`
	SpotifyID    string        `json:"spotify_id"`
	PlaylistName string        `json:"playlist_name"`
	Total        int           `json:"total"`
	MatchedFull  int           `json:"matched_full"`
	MatchedPrev  int           `json:"matched_preview"`
	Unmatched    int           `json:"unmatched"`
	Note         string        `json:"note"`
	Tracks       []RemoteTrack `json:"tracks"`
}

type spotifyParsedItem struct {
	URI      string
	Title    string
	Artist   string
	Duration float64
}

// SpotifyMatcher extracts public Spotify playlist/track metadata and matches each item against
// Local Library -> OpenSubsonic -> Audius -> iTunes 30s Preview (via opaque PreviewRegistry tokens).
type SpotifyMatcher struct {
	spotifyBase   string
	itunesBase    string
	allowTestHTTP bool
	httpClient    *http.Client
	catalog       *catalog.Store
	subsonic      *SubsonicManager
	audius        *AudiusClient
	previews      *StreamTokenRegistry
}

// NewSpotifyMatcher creates a SpotifyMatcher wired to local & streaming backends.
func NewSpotifyMatcher(store *catalog.Store, sub *SubsonicManager, aud *AudiusClient) *SpotifyMatcher {
	return &SpotifyMatcher{
		spotifyBase: defaultSpotifyBaseURL,
		itunesBase:  defaultITunesBaseURL,
		httpClient:  newSSRFProtectedClient(false, true, 10*time.Second),
		catalog:     store,
		subsonic:    sub,
		audius:      aud,
		previews:    NewStreamTokenRegistry("pv_"),
	}
}

// ParseSpotifyTarget extracts kind (playlist|track|album) and 22-char ID from a Spotify URL or URI.
func ParseSpotifyTarget(raw string) (kind string, id string, ok bool) {
	m := reSpotifyURL.FindStringSubmatch(strings.TrimSpace(raw))
	if len(m) != 3 {
		return "", "", false
	}
	return strings.ToLower(m[1]), m[2], true
}

func (s *SpotifyMatcher) fetchEmbed(ctx context.Context, kind, id string) (playlistName string, items []spotifyParsedItem, err error) {
	embedURL := fmt.Sprintf("%s/embed/%s/%s", strings.TrimRight(s.spotifyBase, "/"), url.PathEscape(kind), url.PathEscape(id))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, embedURL, nil)
	if err != nil {
		return "", nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; DJayJay-SoundHub/2.0)")
	req.Header.Set("Accept", "text/html,application/json")

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return "", nil, fmt.Errorf("%w: %v", ErrUpstreamFailed, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", nil, fmt.Errorf("%w: spotify embed HTTP %d", ErrUpstreamFailed, resp.StatusCode)
	}
	bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return "", nil, err
	}

	m := reNextDataHTML.FindSubmatch(bodyBytes)
	if len(m) == 2 {
		name, parsed := parseSpotifyNextData(m[1])
		if len(parsed) > 0 {
			return name, parsed, nil
		}
	}

	// Single-track oEmbed fallback when embed HTML lacks __NEXT_DATA__
	if kind == "track" {
		oembedURL := fmt.Sprintf("%s/oembed?url=%s", strings.TrimRight(s.spotifyBase, "/"), url.QueryEscape("https://open.spotify.com/track/"+id))
		oReq, oErr := http.NewRequestWithContext(ctx, http.MethodGet, oembedURL, nil)
		if oErr == nil {
			if oResp, err2 := s.httpClient.Do(oReq); err2 == nil {
				defer oResp.Body.Close()
				if oResp.StatusCode == http.StatusOK {
					var oe struct {
						Title string `json:"title"`
					}
					if json.NewDecoder(io.LimitReader(oResp.Body, 256*1024)).Decode(&oe) == nil && strings.TrimSpace(oe.Title) != "" {
						return oe.Title, []spotifyParsedItem{{
							URI:   "spotify:track:" + id,
							Title: sanitizeLabel(oe.Title, 140),
						}}, nil
					}
				}
			}
		}
	}

	return "", nil, fmt.Errorf("%w: could not extract tracks from public Spotify link", ErrUpstreamFailed)
}

func parseSpotifyNextData(rawJSON []byte) (string, []spotifyParsedItem) {
	var root struct {
		Props struct {
			PageProps struct {
				State struct {
					Data struct {
						Entity struct {
							Name     string `json:"name"`
							Title    string `json:"title"`
							Subtitle string `json:"subtitle"`
							Duration int64  `json:"duration"`
							URI      string `json:"uri"`
							Artists  []struct {
								Name string `json:"name"`
							} `json:"artists"`
							TrackList []struct {
								Title    string `json:"title"`
								Subtitle string `json:"subtitle"`
								URI      string `json:"uri"`
								Duration int64  `json:"duration"`
							} `json:"trackList"`
						} `json:"entity"`
					} `json:"data"`
				} `json:"state"`
			} `json:"pageProps"`
		} `json:"props"`
	}
	if err := json.Unmarshal(rawJSON, &root); err != nil {
		return "", nil
	}
	ent := root.Props.PageProps.State.Data.Entity
	plName := sanitizeLabel(ent.Name, 120)
	if plName == "" {
		plName = sanitizeLabel(ent.Title, 120)
	}

	var items []spotifyParsedItem
	if len(ent.TrackList) > 0 {
		for _, tr := range ent.TrackList {
			title := sanitizeLabel(tr.Title, 140)
			if title == "" {
				continue
			}
			artist := sanitizeLabel(tr.Subtitle, 100)
			items = append(items, spotifyParsedItem{
				URI:      sanitizeLabel(tr.URI, 80),
				Title:    title,
				Artist:   artist,
				Duration: float64(tr.Duration) / 1000.0,
			})
			if len(items) >= maxSpotifyResolveRows {
				break
			}
		}
		return plName, items
	}

	title := sanitizeLabel(ent.Title, 140)
	if title == "" {
		title = sanitizeLabel(ent.Name, 140)
	}
	if title != "" {
		artist := sanitizeLabel(ent.Subtitle, 100)
		if artist == "" && len(ent.Artists) > 0 {
			var names []string
			for _, a := range ent.Artists {
				if n := sanitizeLabel(a.Name, 60); n != "" {
					names = append(names, n)
				}
			}
			artist = strings.Join(names, ", ")
		}
		items = append(items, spotifyParsedItem{
			URI:      sanitizeLabel(ent.URI, 80),
			Title:    title,
			Artist:   artist,
			Duration: float64(ent.Duration) / 1000.0,
		})
	}
	return plName, items
}

// Resolve inspects a public Spotify URL/URI and resolves tracks across Local Library -> OpenSubsonic -> Audius -> iTunes 30s Preview.
func (s *SpotifyMatcher) Resolve(ctx context.Context, rawURL string) (*SpotifyResolveResult, error) {
	kind, id, ok := ParseSpotifyTarget(rawURL)
	if !ok {
		return nil, fmt.Errorf("%w: paste a valid Spotify playlist, album, or track link", ErrInvalidInput)
	}
	plName, items, err := s.fetchEmbed(ctx, kind, id)
	if err != nil {
		return nil, err
	}
	if plName == "" {
		plName = "Spotify " + strings.ToUpper(kind[:1]) + kind[1:]
	}

	resolved := make([]RemoteTrack, len(items))
	jobs := make(chan int, len(items))
	for i := range items {
		jobs <- i
	}
	close(jobs)

	workers := 4
	if len(items) < workers {
		workers = len(items)
	}
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobs {
				resolved[idx] = s.matchOne(ctx, idx, items[idx])
			}
		}()
	}
	wg.Wait()

	var fullCount, prevCount, unCount int
	for _, t := range resolved {
		switch t.PlayableReason {
		case "unmatched":
			unCount++
		case "preview_30s":
			prevCount++
		default:
			fullCount++
		}
	}

	return &SpotifyResolveResult{
		OK:           true,
		Kind:         kind,
		SpotifyID:    id,
		PlaylistName: plName,
		Total:        len(resolved),
		MatchedFull:  fullCount,
		MatchedPrev:  prevCount,
		Unmatched:    unCount,
		Note:         "Spotify DRM blocks dual-deck Web Audio mixing, so links auto-match against your Library, Media Server, Audius, or 30s previews.",
		Tracks:       resolved,
	}, nil
}

func normalizeMatchTokens(s string) []string {
	s = strings.ToLower(s)
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteByte(' ')
		}
	}
	return strings.Fields(b.String())
}

func titlesLooselyMatch(wantTitle, wantArtist, gotTitle, gotArtist string) bool {
	wt := normalizeMatchTokens(wantTitle)
	gt := strings.Join(normalizeMatchTokens(gotTitle), " ")
	if len(wt) == 0 || gt == "" {
		return false
	}
	hits := 0
	for _, tok := range wt {
		if len(tok) <= 1 {
			continue
		}
		if strings.Contains(gt, tok) {
			hits++
		}
	}
	if hits == 0 {
		return false
	}
	if wantArtist != "" && gotArtist != "" {
		wa := normalizeMatchTokens(wantArtist)
		ga := strings.Join(normalizeMatchTokens(gotArtist), " ")
		for _, tok := range wa {
			if len(tok) > 2 && strings.Contains(ga, tok) {
				return true
			}
		}
	}
	// Require strong title token overlap if artist could not be cross-verified
	return hits*2 >= len(wt)
}

func (s *SpotifyMatcher) matchOne(ctx context.Context, idx int, item spotifyParsedItem) RemoteTrack {
	base := RemoteTrack{
		ID:          fmt.Sprintf("sp-%d", idx),
		Title:       item.Title,
		Artist:      item.Artist,
		DurationSec: item.Duration,
		SpotifyURI:  item.URI,
	}

	query := strings.TrimSpace(item.Artist + " " + item.Title)
	if query == "" {
		query = item.Title
	}

	// 1. Local server catalog
	if s.catalog != nil {
		if res, err := s.catalog.Search(ctx, catalog.SearchOpts{Query: item.Title, Limit: 8}); err == nil {
			for _, tr := range res.Tracks {
				if tr.PlayableReason == "drm_m4p" || tr.PlayableReason == "unsupported" {
					continue
				}
				if titlesLooselyMatch(item.Title, item.Artist, tr.Title, tr.Artist) {
					out := base
					out.ID = fmt.Sprintf("%d", tr.ID)
					out.Source = "library"
					out.MatchSource = "library"
					out.BPM = tr.BPM
					out.KeyCamelot = tr.KeyCamelot
					out.DurationSec = float64(tr.DurationMs) / 1000.0
					out.StreamURL = fmt.Sprintf("./api/audio/%d", tr.ID)
					out.PlayableReason = tr.PlayableReason
					if out.PlayableReason == "" {
						out.PlayableReason = "native"
					}
					return out
				}
			}
		}
	}

	// 2. Connected OpenSubsonic / Navidrome
	if s.subsonic != nil && s.subsonic.Connected() {
		if hits, err := s.subsonic.SearchTracks(ctx, item.Title, 6); err == nil {
			for _, tr := range hits {
				if titlesLooselyMatch(item.Title, item.Artist, tr.Title, tr.Artist) {
					tr.SpotifyURI = item.URI
					tr.MatchSource = "subsonic"
					return tr
				}
			}
		}
	}

	// 3. Audius
	if s.audius != nil && s.audius.Enabled() {
		if hits, err := s.audius.SearchTracks(ctx, query, 5); err == nil {
			for _, tr := range hits {
				if titlesLooselyMatch(item.Title, item.Artist, tr.Title, tr.Artist) {
					tr.SpotifyURI = item.URI
					tr.MatchSource = "audius"
					return tr
				}
			}
		}
	}

	// 4. iTunes 30s preview fallback
	if prev := s.lookupITunesPreview(ctx, query, item); prev != nil {
		return *prev
	}

	base.Source = "spotify_unmatched"
	base.MatchSource = "none"
	base.PlayableReason = "unmatched"
	return base
}

func isAllowedPreviewHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	return h == "itunes.apple.com" ||
		strings.HasSuffix(h, ".itunes.apple.com") ||
		h == "mzstatic.com" ||
		strings.HasSuffix(h, ".mzstatic.com")
}

func (s *SpotifyMatcher) lookupITunesPreview(ctx context.Context, query string, item spotifyParsedItem) *RemoteTrack {
	searchURL := fmt.Sprintf("%s/search?term=%s&entity=song&limit=4", strings.TrimRight(s.itunesBase, "/"), url.QueryEscape(query))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, searchURL, nil)
	if err != nil {
		return nil
	}
	resp, err := s.httpClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		if resp != nil {
			_ = resp.Body.Close()
		}
		return nil
	}
	defer resp.Body.Close()

	var payload struct {
		Results []struct {
			TrackName   string `json:"trackName"`
			ArtistName  string `json:"artistName"`
			PreviewURL  string `json:"previewUrl"`
			TrackTimeMs int    `json:"trackTimeMillis"`
		} `json:"results"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 512*1024)).Decode(&payload); err != nil {
		return nil
	}

	for _, r := range payload.Results {
		if r.PreviewURL == "" {
			continue
		}
		var u *url.URL
		var uerr error
		if s.allowTestHTTP {
			u, uerr = url.Parse(strings.TrimSpace(r.PreviewURL))
		} else {
			u, uerr = validatePublicHTTPSURL(r.PreviewURL)
		}
		if uerr != nil || u.Hostname() == "" {
			continue
		}
		// In production enforce Apple CDN allowlist; in unit tests itunesBase may be overridden.
		if s.itunesBase == defaultITunesBaseURL && !isAllowedPreviewHost(u.Hostname()) {
			continue
		}
		if !titlesLooselyMatch(item.Title, item.Artist, r.TrackName, r.ArtistName) {
			continue
		}
		tok := s.previews.Put(u.String(), item.URI)
		return &RemoteTrack{
			ID:             tok,
			ExternalID:     tok,
			Source:         "preview",
			MatchSource:    "preview",
			Title:          item.Title,
			Artist:         item.Artist,
			DurationSec:    30,
			StreamURL:      "./api/sources/preview/stream/" + url.PathEscape(tok),
			PlayableReason: "preview_30s",
			SpotifyURI:     item.URI,
		}
	}
	return nil
}

// OpenPreviewStream streams a registered 30-second preview token without accepting raw client URLs.
func (s *SpotifyMatcher) OpenPreviewStream(ctx context.Context, token string, rangeHeader string) (*http.Response, error) {
	tok := strings.TrimSpace(token)
	if !strings.HasPrefix(tok, "pv_") || !isSafeID(tok, 64) {
		return nil, ErrInvalidInput
	}
	entry, ok := s.previews.Get(tok)
	if !ok {
		return nil, ErrNotFound
	}
	var u *url.URL
	var err error
	if s.allowTestHTTP {
		u, err = url.Parse(entry.TargetURL)
	} else {
		u, err = validatePublicHTTPSURL(entry.TargetURL)
	}
	if err != nil {
		return nil, err
	}
	if s.itunesBase == defaultITunesBaseURL && !isAllowedPreviewHost(u.Hostname()) {
		return nil, ErrInvalidInput
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	if rangeHeader != "" {
		req.Header.Set("Range", rangeHeader)
	}
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUpstreamFailed, err)
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent && resp.StatusCode != http.StatusRequestedRangeNotSatisfiable {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("%w: preview status %d", ErrUpstreamFailed, resp.StatusCode)
	}
	return resp, nil
}
