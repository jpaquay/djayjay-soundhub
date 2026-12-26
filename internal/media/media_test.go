package media

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jpaquay/djayjay-soundhub/internal/catalog"
)

func TestLRUCachePinningAndEviction(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	// Put a stale temp file to verify startup cleanup.
	if err := os.WriteFile(filepath.Join(dir, ".tmp-stale.part"), []byte("junk"), 0o600); err != nil {
		t.Fatal(err)
	}

	cache, err := NewLRUCache(dir, 10) // 10 bytes max
	if err != nil {
		t.Fatalf("NewLRUCache: %v", err)
	}
	defer func() { _ = cache.Close() }()

	if _, err := os.Stat(filepath.Join(dir, ".tmp-stale.part")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected stale temp file to be removed at startup")
	}

	// Pin k1 (active deck), write 6 bytes.
	cache.Pin("k1.mp3")
	if _, err := cache.PutBytes("k1.mp3", []byte("123456")); err != nil {
		t.Fatalf("PutBytes k1: %v", err)
	}

	// Write k2 (4 bytes) -> total 10 bytes, both fit.
	if _, err := cache.PutBytes("k2.mp3", []byte("abcd")); err != nil {
		t.Fatalf("PutBytes k2: %v", err)
	}

	// Write k3 (4 bytes) -> total 14 > 10; k1 is pinned so k2 MUST be evicted, k1 MUST remain!
	if _, err := cache.PutBytes("k3.mp3", []byte("wxyz")); err != nil {
		t.Fatalf("PutBytes k3: %v", err)
	}

	if _, _, _, ok := cache.Get("k1.mp3"); !ok {
		t.Fatalf("pinned entry k1.mp3 was unexpectedly evicted")
	}
	if _, _, _, ok := cache.Get("k2.mp3"); ok {
		t.Fatalf("unpinned LRU entry k2.mp3 should have been evicted")
	}
	if _, _, _, ok := cache.Get("k3.mp3"); !ok {
		t.Fatalf("new entry k3.mp3 should be present")
	}

	// Unpin k1 and write k4 (6 bytes) -> k1 (now older than k3 because we called Get(k3) after Get(k1)) should be evicted.
	cache.Unpin("k1.mp3")
	if _, err := cache.PutBytes("k4.mp3", []byte("012345")); err != nil {
		t.Fatalf("PutBytes k4: %v", err)
	}
	if _, _, _, ok := cache.Get("k1.mp3"); ok {
		t.Fatalf("unpinned k1.mp3 should have been evicted after Unpin")
	}
	if _, _, _, ok := cache.Get("k4.mp3"); !ok {
		t.Fatalf("k4.mp3 should be present")
	}

	stats := cache.Stats()
	if stats.Bytes > 10 {
		t.Fatalf("expected cache bytes <= 10, got %d", stats.Bytes)
	}
	if stats.Evictions < 2 {
		t.Fatalf("expected >= 2 evictions, got %d", stats.Evictions)
	}
}

func TestLocalProviderDRMAndRootConfinement(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	outsideDir := t.TempDir()
	artDir := t.TempDir()

	trackFile := filepath.Join(root, "Artist", "song.mp3")
	if err := os.MkdirAll(filepath.Dir(trackFile), 0o750); err != nil {
		t.Fatal(err)
	}
	audioBytes := []byte("ID3\x04\x00\x00\x00\x00\x00\x00AUDIO_PAYLOAD_BYTES")
	if err := os.WriteFile(trackFile, audioBytes, 0o640); err != nil {
		t.Fatal(err)
	}

	outsideFile := filepath.Join(outsideDir, "secret.mp3")
	if err := os.WriteFile(outsideFile, []byte("SECRET"), 0o640); err != nil {
		t.Fatal(err)
	}
	escapeLink := filepath.Join(root, "escape.mp3")
	if err := os.Symlink(outsideFile, escapeLink); err != nil {
		t.Fatal(err)
	}

	// Write valid SHA-256 art file.
	artBytes := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10}
	sum := sha256.Sum256(artBytes)
	artHash := hex.EncodeToString(sum[:])
	if err := os.WriteFile(filepath.Join(artDir, artHash+".jpg"), artBytes, 0o640); err != nil {
		t.Fatal(err)
	}

	lp, err := NewLocalProvider(LocalConfig{
		Roots:         []string{root},
		ArtDir:        artDir,
		DisableFFmpeg: true,
	})
	if err != nil {
		t.Fatalf("NewLocalProvider: %v", err)
	}
	defer func() { _ = lp.Close() }()

	ctx := context.Background()

	// 1. Valid local track
	obj, err := lp.Resolve(ctx, catalog.Track{
		ID:             1,
		Path:           "Artist/song.mp3",
		Source:         "local",
		Format:         "mp3",
		PlayableReason: "native",
	}, false)
	if err != nil {
		t.Fatalf("Resolve valid track: %v", err)
	}
	rc, err := obj.Open(ctx)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	got, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil || !bytes.Equal(got, audioBytes) {
		t.Fatalf("unexpected audio payload: %v", err)
	}

	// 2. DRM blocked (.m4p / drm_m4p)
	for _, tc := range []catalog.Track{
		{ID: 2, Path: "Artist/locked.m4p", Format: "m4p", PlayableReason: "drm_m4p"},
		{ID: 3, Path: "Artist/song.mp3", Format: "mp3", PlayableReason: "drm_m4p"},
	} {
		if _, err := lp.Resolve(ctx, tc, false); !errors.Is(err, ErrDRMBlocked) {
			t.Fatalf("expected ErrDRMBlocked for %+v, got %v", tc, err)
		}
	}

	// 3. Symlink escape & path traversal blocked by os.OpenRoot + SafeRelPath
	for _, badPath := range []string{"escape.mp3", "../outside/secret.mp3", "/etc/passwd", "-flag.mp3"} {
		if _, err := lp.Resolve(ctx, catalog.Track{
			ID:             4,
			Path:           badPath,
			Format:         "mp3",
			PlayableReason: "native",
		}, false); !errors.Is(err, ErrNotFound) {
			t.Fatalf("expected ErrNotFound for unsafe path %q, got %v", badPath, err)
		}
	}

	// 4. Transcode requested when ffmpeg disabled -> ErrTranscodeUnavailable
	oggFile := filepath.Join(root, "Artist", "track.ogg")
	if err := os.WriteFile(oggFile, []byte("OggS"), 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := lp.Resolve(ctx, catalog.Track{
		ID:             5,
		Path:           "Artist/track.ogg",
		Format:         "ogg",
		PlayableReason: "transcode",
	}, true); !errors.Is(err, ErrTranscodeUnavailable) {
		t.Fatalf("expected ErrTranscodeUnavailable, got %v", err)
	}

	// 5. ReadArt validates SHA-256 hex
	gotArt, mime, err := lp.ReadArt(ctx, artHash)
	if err != nil || mime != "image/jpeg" || !bytes.Equal(gotArt, artBytes) {
		t.Fatalf("ReadArt failed: err=%v mime=%s", err, mime)
	}
	if _, _, err := lp.ReadArt(ctx, "../etc/passwd"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for invalid artHash, got %v", err)
	}
}

type mockGCSClient struct {
	opens atomic.Int64
	data  map[string][]byte
	delay time.Duration
}

func (m *mockGCSClient) StatObject(_ context.Context, _, object string) (int64, time.Time, string, error) {
	b, ok := m.data[object]
	if !ok {
		return 0, time.Time{}, "", ErrNotFound
	}
	return int64(len(b)), time.Unix(1700000000, 0), "audio/mpeg", nil
}

func (m *mockGCSClient) OpenObjectReader(_ context.Context, _, object string) (io.ReadCloser, error) {
	m.opens.Add(1)
	if m.delay > 0 {
		time.Sleep(m.delay)
	}
	b, ok := m.data[object]
	if !ok {
		return nil, ErrNotFound
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

func TestGCSProviderSingleflightAndCompositeRouting(t *testing.T) {
	t.Parallel()
	cacheDir := t.TempDir()
	cache, err := NewLRUCache(cacheDir, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cache.Close() }()

	payload := bytes.Repeat([]byte("GCSAUDIO"), 512)
	mock := &mockGCSClient{
		delay: 40 * time.Millisecond,
		data: map[string][]byte{
			"library/sets/mix.mp3": payload,
		},
	}

	gcsProv, err := NewGCSProvider(GCSConfig{
		Bucket:        "demo-bucket",
		Prefix:        "library",
		Client:        mock,
		Cache:         cache,
		DisableFFmpeg: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	localRoot := t.TempDir()
	if err := os.WriteFile(filepath.Join(localRoot, "local.mp3"), []byte("LOCALAUDIO"), 0o640); err != nil {
		t.Fatal(err)
	}
	localProv, err := NewLocalProvider(LocalConfig{
		Roots:         []string{localRoot},
		DisableFFmpeg: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = localProv.Close() }()

	comp := NewCompositeProvider(localProv, gcsProv)
	caps := comp.Capabilities()
	if !caps.Local || !caps.GCS || caps.Transcode {
		t.Fatalf("unexpected capabilities: %+v", caps)
	}

	ctx := context.Background()
	gcsTrack := catalog.Track{
		ID:             10,
		Path:           "sets/mix.mp3",
		Source:         "gcs",
		Format:         "mp3",
		PlayableReason: "native",
		MtimeUnix:      1700000000,
	}

	// Fire 10 concurrent Resolve calls (simulating concurrent HTTP Range 206 requests).
	const workers = 10
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			obj, err := comp.Resolve(ctx, gcsTrack, false)
			if err != nil {
				errs <- err
				return
			}
			rc, err := obj.Open(ctx)
			if err != nil {
				errs <- err
				return
			}
			b, err := io.ReadAll(rc)
			_ = rc.Close()
			if err != nil || !bytes.Equal(b, payload) {
				errs <- errors.New("payload mismatch")
			}
		}()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Fatalf("concurrent GCS resolve error: %v", e)
	}

	if gotOpens := mock.opens.Load(); gotOpens != 1 {
		t.Fatalf("expected singleflight to deduplicate GCS fetch to 1 open, got %d", gotOpens)
	}

	// Local track routing
	locObj, err := comp.Resolve(ctx, catalog.Track{
		ID:             11,
		Path:           "local.mp3",
		Source:         "local",
		Format:         "mp3",
		PlayableReason: "native",
	}, false)
	if err != nil {
		t.Fatalf("local route error: %v", err)
	}
	rc, err := locObj.Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	lb, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(lb) != "LOCALAUDIO" {
		t.Fatalf("unexpected local content: %q", string(lb))
	}
}
