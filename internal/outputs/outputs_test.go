package outputs

import (
	"context"
	"encoding/xml"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/djayjay-soundhub/internal/catalog"
	"github.com/jpaquay/djayjay-soundhub/internal/events"
	"github.com/jpaquay/djayjay-soundhub/internal/media"
	"github.com/jpaquay/djayjay-soundhub/internal/stream"
)

func TestSonosSSRFAndXMLValidation(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var capturedPayloads []string
	currentMediaURI := "x-rincon-queue:RINCON_ROOM1#0" // foreign household stream

	zgsInner := `<ZoneGroupState><ZoneGroups><ZoneGroup Coordinator="RINCON_ROOM1" ID="RINCON_ROOM1:1">` +
		`<ZoneGroupMember UUID="RINCON_ROOM1" ZoneName="Studio" Location="http://10.10.10.50:1400/xml/device_description.xml" Invisible="0"/>` +
		`</ZoneGroup></ZoneGroups></ZoneGroupState>`

	client := NewSonosClient(SonosConfig{
		Enabled:          true,
		SeedIPs:          []string{"10.10.10.50"},
		AllowlistIPs:     []string{"10.10.10.50"},
		RequireAllowlist: true,
		StreamBaseURL:    "http://10.10.10.10:8889",
		HTTPPost: func(_ context.Context, _ string, headers map[string]string, body []byte) ([]byte, error) {
			mu.Lock()
			capturedPayloads = append(capturedPayloads, string(body))
			uri := currentMediaURI
			mu.Unlock()

			action := headers["SOAPACTION"]
			switch {
			case strings.Contains(action, "GetZoneGroupState"):
				return []byte(`<?xml version="1.0"?><s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Body><u:GetZoneGroupStateResponse xmlns:u="urn:schemas-upnp-org:service:ZoneGroupTopology:1"><CurrentZoneGroupState>` + EscapeXML(zgsInner) + `</CurrentZoneGroupState></u:GetZoneGroupStateResponse></s:Body></s:Envelope>`), nil
			case strings.Contains(action, "GetTransportInfo"):
				return []byte(`<?xml version="1.0"?><s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Body><u:GetTransportInfoResponse xmlns:u="urn:schemas-upnp-org:service:AVTransport:1"><CurrentTransportState>PLAYING</CurrentTransportState></u:GetTransportInfoResponse></s:Body></s:Envelope>`), nil
			case strings.Contains(action, "GetMediaInfo"):
				return []byte(`<?xml version="1.0"?><s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Body><u:GetMediaInfoResponse xmlns:u="urn:schemas-upnp-org:service:AVTransport:1"><CurrentURI>` + EscapeXML(uri) + `</CurrentURI></u:GetMediaInfoResponse></s:Body></s:Envelope>`), nil
			case strings.Contains(action, "GetVolume"):
				return []byte(`<?xml version="1.0"?><s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Body><u:GetVolumeResponse xmlns:u="urn:schemas-upnp-org:service:RenderingControl:1"><CurrentVolume>35</CurrentVolume></u:GetVolumeResponse></s:Body></s:Envelope>`), nil
			case strings.Contains(action, "GetMute"):
				return []byte(`<?xml version="1.0"?><s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Body><u:GetMuteResponse xmlns:u="urn:schemas-upnp-org:service:RenderingControl:1"><CurrentMute>0</CurrentMute></u:GetMuteResponse></s:Body></s:Envelope>`), nil
			default:
				return []byte(`<?xml version="1.0"?><s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Body><ok/></s:Body></s:Envelope>`), nil
			}
		},
	})

	// 1. SSRF checks: loopback, cloud metadata, public IP, and non-allowlisted LAN IP must all fail!
	for _, badIP := range []string{"127.0.0.1", "169.254.169.254", "8.8.8.8", "::1", "10.10.10.99"} {
		if _, err := client.ValidateTargetIP(badIP); err == nil {
			t.Fatalf("expected SSRF/allowlist block for %s", badIP)
		}
	}
	if _, err := client.ValidateTargetIP("10.10.10.50"); err != nil {
		t.Fatalf("expected allowlisted LAN IP 10.10.10.50 to pass, got %v", err)
	}

	ctx := context.Background()
	snap, err := client.Refresh(ctx, true)
	if err != nil || len(snap.Rooms) != 1 || snap.Rooms[0].VolumePct != 35 {
		t.Fatalf("unexpected refresh result: snap=%+v err=%v", snap, err)
	}

	// 2. GetMediaInfo foreign-media guard prevents Stop(force=false) from halting foreign playback.
	res, err := client.Stop(ctx, "RINCON_ROOM1", false)
	if err != nil || !res.SkippedForeign {
		t.Fatalf("expected foreign media stop skip, got res=%+v err=%v", res, err)
	}

	// 3. PlayURI with XML injection chars in title produces valid XML and escapes payloads.
	evilTitle := `Track & <script>alert("xss")</script> 'test'`
	if err := client.PlayURI(ctx, "RINCON_ROOM1", "http://10.10.10.10:8889/stream/track/tok/1.mp3?a=1&b=2", evilTitle, false); err != nil {
		t.Fatalf("PlayURI: %v", err)
	}

	mu.Lock()
	lastTwo := capturedPayloads[len(capturedPayloads)-2:]
	mu.Unlock()
	setURIEnv := lastTwo[0]
	var dummy any
	if err := xml.Unmarshal([]byte(setURIEnv), &dummy); err != nil {
		t.Fatalf("SOAP envelope with special chars failed XML validation: %v", err)
	}
	if strings.Contains(setURIEnv, "<script>") {
		t.Fatalf("unescaped <script> found in SOAP payload: %s", setURIEnv)
	}

	// 4. When our stream URI is playing, Stop(force=false) issues AVTransport Stop.
	mu.Lock()
	currentMediaURI = "http://10.10.10.10:8889/stream/track/tok/1.mp3"
	mu.Unlock()
	res, err = client.Stop(ctx, "RINCON_ROOM1", false)
	if err != nil || res.SkippedForeign {
		t.Fatalf("expected own stream to stop, got res=%+v err=%v", res, err)
	}
}

func TestSonosExactMIMETypesInDIDLLite(t *testing.T) {
	t.Parallel()
	cases := []struct {
		uri     string
		isRadio bool
		want    string
	}{
		{"http://10.10.10.10:8889/stream/track/tok/42.mp3", false, `protocolInfo="http-get:*:audio/mpeg:*"`},
		{"http://10.10.10.10:8889/stream/track/tok/42.m4a", false, `protocolInfo="http-get:*:audio/mp4:*"`},
		{"http://10.10.10.10:8889/stream/track/tok/42.flac?x=1", false, `protocolInfo="http-get:*:audio/flac:*"`},
		{"http://10.10.10.10:8889/stream/track/tok/42.wav", false, `protocolInfo="http-get:*:audio/wav:*"`},
		{"http://10.10.10.10:8889/stream/track/tok/42.ogg", false, `protocolInfo="http-get:*:audio/ogg:*"`},
		{"http://10.10.10.10:8889/stream/track/tok/42.opus", false, `protocolInfo="http-get:*:audio/opus:*"`},
		{"http://10.10.10.10:8889/stream/track/tok/42.aiff", false, `protocolInfo="http-get:*:audio/aiff:*"`},
		{"x-rincon-mp3radio://10.10.10.10:8889/stream/live/abc.mp3", true, `protocolInfo="http-get:*:audio/mpeg:*"`},
	}
	for _, tc := range cases {
		didl := BuildDIDLLite(tc.uri, "Test Track", tc.isRadio)
		if !strings.Contains(didl, tc.want) {
			t.Fatalf("BuildDIDLLite(%q, %v) missing %q in %s", tc.uri, tc.isRadio, tc.want, didl)
		}
	}
}

func TestCastClientGracefulDisabledAndSSRF(t *testing.T) {
	t.Parallel()
	disabled := NewCastClient(CastConfig{})
	if disabled.Available() {
		t.Fatalf("expected unconfigured CastClient to report Available() == false")
	}
	snap, err := disabled.Refresh(context.Background(), true)
	if err != nil || snap.Available || len(snap.Warnings) != 0 {
		t.Fatalf("expected clean disabled snapshot, got snap=%+v err=%v", snap, err)
	}

	cast := NewCastClient(CastConfig{
		BridgeURL:        "http://10.10.10.20:8090",
		AllowlistIPs:     []string{"10.10.10.20"},
		RequireAllowlist: true,
		HTTPDo: func(_ context.Context, method, rawURL string, _ map[string]string, _ []byte) (int, []byte, error) {
			if method == http.MethodGet && strings.HasSuffix(rawURL, "/api/state") {
				return 200, []byte(`{"devices":[{"id":"cast-1","name":"Living","host":"10.10.10.20","port":8009,"online":true,"state":"IDLE"},{"id":"cast-evil","name":"Meta","host":"169.254.169.254","port":8009,"online":true,"state":"IDLE"}]}`), nil
			}
			return 200, []byte(`{"ok":true}`), nil
		},
	})
	if !cast.Available() {
		t.Fatalf("expected configured CastClient available")
	}
	snap, err = cast.Refresh(context.Background(), true)
	if err != nil || len(snap.Devices) != 2 {
		t.Fatalf("unexpected cast refresh: snap=%+v err=%v", snap, err)
	}
	if err := cast.PlayURI(context.Background(), "cast-evil", "http://10.10.10.10:8889/stream/track/t/1.mp3", "audio/mpeg", "Test"); !errors.Is(err, ErrCastSSRFBlocked) {
		t.Fatalf("expected ErrCastSSRFBlocked for metadata IP, got %v", err)
	}
	if err := cast.PlayURI(context.Background(), "cast-1", "http://10.10.10.10:8889/stream/track/t/1.mp3", "audio/mpeg", "Test"); err != nil {
		t.Fatalf("expected allowlisted cast-1 PlayURI to succeed, got %v", err)
	}
}

type blockingSonosDriver struct {
	mu           sync.Mutex
	rooms        []SonosRoom
	playStarted  chan struct{}
	playRelease  chan struct{}
	stopCalled   chan struct{}
	finished     bool
	playedURIs   []string
	stoppedCount int
}

func (d *blockingSonosDriver) Available() bool { return true }
func (d *blockingSonosDriver) Refresh(_ context.Context, _ bool) (SonosSnapshot, error) {
	return SonosSnapshot{Available: true, Rooms: d.Rooms()}, nil
}
func (d *blockingSonosDriver) Rooms() []SonosRoom {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]SonosRoom(nil), d.rooms...)
}
func (d *blockingSonosDriver) Groups() []SonosGroup { return nil }
func (d *blockingSonosDriver) Warnings() []string   { return nil }
func (d *blockingSonosDriver) HasTarget(id string) bool {
	return id == "RINCON_1"
}
func (d *blockingSonosDriver) PlayURI(_ context.Context, _, rawURI, _ string, _ bool) error {
	d.mu.Lock()
	d.playedURIs = append(d.playedURIs, rawURI)
	started := d.playStarted
	release := d.playRelease
	d.mu.Unlock()
	if started != nil {
		select {
		case <-started:
		default:
			close(started)
		}
	}
	if release != nil {
		<-release
	}
	return nil
}
func (d *blockingSonosDriver) Stop(_ context.Context, _ string, _ bool) (SonosStopResult, error) {
	d.mu.Lock()
	d.stoppedCount++
	sc := d.stopCalled
	d.mu.Unlock()
	if sc != nil {
		select {
		case <-sc:
		default:
			close(sc)
		}
	}
	// Simulate hung speaker network call on Stop.
	time.Sleep(500 * time.Millisecond)
	return SonosStopResult{OK: true}, nil
}
func (d *blockingSonosDriver) SetVolume(_ context.Context, _ string, v int) (int, error) {
	return v, nil
}
func (d *blockingSonosDriver) SetMute(_ context.Context, _ string, _ bool) error { return nil }
func (d *blockingSonosDriver) Group(_ context.Context, _, _, _ string) (SonosSnapshot, error) {
	return SonosSnapshot{Available: true}, nil
}
func (d *blockingSonosDriver) TransportFinished(_ context.Context, _ string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.finished
}

func TestOutputRouterNonBlockingPanicMuteAndAutoQueue(t *testing.T) {
	t.Parallel()
	cacheDir := t.TempDir()
	cache, err := media.NewLRUCache(cacheDir, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cache.Close() }()

	tokens := stream.NewTokenStore(stream.DefaultTokenConfig())
	bus := events.NewBus(4)
	defer bus.Close()

	sonos := &blockingSonosDriver{
		rooms:       []SonosRoom{{ID: "RINCON_1", Name: "Studio", IP: "10.10.10.50", CoordinatorID: "RINCON_1", IsCoordinator: true}},
		playStarted: make(chan struct{}),
		playRelease: make(chan struct{}),
		stopCalled:  make(chan struct{}),
	}

	tracks := map[int64]catalog.Track{
		1: {ID: 1, Path: "a.mp3", Artist: "DJ A", Title: "One", Format: "mp3", PlayableReason: "native"},
		2: {ID: 2, Path: "b.m4p", Artist: "DJ B", Title: "Locked", Format: "m4p", PlayableReason: "drm_m4p"},
		3: {ID: 3, Path: "c.mp3", Artist: "DJ C", Title: "Three", Format: "mp3", PlayableReason: "native"},
	}

	router := NewOutputRouter(OutputRouterConfig{
		Sonos:         sonos,
		Tokens:        tokens,
		Cache:         cache,
		EventBus:      bus,
		StreamBaseURL: "http://10.10.10.10:8889",
		TrackLookup: func(_ context.Context, id int64) (*catalog.Track, error) {
			tr, ok := tracks[id]
			if !ok {
				return nil, media.ErrNotFound
			}
			return &tr, nil
		},
	})

	// 1. Start a blocking Select in a goroutine; while Sonos PlayURI is mid-flight, trigger Panic Mute!
	selectErrCh := make(chan error, 1)
	go func() {
		_, err := router.Select(context.Background(), SelectRequest{
			Family:   FamilySonos,
			TargetID: "RINCON_1",
			Mode:     ModeDirect,
			TrackID:  1,
		})
		selectErrCh <- err
	}()
	<-sonos.playStarted

	panicStart := time.Now()
	state, err := router.Stop(context.Background(), "", true)
	panicElapsed := time.Since(panicStart)
	if err != nil {
		t.Fatalf("Panic Stop failed: %v", err)
	}
	if panicElapsed > 50*time.Millisecond {
		t.Fatalf("Panic Mute blocked for %v (must be non-blocking!)", panicElapsed)
	}
	if state.ActiveFamily != FamilyBrowser || state.MonitorMuted {
		t.Fatalf("expected browser unmuted immediately after panic mute, got %+v", state)
	}

	// Unblock PlayURI; stale Select must observe generation mismatch and return ErrTransitionSuperseded.
	close(sonos.playRelease)
	if selErr := <-selectErrCh; !errors.Is(selErr, ErrTransitionSuperseded) {
		t.Fatalf("expected ErrTransitionSuperseded after mid-flight Panic Mute, got %v", selErr)
	}
	if tokens.ActiveCount() != 0 {
		t.Fatalf("expected 0 active tokens after superseded transition, got %d", tokens.ActiveCount())
	}

	// 2. Normal direct queue selection + Path A auto-queue skipping DRM track 2 -> advancing to track 3.
	sonos.mu.Lock()
	sonos.playStarted = nil
	sonos.playRelease = nil
	sonos.mu.Unlock()

	state, err = router.Select(context.Background(), SelectRequest{
		Family:   FamilySonos,
		TargetID: "RINCON_1",
		Mode:     ModeDirect,
		TrackIDs: []int64{1, 2, 3},
	})
	if err != nil {
		t.Fatalf("Select queue: %v", err)
	}
	if !state.MonitorMuted || state.ActiveTrackID != 1 || state.ActiveFamily != FamilySonos {
		t.Fatalf("expected active sonos track 1 with monitor muted, got %+v", state)
	}
	if !cache.IsPinned("track_1.mp3") {
		t.Fatalf("expected track_1.mp3 to be pinned in LRUCache")
	}

	sonos.mu.Lock()
	sonos.finished = true
	sonos.mu.Unlock()

	if !router.AdvanceAutoQueue(context.Background()) {
		t.Fatalf("expected AdvanceAutoQueue to advance past DRM track 2 to track 3")
	}
	state = router.GetState()
	if state.ActiveTrackID != 3 || state.QueuePos != 2 {
		t.Fatalf("expected active track 3 at queue_pos 2, got %+v", state)
	}
	if cache.IsPinned("track_1.mp3") || !cache.IsPinned("track_3.mp3") {
		t.Fatalf("expected pin to move from track_1.mp3 to track_3.mp3")
	}

	// 3. Panic Mute with hung Stop() returns immediately while Stop() runs async.
	panicStart = time.Now()
	state, err = router.Stop(context.Background(), "", true)
	if err != nil || time.Since(panicStart) > 50*time.Millisecond {
		t.Fatalf("Panic Mute on active hung speaker blocked or failed: elapsed=%v err=%v", time.Since(panicStart), err)
	}
	if state.ActiveFamily != FamilyBrowser || state.MonitorMuted {
		t.Fatalf("expected immediate reset to browser, got %+v", state)
	}
	select {
	case <-sonos.stopCalled:
	case <-time.After(time.Second):
		t.Fatalf("expected async Stop to be dispatched to Sonos driver")
	}
}
