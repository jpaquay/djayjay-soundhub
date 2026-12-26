package stream

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/djayjay-soundhub/internal/catalog"
	"github.com/jpaquay/djayjay-soundhub/internal/media"
)

func TestTokenStoreHashingBindingExpiryAndRevocation(t *testing.T) {
	t.Parallel()
	now := time.Unix(1700000000, 0)
	var mu sync.Mutex
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}

	store := NewTokenStore(TokenConfig{
		MaxTokens:  16,
		IdleTTL:    30 * time.Minute,
		TrackTTL:   24 * time.Hour,
		LiveMaxTTL: 8 * time.Hour,
		Now:        clock,
	})

	minted, err := store.Mint("sonos-1", KindTrack, "42", "mp3")
	if err != nil {
		t.Fatalf("Mint track: %v", err)
	}
	if len(minted.Token) != 64 {
		t.Fatalf("expected 32-byte hex token (64 chars), got len=%d", len(minted.Token))
	}

	// Verify active map keys by SHA-256 hash, never raw token.
	digest := sha256.Sum256([]byte(minted.Token))
	store.mu.Lock()
	if _, ok := store.active[digest]; !ok {
		store.mu.Unlock()
		t.Fatalf("expected SHA-256 digest key in TokenStore")
	}
	store.mu.Unlock()

	if status, err := store.Validate(minted.Token, KindTrack, "42", "mp3"); err != nil || status != 200 {
		t.Fatalf("expected valid 200, got %d %v", status, err)
	}

	// Binding mismatches -> 403
	if status, _ := store.Validate(minted.Token, KindTrack, "99", "mp3"); status != 403 {
		t.Fatalf("expected 403 on resource mismatch, got %d", status)
	}
	if status, _ := store.Validate(minted.Token, KindTrack, "42", "flac"); status != 403 {
		t.Fatalf("expected 403 on ext mismatch, got %d", status)
	}
	if status, _ := store.Validate(minted.Token, KindLive, "42", "mp3"); status != 403 {
		t.Fatalf("expected 403 on kind mismatch, got %d", status)
	}

	// Touch resets idle timer
	advance(20 * time.Minute)
	if !store.Touch(minted.Token) {
		t.Fatalf("Touch failed")
	}
	advance(20 * time.Minute) // 40m total, 20m since Touch (< 30m idle)
	if status, err := store.Validate(minted.Token, KindTrack, "42", "mp3"); err != nil || status != 200 {
		t.Fatalf("expected valid after Touch, got %d %v", status, err)
	}

	// Exceed idle TTL -> 410 Gone
	advance(31 * time.Minute)
	if status, err := store.Validate(minted.Token, KindTrack, "42", "mp3"); status != 410 || !errors.Is(err, ErrTokenExpired) {
		t.Fatalf("expected 410 ErrTokenExpired, got %d %v", status, err)
	}

	// Live max TTL (8h) + RevokeTarget + RevokeAll
	live1, err := store.Mint("sonos-1", KindLive, "live", "mp3")
	if err != nil {
		t.Fatal(err)
	}
	track2, err := store.Mint("sonos-2", KindTrack, "7", "flac")
	if err != nil {
		t.Fatal(err)
	}
	if n := store.RevokeTarget("sonos-1"); n != 1 {
		t.Fatalf("expected 1 revoked for sonos-1, got %d", n)
	}
	if status, _ := store.Validate(live1.Token, KindLive, "live", "mp3"); status != 410 {
		t.Fatalf("expected 410 for revoked live token, got %d", status)
	}
	if status, _ := store.Validate(track2.Token, KindTrack, "7", "flac"); status != 200 {
		t.Fatalf("expected track2 still valid, got %d", status)
	}
	if n := store.RevokeAll(); n != 1 {
		t.Fatalf("expected 1 revoked in RevokeAll, got %d", n)
	}
	if status, _ := store.Validate(track2.Token, KindTrack, "7", "flac"); status != 410 {
		t.Fatalf("expected 410 after RevokeAll, got %d", status)
	}
}

type fakeRelayProcess struct {
	stdinR  *io.PipeReader
	stdinW  *io.PipeWriter
	stdoutR *io.PipeReader
	stdoutW *io.PipeWriter
	mu      sync.Mutex
	closed  bool
	done    chan struct{}
}

func newFakeRelayProcess() *fakeRelayProcess {
	sr, sw := io.Pipe()
	or, ow := io.Pipe()
	p := &fakeRelayProcess{
		stdinR:  sr,
		stdinW:  sw,
		stdoutR: or,
		stdoutW: ow,
		done:    make(chan struct{}),
	}
	// Echo/encode input PCM frames into deterministic MP3-like tagged bytes.
	go func() {
		defer close(p.done)
		defer func() { _ = ow.Close() }()
		buf := make([]byte, 4096)
		for {
			n, err := sr.Read(buf)
			if n > 0 {
				out := append([]byte("MP3:"), buf[:min(n, 64)]...)
				if _, werr := ow.Write(out); werr != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	return p
}

func (p *fakeRelayProcess) Stdin() io.WriteCloser { return p.stdinW }
func (p *fakeRelayProcess) Stdout() io.ReadCloser { return p.stdoutR }
func (p *fakeRelayProcess) Wait() error {
	<-p.done
	return nil
}
func (p *fakeRelayProcess) Kill() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.closed {
		p.closed = true
		_ = p.stdinW.Close()
		_ = p.stdinR.Close()
		_ = p.stdoutW.Close()
	}
	return nil
}

func TestRelayManagerSentinelsPrerollAndWatchdog(t *testing.T) {
	t.Parallel()
	tokens := NewTokenStore(DefaultTokenConfig())
	relay := NewRelayManager(tokens, RelayConfig{
		BitrateKbps: 192,
		IdleTimeout: 200 * time.Millisecond,
		PrerollWait: 20 * time.Millisecond,
		ProcessFactory: func(_ []string) (RelayProcess, error) {
			return newFakeRelayProcess(), nil
		},
	})
	defer relay.CloseAll()

	// Unknown session -> ErrUnknownSession (404)
	if err := relay.PushChunk("missing", 1, []byte{1, 2, 3, 4}); !errors.Is(err, ErrUnknownSession) {
		t.Fatalf("expected ErrUnknownSession, got %v", err)
	}

	// Oversized chunk -> ErrChunkTooLarge (413)
	if err := relay.PushChunk("missing", 1, make([]byte, maxChunkBytes+1)); !errors.Is(err, ErrChunkTooLarge) {
		t.Fatalf("expected ErrChunkTooLarge, got %v", err)
	}

	sess, err := relay.Start(context.Background(), 48000, 2, "s16le", "sonos-living")
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	if err := relay.PushChunk(sess.SessionID, 1, bytes.Repeat([]byte{0x11}, 128)); err != nil {
		t.Fatalf("PushChunk seq 1: %v", err)
	}
	// Stale seq -> ErrStaleSeq (409)
	if err := relay.PushChunk(sess.SessionID, 1, bytes.Repeat([]byte{0x22}, 128)); !errors.Is(err, ErrStaleSeq) {
		t.Fatalf("expected ErrStaleSeq for duplicate seq 1, got %v", err)
	}
	if err := relay.PushChunk(sess.SessionID, 0, bytes.Repeat([]byte{0x22}, 128)); !errors.Is(err, ErrStaleSeq) {
		t.Fatalf("expected ErrStaleSeq for older seq 0, got %v", err)
	}

	// Subscribe and verify pre-roll / live chunk arrives.
	deadline := time.Now().Add(time.Second)
	for {
		preroll, ch, unsub, ok := relay.Subscribe(sess.Token)
		if !ok {
			t.Fatalf("Subscribe failed")
		}
		if len(preroll) > 0 {
			unsub()
			break
		}
		select {
		case chunk, open := <-ch:
			unsub()
			if open && len(chunk) > 0 {
				goto watchdogCheck
			}
		case <-time.After(20 * time.Millisecond):
			unsub()
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for relay output")
		}
	}

watchdogCheck:
	// Wait for idle watchdog to stop session automatically.
	waitEnd := time.Now().Add(2 * time.Second)
	for relay.Status().Active {
		if time.Now().After(waitEnd) {
			t.Fatalf("idle watchdog did not stop idle relay session")
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func TestStreamOnlyHandlerIsolationRangeAndLive(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	audioData := []byte("0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ")
	if err := os.WriteFile(filepath.Join(root, "track.mp3"), audioData, 0o640); err != nil {
		t.Fatal(err)
	}

	lp, err := media.NewLocalProvider(media.LocalConfig{Roots: []string{root}, DisableFFmpeg: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lp.Close() }()

	tokens := NewTokenStore(DefaultTokenConfig())
	relay := NewRelayManager(tokens, RelayConfig{
		BitrateKbps: 192,
		IdleTimeout: 5 * time.Second,
		PrerollWait: 10 * time.Millisecond,
		ProcessFactory: func(_ []string) (RelayProcess, error) {
			return newFakeRelayProcess(), nil
		},
	})
	defer relay.CloseAll()

	lookup := func(_ context.Context, id string) (*catalog.Track, error) {
		switch id {
		case "101":
			return &catalog.Track{ID: 101, Path: "track.mp3", Source: "local", Format: "mp3", PlayableReason: "native"}, nil
		case "102":
			return &catalog.Track{ID: 102, Path: "locked.m4p", Source: "local", Format: "m4p", PlayableReason: "drm_m4p"}, nil
		default:
			return nil, nil
		}
	}

	handler := NewStreamOnlyHandler(tokens, lp, lookup, relay)

	// 1. Strict isolation: /, /api/*, /healthz return JSON 404; POST returns 405
	for _, p := range []string{"/", "/api/status", "/api/tracks", "/healthz", "/stream/", "/stream/track/"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, p, nil)
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("GET %s expected 404, got %d", p, rec.Code)
		}
	}
	{
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/outputs/stop", nil)
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("POST expected 405, got %d", rec.Code)
		}
	}

	// 2. Range 206 + Cache-Control: private, no-store
	minted, err := tokens.Mint("sonos-1", KindTrack, "101", "mp3")
	if err != nil {
		t.Fatal(err)
	}
	{
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/stream/track/"+minted.Token+"/101.mp3", nil)
		req.Header.Set("Range", "bytes=10-19")
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusPartialContent {
			t.Fatalf("expected 206 Partial Content, got %d: %s", rec.Code, rec.Body.String())
		}
		if rec.Body.String() != "ABCDEFGHIJ" {
			t.Fatalf("unexpected range body: %q", rec.Body.String())
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "private, no-store" {
			t.Fatalf("unexpected Cache-Control: %q", cc)
		}
	}

	// 3. Token binding mismatch (wrong track id) -> 403; revoked -> 410
	{
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/stream/track/"+minted.Token+"/999.mp3", nil)
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 on mismatched track id, got %d", rec.Code)
		}
	}
	tokens.Revoke(minted.Token)
	{
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/stream/track/"+minted.Token+"/101.mp3", nil)
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusGone {
			t.Fatalf("expected 410 on revoked token, got %d", rec.Code)
		}
	}

	// 4. DRM blocked -> 422
	drmTok, err := tokens.Mint("sonos-1", KindTrack, "102", "m4p")
	if err != nil {
		t.Fatal(err)
	}
	{
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/stream/track/"+drmTok.Token+"/102.m4p", nil)
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("expected 422 for DRM track, got %d", rec.Code)
		}
	}

	// 5. Live MP3 stream headers: no Content-Length, no Accept-Ranges, Cache-Control: no-store
	sess, err := relay.Start(context.Background(), 48000, 2, "s16le", "sonos-1")
	if err != nil {
		t.Fatal(err)
	}
	_ = relay.PushChunk(sess.SessionID, 1, bytes.Repeat([]byte{0x01}, 64))
	ctx, cancel := context.WithCancel(context.Background())
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodHead, "/stream/live/"+sess.Token+".mp3", nil).WithContext(ctx)
	handler.ServeHTTP(rec, req)
	cancel()
	if rec.Code != http.StatusOK {
		t.Fatalf("HEAD live stream expected 200, got %d", rec.Code)
	}
	if rec.Header().Get("Content-Length") != "" {
		t.Fatalf("live stream must omit Content-Length, got %q", rec.Header().Get("Content-Length"))
	}
	if rec.Header().Get("Accept-Ranges") != "" {
		t.Fatalf("live stream must omit Accept-Ranges, got %q", rec.Header().Get("Accept-Ranges"))
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("live stream expected Cache-Control: no-store, got %q", rec.Header().Get("Cache-Control"))
	}

	// 6. High-rate (96 kHz) audio interfaces are accepted and resampled cleanly for Sonos/Cast MP3 compatibility.
	args96 := DefaultFFmpegArgs("ffmpeg", 96000, 2, "s16le", 192)
	argStr := ""
	for i := 0; i+1 < len(args96); i++ {
		argStr += args96[i] + "=" + args96[i+1] + " "
	}
	if !bytes.Contains([]byte(argStr), []byte("-ar=96000")) || !bytes.Contains([]byte(argStr), []byte("-ar=44100")) {
		t.Fatalf("expected 96 kHz input + 44.1 kHz MP3 output resample args, got %v", args96)
	}
	sess96, err := relay.Start(context.Background(), 96000, 2, "s16le", "cast-studio")
	if err != nil {
		t.Fatalf("Start(96000): %v", err)
	}
	if sess96.SampleRate != 96000 {
		t.Fatalf("sess96.SampleRate = %d, want 96000", sess96.SampleRate)
	}
}
