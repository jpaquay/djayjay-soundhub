package events

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestBusSnapshotPublishKeepaliveAndClose(t *testing.T) {
	bus := NewBus(2)
	bus.pingInterval = 25 * time.Millisecond

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bus.ServeSSE(w, r, map[string]any{
			"status": map[string]any{"tracks": 42},
		})
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("Content-Type = %q", ct)
	}

	linesCh := make(chan string, 32)
	go func() {
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			linesCh <- sc.Text()
		}
		close(linesCh)
	}()

	var collected []string
	collectUntil := func(substr string) {
		deadline := time.After(2 * time.Second)
		for {
			select {
			case line, ok := <-linesCh:
				if !ok {
					t.Fatalf("stream closed before observing %q; got %v", substr, collected)
				}
				collected = append(collected, line)
				if strings.Contains(strings.Join(collected, "\n"), substr) {
					return
				}
			case <-deadline:
				t.Fatalf("timed out waiting for %q; got %v", substr, collected)
			}
		}
	}

	// 1. Initial snapshot frame with id:.
	collectUntil("id: 1")
	collectUntil("event: status")
	collectUntil(`"tracks":42`)

	// 2. Live published event.
	bus.Publish("outputs", map[string]string{"active": "browser"})
	collectUntil("event: outputs")
	collectUntil(`"active":"browser"`)

	// 3. Keepalive ping frame.
	collectUntil("event: ping")

	// 4. Max clients cap returns 503.
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	req2, _ := http.NewRequestWithContext(ctx2, http.MethodGet, srv.URL, nil)
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()

	// Wait until both clients are registered.
	deadline := time.Now().Add(time.Second)
	for bus.ClientCount() < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	resp3, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp3.Body.Close()
	if resp3.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("3rd client status = %d, want 503", resp3.StatusCode)
	}

	// 5. Close shuts down connected streams cleanly.
	bus.Close()
	for range linesCh {
	}
}

func TestBusWriteTimeoutNotKilledByServer(t *testing.T) {
	bus := NewBus(4)
	bus.pingInterval = 20 * time.Millisecond
	defer bus.Close()

	// Configure a very short http.Server WriteTimeout (30ms) and verify SSE stays alive > 120ms.
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bus.ServeSSE(w, r, nil)
	}))
	srv.Config.WriteTimeout = 30 * time.Millisecond
	srv.Start()
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	time.Sleep(100 * time.Millisecond)
	bus.Publish("warmup", map[string]int{"pct": 100})

	sc := bufio.NewScanner(resp.Body)
	var out strings.Builder
	for sc.Scan() {
		out.WriteString(sc.Text())
		out.WriteByte('\n')
		if strings.Contains(out.String(), "event: warmup") {
			return
		}
	}
	t.Fatalf("expected SSE stream to survive WriteTimeout and receive warmup; got %q", out.String())
}

func TestBusConcurrentPublish(t *testing.T) {
	bus := NewBus(8)
	defer bus.Close()

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				bus.Publish("scan", map[string]int{"worker": id, "i": i})
			}
		}(g)
	}
	wg.Wait()
}
