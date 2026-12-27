package sources

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jpaquay/djayjay-soundhub/internal/catalog"
	"github.com/jpaquay/djayjay-soundhub/internal/security"
)

func TestAudiusClientTrendingSearchAndValidation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/tracks/trending":
			_, _ = w.Write([]byte(`{"data":[{"id":"tr101","title":"Night Drive","genre":"House","duration":210,"bpm":124,"user":{"name":"DJ Nova"}}]}`))
		case "/tracks/search":
			_, _ = w.Write([]byte(`{"data":[{"id":"tr202","title":"Solar Flare","genre":"Techno","duration":185,"bpm":128,"user":{"handle":"solar"}}]}`))
		case "/playlists/trending":
			_, _ = w.Write([]byte(`{"data":[{"id":"pl1","playlist_name":"Weekend Club","track_count":12,"user":{"name":"Curator"}}]}`))
		case "/playlists/pl1/tracks":
			_, _ = w.Write([]byte(`{"data":[{"tracks":[{"id":"tr303","title":"Club Anthem","duration":200,"user":{"name":"Anthem"}}]}]}`))
		case "/tracks/tr101/stream":
			w.Header().Set("Content-Type", "audio/mpeg")
			_, _ = w.Write([]byte("ID3-TEST-AUDIO"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	aud := NewAudiusClient(true)
	aud.baseURL = srv.URL
	aud.httpClient = srv.Client()

	ctx := context.Background()
	trending, err := aud.TrendingTracks(ctx, "", 10)
	if err != nil || len(trending) != 1 || trending[0].Title != "Night Drive" || trending[0].StreamURL != "./api/sources/audius/stream/tr101" {
		t.Fatalf("TrendingTracks = %+v err=%v", trending, err)
	}

	searched, err := aud.SearchTracks(ctx, "Solar", 10)
	if err != nil || len(searched) != 1 || searched[0].Artist != "solar" {
		t.Fatalf("SearchTracks = %+v err=%v", searched, err)
	}

	pls, err := aud.TrendingPlaylists(ctx, 5)
	if err != nil || len(pls) != 1 || pls[0].Name != "Weekend Club" {
		t.Fatalf("TrendingPlaylists = %+v err=%v", pls, err)
	}

	plTracks, err := aud.PlaylistTracks(ctx, "pl1")
	if err != nil || len(plTracks) != 1 || plTracks[0].ExternalID != "tr303" {
		t.Fatalf("PlaylistTracks = %+v err=%v", plTracks, err)
	}

	if _, err := aud.OpenStream(ctx, "../bad", ""); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("expected ErrInvalidInput for traversal track ID, got %v", err)
	}

	resp, err := aud.OpenStream(ctx, "tr101", "bytes=0-3")
	if err != nil {
		t.Fatalf("OpenStream = %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "ID3-TEST-AUDIO" {
		t.Fatalf("unexpected stream body %q", string(body))
	}
}

func TestSubsonicManagerConnectSearchAndSecretRedaction(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("u") != "djuser" || q.Get("t") == "" || q.Get("s") == "" {
			http.Error(w, "missing auth", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/rest/ping.view":
			_, _ = w.Write([]byte(`{"subsonic-response":{"status":"ok","version":"1.16.1","type":"navidrome","serverVersion":"0.54.0"}}`))
		case "/rest/search3.view":
			_, _ = w.Write([]byte(`{"subsonic-response":{"status":"ok","searchResult3":{"song":[{"id":"s1","title":"Midnight City","artist":"M83","duration":243,"bpm":105}]}}}`))
		case "/rest/getPlaylists.view":
			_, _ = w.Write([]byte(`{"subsonic-response":{"status":"ok","playlists":{"playlist":[{"id":"p1","name":"Home Crate","owner":"djuser","songCount":2}]}}}`))
		case "/rest/getPlaylist.view":
			_, _ = w.Write([]byte(`{"subsonic-response":{"status":"ok","playlist":{"id":"p1","name":"Home Crate","entry":[{"id":"s1","title":"Midnight City","artist":"M83","duration":243}]}}}`))
		case "/rest/stream.view":
			w.Header().Set("Content-Type", "audio/flac")
			_, _ = w.Write([]byte("fLaC-TEST"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// Cloud mode must reject non-HTTPS and private LAN targets
	cloudSub := NewSubsonicManager(false, "", "", "")
	if _, err := cloudSub.Connect(context.Background(), "http://10.10.10.5:4533", "djuser", "super-secret-pass"); err == nil {
		t.Fatal("expected cloud mode to reject http private LAN server")
	}

	sub := NewSubsonicManager(true, "", "", "")
	sub.allowTestLoopback = true
	sub.httpClient = srv.Client()

	ctx := context.Background()
	st, err := sub.Connect(ctx, srv.URL, "djuser", "super-secret-pass")
	if err != nil || !st.Connected || st.Type != "navidrome" {
		t.Fatalf("Connect = %+v err=%v", st, err)
	}
	rawJSON, _ := json.Marshal(st)
	if strings.Contains(string(rawJSON), "super-secret-pass") {
		t.Fatalf("SubsonicStatus leaked password: %s", rawJSON)
	}

	tracks, err := sub.SearchTracks(ctx, "Midnight", 10)
	if err != nil || len(tracks) != 1 || tracks[0].StreamURL != "./api/sources/subsonic/stream/s1" {
		t.Fatalf("SearchTracks = %+v err=%v", tracks, err)
	}

	pls, err := sub.Playlists(ctx)
	if err != nil || len(pls) != 1 || pls[0].Name != "Home Crate" {
		t.Fatalf("Playlists = %+v err=%v", pls, err)
	}
	plTracks, err := sub.PlaylistTracks(ctx, "p1")
	if err != nil || len(plTracks) != 1 {
		t.Fatalf("PlaylistTracks = %+v err=%v", plTracks, err)
	}

	resp, err := sub.OpenStream(ctx, "s1", "")
	if err != nil {
		t.Fatalf("OpenStream = %v", err)
	}
	defer resp.Body.Close()
	buf, _ := io.ReadAll(resp.Body)
	if string(buf) != "fLaC-TEST" {
		t.Fatalf("unexpected subsonic stream %q", string(buf))
	}

	stDisc := sub.Disconnect()
	if stDisc.Connected {
		t.Fatal("expected disconnected status")
	}
}

func TestSpotifyMatcherPriorityAndPreviewSSRF(t *testing.T) {
	cat, err := catalog.Open(filepath.Join(t.TempDir(), "cat.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer cat.Close()

	if _, err := cat.UpsertTrack(context.Background(), catalog.Track{
		Path:           "local/sunrise.mp3",
		Source:         "local",
		Title:          "Local Sunrise",
		Artist:         "House Hero",
		DurationMs:     200000,
		BPM:            124,
		KeyCamelot:     "8A",
		Format:         "mp3",
		PlayableReason: "native",
	}); err != nil {
		t.Fatal(err)
	}

	var previewSrv *httptest.Server
	previewSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/embed/playlist/37i9dQZF1DXcBWIGoYBM5M":
			_, _ = w.Write([]byte(`<html><script id="__NEXT_DATA__" type="application/json">{"props":{"pageProps":{"state":{"data":{"entity":{"name":"Party Picks","trackList":[
				{"title":"Local Sunrise","subtitle":"House Hero","uri":"spotify:track:1111111111111111111111","duration":200000},
				{"title":"Audius Groove","subtitle":"Indy DJ","uri":"spotify:track:2222222222222222222222","duration":190000},
				{"title":"Radio Hit","subtitle":"Pop Star","uri":"spotify:track:3333333333333333333333","duration":180000},
				{"title":"Totally Obscure Unreleased Dub","subtitle":"Nobody","uri":"spotify:track:4444444444444444444444","duration":150000}
			]}}}}}}</script></html>`))
		case "/tracks/search":
			if strings.Contains(strings.ToLower(r.URL.Query().Get("query")), "audius groove") {
				_, _ = w.Write([]byte(`{"data":[{"id":"aud99","title":"Audius Groove","duration":190,"bpm":125,"user":{"name":"Indy DJ"}}]}`))
			} else {
				_, _ = w.Write([]byte(`{"data":[]}`))
			}
		case "/search":
			if strings.Contains(strings.ToLower(r.URL.Query().Get("term")), "radio hit") {
				_, _ = w.Write([]byte(`{"results":[{"trackName":"Radio Hit","artistName":"Pop Star","previewUrl":"` + previewSrv.URL + `/preview.m4a"}]}`))
			} else {
				_, _ = w.Write([]byte(`{"results":[]}`))
			}
		case "/preview.m4a":
			w.Header().Set("Content-Type", "audio/mp4")
			_, _ = w.Write([]byte("PREVIEW-30S"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer previewSrv.Close()

	aud := NewAudiusClient(true)
	aud.baseURL = previewSrv.URL
	aud.httpClient = previewSrv.Client()

	sp := NewSpotifyMatcher(cat, nil, aud)
	sp.spotifyBase = previewSrv.URL
	sp.itunesBase = previewSrv.URL
	sp.allowTestHTTP = true
	sp.httpClient = previewSrv.Client()

	res, err := sp.Resolve(context.Background(), "https://open.spotify.com/playlist/37i9dQZF1DXcBWIGoYBM5M?si=abc")
	if err != nil {
		t.Fatalf("Resolve = %v", err)
	}
	if res.PlaylistName != "Party Picks" || res.Total != 4 || res.MatchedFull != 2 || res.MatchedPrev != 1 || res.Unmatched != 1 {
		t.Fatalf("unexpected resolve summary: %+v", res)
	}
	if res.Tracks[0].MatchSource != "library" || res.Tracks[1].MatchSource != "audius" || res.Tracks[2].PlayableReason != "preview_30s" || res.Tracks[3].PlayableReason != "unmatched" {
		t.Fatalf("unexpected match breakdown: %+v", res.Tracks)
	}

	tok := res.Tracks[2].ExternalID
	pResp, err := sp.OpenPreviewStream(context.Background(), tok, "")
	if err != nil {
		t.Fatalf("OpenPreviewStream = %v", err)
	}
	defer pResp.Body.Close()
	pBytes, _ := io.ReadAll(pResp.Body)
	if string(pBytes) != "PREVIEW-30S" {
		t.Fatalf("unexpected preview stream %q", string(pBytes))
	}

	if _, err := sp.OpenPreviewStream(context.Background(), "http://169.254.169.254/latest", ""); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("expected raw URL preview token to be rejected, got %v", err)
	}
}

func TestDiscoveryCloudFailClosedAndDLNABrowse(t *testing.T) {
	cloudDisc := NewLANDiscovery(false, nil, nil)
	if _, err := cloudDisc.Discover(context.Background()); !errors.Is(err, ErrDisabled) {
		t.Fatalf("expected cloud discovery to fail closed with ErrDisabled, got %v", err)
	}

	var dlnaSrv *httptest.Server
	dlnaSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ctl" {
			w.Header().Set("Content-Type", "text/xml")
			_, _ = w.Write([]byte(`<?xml version="1.0"?>
<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/">
  <s:Body>
    <u:BrowseResponse xmlns:u="urn:schemas-upnp-org:service:ContentDirectory:1">
      <Result>&lt;DIDL-Lite xmlns="urn:schemas-upnp-org:metadata-1-0/DIDL-Lite/" xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:upnp="urn:schemas-upnp-org:metadata-1-0/upnp/"&gt;
        &lt;container id="music1" childCount="4"&gt;&lt;dc:title&gt;House Vinyl&lt;/dc:title&gt;&lt;/container&gt;
        &lt;item id="item1"&gt;&lt;dc:title&gt;Lan Anthem&lt;/dc:title&gt;&lt;upnp:artist&gt;Booth DJ&lt;/upnp:artist&gt;&lt;res protocolInfo="http-get:*:audio/mpeg:*"&gt;` + dlnaSrv.URL + `/track1.mp3&lt;/res&gt;&lt;/item&gt;
      &lt;/DIDL-Lite&gt;</Result>
    </u:BrowseResponse>
  </s:Body>
</s:Envelope>`))
			return
		}
		if r.URL.Path == "/track1.mp3" {
			w.Header().Set("Content-Type", "audio/mpeg")
			_, _ = w.Write([]byte("DLNA-AUDIO"))
			return
		}
		http.NotFound(w, r)
	}))
	defer dlnaSrv.Close()

	disc := NewLANDiscovery(true, nil, nil)
	disc.allowTestLoopback = true
	disc.httpClient = dlnaSrv.Client()
	disc.dlnaServers["srv1"] = dlnaServerEntry{
		ID:         "srv1",
		Name:       "Living Room NAS",
		ControlURL: dlnaSrv.URL + "/ctl",
		BaseURL:    dlnaSrv.URL,
	}

	res, err := disc.BrowseDLNA(context.Background(), "srv1", "0")
	if err != nil || len(res.Containers) != 1 || len(res.Tracks) != 1 {
		t.Fatalf("BrowseDLNA = %+v err=%v", res, err)
	}
	if res.Containers[0].Title != "House Vinyl" || res.Tracks[0].Title != "Lan Anthem" {
		t.Fatalf("unexpected DLNA items: %+v", res)
	}

	streamResp, err := disc.OpenDLNAStream(context.Background(), res.Tracks[0].ExternalID, "")
	if err != nil {
		t.Fatalf("OpenDLNAStream = %v", err)
	}
	defer streamResp.Body.Close()
	got, _ := io.ReadAll(streamResp.Body)
	if string(got) != "DLNA-AUDIO" {
		t.Fatalf("unexpected DLNA stream body %q", string(got))
	}

	// Verify SSRF helper rejects non-private IP in production mode
	if security.IsPrivateLANIP(nil) {
		t.Fatal("nil IP cannot be private LAN")
	}
}
