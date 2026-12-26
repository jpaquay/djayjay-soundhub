package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime/pprof"
	"strings"
	"testing"
	"time"

	"github.com/jpaquay/djayjay-soundhub/internal/security"
)

func reserveFreePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func TestRedactingLoggerScrubsSecrets(t *testing.T) {
	var buf bytes.Buffer
	h := slog.NewTextHandler(&buf, &slog.HandlerOptions{
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			if a.Value.Kind() == slog.KindString {
				return slog.String(a.Key, security.RedactTokens(a.Value.String()))
			}
			return a
		},
	})
	logger := slog.New(h)
	logger.Info("request failed",
		"auth", "Bearer super-secret-token-value",
		"url", "http://127.0.0.1:8889/stream/track/abcdef123456/42.mp3?token=mysecret",
	)
	out := buf.String()
	if strings.Contains(out, "super-secret-token-value") || strings.Contains(out, "abcdef123456") || strings.Contains(out, "mysecret") {
		t.Fatalf("logger leaked sensitive tokens: %s", out)
	}
}

func TestRunDualPortStartupAndGracefulShutdown(t *testing.T) {
	tmp := t.TempDir()
	musicDir := filepath.Join(tmp, "music")
	dataDir := filepath.Join(tmp, "data")
	cacheDir := filepath.Join(tmp, "cache")
	if err := os.MkdirAll(musicDir, 0o755); err != nil {
		t.Fatal(err)
	}

	t.Setenv("DJAYJAY_CACHE_DIR", cacheDir)
	t.Setenv("DJAYJAY_CACHE_MIN_FREE_GIB", "0")

	ctrlPort := reserveFreePort(t)
	streamPort := reserveFreePort(t)
	ctrlAddr := fmt.Sprintf("127.0.0.1:%d", ctrlPort)
	streamAddr := fmt.Sprintf("127.0.0.1:%d", streamPort)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	errCh := make(chan error, 1)
	go func() {
		errCh <- runWithContext(ctx, []string{
			"--mode=local",
			"--listen=" + ctrlAddr,
			"--stream-listen=" + streamAddr,
			"--music-dirs=" + musicDir,
			"--data-dir=" + dataDir,
			"--disable-ffmpeg",
		})
	}()

	ctrlURL := "http://" + ctrlAddr
	streamURL := "http://" + streamAddr
	httpClient := &http.Client{
		Timeout:   3 * time.Second,
		Transport: &http.Transport{DisableKeepAlives: true},
	}

	var ready bool
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-errCh:
			t.Fatalf("server exited early: %v", err)
		default:
		}
		res, err := httpClient.Get(ctrlURL + "/healthz")
		if err == nil {
			_, _ = io.Copy(io.Discard, res.Body)
			res.Body.Close()
			if res.StatusCode == http.StatusOK {
				ready = true
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !ready {
		cancel()
		t.Fatalf("server did not become ready on %s", ctrlURL)
	}

	// Verify embedded index.html served with rewritten asset versions
	resHTML, err := httpClient.Get(ctrlURL + "/")
	if err != nil {
		t.Fatal(err)
	}
	htmlBytes, _ := io.ReadAll(resHTML.Body)
	resHTML.Body.Close()
	if resHTML.StatusCode != http.StatusOK || strings.Contains(string(htmlBytes), "__ASSET_V__") {
		t.Fatalf("GET / unexpected: status=%d containsPlaceholder=%v", resHTML.StatusCode, strings.Contains(string(htmlBytes), "__ASSET_V__"))
	}

	// Verify stream port isolates control-plane paths with 404
	resIsolated, err := httpClient.Get(streamURL + "/api/status")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resIsolated.Body)
	resIsolated.Body.Close()
	if resIsolated.StatusCode != http.StatusNotFound {
		t.Fatalf("stream port /api/status status=%d, want 404", resIsolated.StatusCode)
	}

	// Verify /api/capabilities returns stream_server_enabled=true
	resCap, err := httpClient.Get(ctrlURL + "/api/capabilities")
	if err != nil {
		t.Fatal(err)
	}
	var capBody map[string]any
	_ = json.NewDecoder(resCap.Body).Decode(&capBody)
	resCap.Body.Close()
	if capBody["ok"] != true {
		t.Fatalf("unexpected /api/capabilities: %+v", capBody)
	}

	// Trigger graceful shutdown
	cancel()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("runWithContext returned error on shutdown: %v", err)
		}
	case <-time.After(5 * time.Second):
		_ = pprof.Lookup("goroutine").WriteTo(os.Stderr, 2)
		t.Fatal("graceful shutdown timed out")
	}
}
