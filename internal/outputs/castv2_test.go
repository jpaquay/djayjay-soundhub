package outputs

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"math/big"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func newLoopbackTLSServer(t *testing.T, handler func(conn net.Conn)) (string, func()) {
	t.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatal(err)
	}
	cert := tls.Certificate{
		Certificate: [][]byte{der},
		PrivateKey:  priv,
	}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS12,
	})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	go func() {
		for {
			c, aerr := ln.Accept()
			if aerr != nil {
				return
			}
			wg.Add(1)
			go func(nc net.Conn) {
				defer wg.Done()
				defer func() { _ = nc.Close() }()
				handler(nc)
			}(c)
		}
	}()
	return ln.Addr().String(), func() {
		_ = ln.Close()
		wg.Wait()
	}
}

func TestCastV2PlaybackVolumeForeignStopAndSSRF(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	var launched bool
	var loaded []map[string]any
	var volumeLevels []float64
	var muteStates []bool
	var stopCount int
	var connCount atomic.Int32
	currentContentID := ""
	receiverVolume := 0.5
	receiverMuted := false

	addr, cleanup := newLoopbackTLSServer(t, func(conn net.Conn) {
		idx := connCount.Add(1)
		// Drop the very first PLAY LOAD attempt after LAUNCH to exercise CastV2 retry-on-transient-failure.
		failFirstLoad := idx == 1
		for {
			msg, err := readCastFrame(conn)
			if err != nil {
				return
			}
			var body map[string]any
			if err := json.Unmarshal([]byte(msg.PayloadUTF8), &body); err != nil {
				continue
			}
			typ, _ := body["type"].(string)
			reqID := int64(0)
			if rf, ok := body["requestId"].(float64); ok {
				reqID = int64(rf)
			}

			switch typ {
			case "CONNECT":
				continue
			case "PING":
				_ = sendCastJSON(conn, castV2SourceID, nsHeartbeat, map[string]any{"type": "PONG"})
			case "GET_STATUS":
				if msg.Namespace == nsReceiver {
					apps := []any{}
					mu.Lock()
					isLaunched := launched
					lvl := receiverVolume
					m := receiverMuted
					mu.Unlock()
					if isLaunched {
						apps = append(apps, map[string]any{
							"appId":       defaultMediaReceiverAppID,
							"sessionId":   "sess-1",
							"transportId": "transport-1",
						})
					}
					_ = sendCastJSON(conn, castV2SourceID, nsReceiver, map[string]any{
						"type":      "RECEIVER_STATUS",
						"requestId": reqID,
						"status": map[string]any{
							"applications": apps,
							"volume":       map[string]any{"level": lvl, "muted": m},
						},
					})
				} else if msg.Namespace == nsMedia {
					mu.Lock()
					cid := currentContentID
					mu.Unlock()
					statuses := []any{}
					if cid != "" {
						statuses = append(statuses, map[string]any{
							"mediaSessionId": 42,
							"playerState":    "PLAYING",
							"media":          map[string]any{"contentId": cid},
						})
					}
					_ = sendCastJSON(conn, castV2SourceID, nsMedia, map[string]any{
						"type":      "MEDIA_STATUS",
						"requestId": reqID,
						"status":    statuses,
					})
				}
			case "LAUNCH":
				mu.Lock()
				launched = true
				mu.Unlock()
				_ = sendCastJSON(conn, castV2SourceID, nsReceiver, map[string]any{
					"type":      "RECEIVER_STATUS",
					"requestId": reqID,
					"status": map[string]any{
						"applications": []any{
							map[string]any{
								"appId":       defaultMediaReceiverAppID,
								"sessionId":   "sess-1",
								"transportId": "transport-1",
							},
						},
					},
				})
			case "LOAD":
				if failFirstLoad {
					_ = conn.Close()
					return
				}
				mediaObj, _ := body["media"].(map[string]any)
				mu.Lock()
				loaded = append(loaded, mediaObj)
				if cid, ok := mediaObj["contentId"].(string); ok {
					currentContentID = cid
				}
				mu.Unlock()
				_ = sendCastJSON(conn, castV2SourceID, nsMedia, map[string]any{
					"type":      "MEDIA_STATUS",
					"requestId": reqID,
					"status": []any{
						map[string]any{
							"mediaSessionId": 42,
							"playerState":    "BUFFERING",
							"media":          map[string]any{"contentId": currentContentID},
						},
					},
				})
			case "STOP":
				mu.Lock()
				stopCount++
				currentContentID = ""
				if msg.Namespace == nsReceiver {
					launched = false
				}
				mu.Unlock()
				if msg.Namespace == nsMedia {
					_ = sendCastJSON(conn, castV2SourceID, nsMedia, map[string]any{
						"type":      "MEDIA_STATUS",
						"requestId": reqID,
						"status":    []any{},
					})
				}
			case "SET_VOLUME":
				volObj, _ := body["volume"].(map[string]any)
				mu.Lock()
				if lvl, ok := volObj["level"].(float64); ok {
					receiverVolume = lvl
					volumeLevels = append(volumeLevels, lvl)
				}
				if muted, ok := volObj["muted"].(bool); ok {
					receiverMuted = muted
					muteStates = append(muteStates, muted)
				}
				lvl := receiverVolume
				m := receiverMuted
				mu.Unlock()
				_ = sendCastJSON(conn, castV2SourceID, nsReceiver, map[string]any{
					"type":      "RECEIVER_STATUS",
					"requestId": reqID,
					"status": map[string]any{
						"volume": map[string]any{"level": lvl, "muted": m},
					},
				})
			}
		}
	})
	defer cleanup()

	var wakeCalled bool
	var rescanCalled bool

	cast := NewCastClient(CastConfig{
		BridgeURL:        "http://10.10.10.20:8090",
		AllowlistIPs:     []string{"10.10.10.20"},
		RequireAllowlist: true,
		StreamBaseURL:    "http://10.10.10.10:8889",
		ControlMode:      "castv2",
		HTTPDo: func(_ context.Context, method, rawURL string, _ map[string]string, _ []byte) (int, []byte, error) {
			switch {
			case method == http.MethodGet && strings.HasSuffix(rawURL, "/api/state"):
				return 200, []byte(`{"devices":[{"id":"cast-1","name":"Studio Hub","host":"10.10.10.20","port":8009,"online":true,"state":"IDLE","can_wake":true},{"id":"cast-evil","name":"Meta","host":"169.254.169.254","port":8009,"online":true,"state":"IDLE"}]}`), nil
			case method == http.MethodPost && strings.HasSuffix(rawURL, "/api/devices/rescan"):
				rescanCalled = true
				return 200, []byte(`{"ok":true}`), nil
			case method == http.MethodPost && strings.Contains(rawURL, "/wake"):
				wakeCalled = true
				return 200, []byte(`{"ok":true}`), nil
			default:
				return 404, []byte(`{"error":"not found"}`), nil
			}
		},
		CastDialer: func(ctx context.Context, _ string) (net.Conn, error) {
			d := &tls.Dialer{Config: &tls.Config{InsecureSkipVerify: true}} //nolint:gosec // Test loopback cert.
			return d.DialContext(ctx, "tcp", addr)
		},
	})

	ctx := context.Background()
	if _, err := cast.Refresh(ctx, true); err != nil {
		t.Fatalf("Refresh: %v", err)
	}

	// SSRF protection must block metadata & loopback IPs in validateDeviceHost even with custom CastDialer.
	if err := cast.PlayURI(ctx, "cast-evil", "http://10.10.10.10:8889/stream/live/abc.mp3", "audio/mpeg", "Live"); !errors.Is(err, ErrCastSSRFBlocked) {
		t.Fatalf("expected ErrCastSSRFBlocked for cast-evil, got %v", err)
	}
	if err := cast.validateDeviceHost("127.0.0.1"); !errors.Is(err, ErrCastSSRFBlocked) {
		t.Fatalf("expected ErrCastSSRFBlocked for loopback IP, got %v", err)
	}

	// PlayURI launches CC1AD845, retries once after dropped LOAD socket, and loads LIVE stream.
	liveURI := "http://10.10.10.10:8889/stream/live/tok123.mp3"
	if err := cast.PlayURI(ctx, "cast-1", liveURI, "audio/mpeg", "Live Mix"); err != nil {
		t.Fatalf("PlayURI CastV2: %v", err)
	}
	mu.Lock()
	if len(loaded) != 1 || loaded[0]["streamType"] != "LIVE" || loaded[0]["contentId"] != liveURI {
		mu.Unlock()
		t.Fatalf("unexpected CastV2 LOAD payload: %+v", loaded)
	}
	mu.Unlock()

	// Volume & Mute update cached device state.
	if vol, err := cast.SetVolume(ctx, "cast-1", 65); err != nil || vol != 65 {
		t.Fatalf("SetVolume = (%d, %v), want (65, nil)", vol, err)
	}
	if err := cast.SetMute(ctx, "cast-1", true); err != nil {
		t.Fatalf("SetMute: %v", err)
	}
	mu.Lock()
	if len(volumeLevels) != 1 || volumeLevels[0] < 0.64 || len(muteStates) != 1 || !muteStates[0] {
		mu.Unlock()
		t.Fatalf("unexpected volume/mute calls: levels=%v mutes=%v", volumeLevels, muteStates)
	}
	// Simulate foreign household media -> Stop(force=false) must NOT interrupt it!
	currentContentID = "https://foreign.example/movie.mp4"
	beforeStop := stopCount
	mu.Unlock()

	if err := cast.Stop(ctx, "cast-1", false); err != nil {
		t.Fatalf("Stop(force=false) foreign: %v", err)
	}
	mu.Lock()
	if stopCount != beforeStop {
		mu.Unlock()
		t.Fatalf("Stop(force=false) interrupted foreign media!")
	}
	// Now play our stream and Stop(force=false) -> must stop!
	currentContentID = liveURI
	mu.Unlock()

	if err := cast.Stop(ctx, "cast-1", false); err != nil {
		t.Fatalf("Stop(force=false) own stream: %v", err)
	}
	mu.Lock()
	if stopCount == beforeStop {
		mu.Unlock()
		t.Fatalf("expected Stop(force=false) to stop our own stream")
	}
	mu.Unlock()

	// Rescan and Wake exercise bridge endpoints with SSRF check.
	if _, err := cast.Rescan(ctx); err != nil || !rescanCalled {
		t.Fatalf("Rescan failed: called=%v err=%v", rescanCalled, err)
	}
	if err := cast.Wake(ctx, "cast-1"); err != nil || !wakeCalled {
		t.Fatalf("Wake cast-1 failed: called=%v err=%v", wakeCalled, err)
	}
	if err := cast.Wake(ctx, "cast-evil"); !errors.Is(err, ErrCastSSRFBlocked) {
		t.Fatalf("expected SSRF block on Wake(cast-evil), got %v", err)
	}
}
