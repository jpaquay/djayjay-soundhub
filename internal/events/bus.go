package events

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jpaquay/djayjay-soundhub/internal/security"
)

const (
	defaultMaxClients      = 16
	defaultKeepalivePeriod = 15 * time.Second
	clientQueueSize        = 64
)

type sseFrame struct {
	id    int64
	event string
	data  []byte
}

// Bus is a thread-safe, bounded-client SSE broadcast hub.
type Bus struct {
	maxClients   int
	pingInterval time.Duration
	nextID       atomic.Int64

	mu      sync.RWMutex
	clients map[chan sseFrame]struct{}
	closed  bool
	done    chan struct{}
	once    sync.Once
}

// NewBus constructs a new SSE event Bus capped at maxClients concurrent listeners.
func NewBus(maxClients int) *Bus {
	if maxClients <= 0 {
		maxClients = defaultMaxClients
	}
	return &Bus{
		maxClients:   maxClients,
		pingInterval: defaultKeepalivePeriod,
		clients:      make(map[chan sseFrame]struct{}),
		done:         make(chan struct{}),
	}
}

// ClientCount returns the number of currently connected SSE clients.
func (b *Bus) ClientCount() int {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return len(b.clients)
}

// Publish marshals payload to JSON and broadcasts an event frame to all active clients without blocking.
func (b *Bus) Publish(event string, payload any) {
	b.mu.RLock()
	closed := b.closed
	b.mu.RUnlock()
	if closed {
		return
	}

	raw, err := json.Marshal(payload)
	if err != nil {
		raw, _ = json.Marshal(map[string]string{"error": "marshal_failed"})
	}

	frame := sseFrame{
		id:    b.nextID.Add(1),
		event: sanitizeEventName(event),
		data:  raw,
	}

	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.closed {
		return
	}
	for ch := range b.clients {
		select {
		case ch <- frame:
		default:
			// Drop oldest queued frame for slow consumer so publishers never block.
			select {
			case <-ch:
			default:
			}
			select {
			case ch <- frame:
			default:
			}
		}
	}
}

// ServeSSE upgrades w to an SSE stream, emits initialSnapshot frames with monotonic IDs,
// clears the HTTP write deadline, and streams events plus 15s keepalive pings until disconnect or Close.
func (b *Bus) ServeSSE(w http.ResponseWriter, r *http.Request, initialSnapshot map[string]any) {
	ch := make(chan sseFrame, clientQueueSize)

	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		security.WriteJSONError(w, http.StatusServiceUnavailable, "event bus closed")
		return
	}
	if len(b.clients) >= b.maxClients {
		b.mu.Unlock()
		security.WriteJSONError(w, http.StatusServiceUnavailable, "too many active SSE clients")
		return
	}
	b.clients[ch] = struct{}{}
	b.mu.Unlock()

	defer func() {
		b.mu.Lock()
		delete(b.clients, ch)
		b.mu.Unlock()
	}()

	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})

	h := w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-cache, no-store")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	if len(initialSnapshot) > 0 {
		keys := make([]string, 0, len(initialSnapshot))
		for k := range initialSnapshot {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			raw, err := json.Marshal(initialSnapshot[k])
			if err != nil {
				continue
			}
			if err := writeFrame(w, sseFrame{
				id:    b.nextID.Add(1),
				event: sanitizeEventName(k),
				data:  raw,
			}); err != nil {
				return
			}
		}
	} else {
		if _, err := fmt.Fprintf(w, "id: %d\nevent: ping\ndata: {}\n\n", b.nextID.Add(1)); err != nil {
			return
		}
	}
	_ = rc.Flush()

	pingPeriod := b.pingInterval
	if pingPeriod <= 0 {
		pingPeriod = defaultKeepalivePeriod
	}
	ticker := time.NewTicker(pingPeriod)
	defer ticker.Stop()

	ctxDone := r.Context().Done()
	for {
		select {
		case <-ctxDone:
			return
		case <-b.done:
			return
		case frame := <-ch:
			if err := writeFrame(w, frame); err != nil {
				return
			}
			_ = rc.Flush()
		case <-ticker.C:
			pingFrame := sseFrame{
				id:    b.nextID.Add(1),
				event: "ping",
				data:  []byte(`{"keepalive":true}`),
			}
			if err := writeFrame(w, pingFrame); err != nil {
				return
			}
			_ = rc.Flush()
		}
	}
}

// Close shuts down the event bus and disconnects all active SSE listeners.
func (b *Bus) Close() {
	b.once.Do(func() {
		b.mu.Lock()
		b.closed = true
		b.mu.Unlock()
		close(b.done)
	})
}

func writeFrame(w http.ResponseWriter, f sseFrame) error {
	_, err := fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", f.id, f.event, f.data)
	return err
}

func sanitizeEventName(raw string) string {
	clean := strings.TrimSpace(raw)
	clean = strings.NewReplacer("\r", "", "\n", "", ":", "").Replace(clean)
	if clean == "" {
		return "message"
	}
	return clean
}
