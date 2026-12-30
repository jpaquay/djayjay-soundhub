package stream

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jpaquay/djayjay-soundhub/internal/catalog"
	"github.com/jpaquay/djayjay-soundhub/internal/media"
)

// TrackLookupFn resolves a string track ID from the catalog for stream serving.
type TrackLookupFn func(ctx context.Context, id string) (*catalog.Track, error)

// NewStreamOnlyHandler returns an isolated HTTP handler serving ONLY:
//   - GET|HEAD /stream/track/{token}/{id}.{ext} (hardened 206 Range via ServeMediaContent)
//   - GET|HEAD /stream/live/{token}.mp3 (chunked MP3 ICY stream)
//
// Every other path (/, /api/*, /healthz, etc.) returns JSON 404.
func NewStreamOnlyHandler(
	tokens *TokenStore,
	provider media.Provider,
	lookup TrackLookupFn,
	relay *RelayManager,
) http.Handler {
	return &streamOnlyHandler{
		tokens:   tokens,
		provider: provider,
		lookup:   lookup,
		relay:    relay,
	}
}

type streamOnlyHandler struct {
	tokens   *TokenStore
	provider media.Provider
	lookup   TrackLookupFn
	relay    *RelayManager
}

func (h *streamOnlyHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")

	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		writeStreamJSON(w, r, http.StatusMethodNotAllowed, map[string]string{"error": "method_not_allowed"})
		return
	}

	rawPath := r.URL.RawPath
	if rawPath == "" {
		rawPath = r.URL.Path
	}
	unescaped, err := url.PathUnescape(rawPath)
	if err != nil || hasControlChars(unescaped) {
		writeStreamJSON(w, r, http.StatusNotFound, map[string]string{"error": "not_found"})
		return
	}

	// Strict route matching:
	// 1. /stream/track/{token}/{id}.{ext}
	// 2. /stream/live/{token}.mp3
	parts := strings.Split(unescaped, "/")
	if len(parts) == 5 && parts[0] == "" && parts[1] == "stream" && parts[2] == "track" {
		token := parts[3]
		filename := parts[4]
		dot := strings.LastIndexByte(filename, '.')
		if token != "" && dot > 0 && dot < len(filename)-1 {
			trackID := filename[:dot]
			ext := strings.ToLower(filename[dot+1:])
			if isAlnum(ext) {
				h.serveTrack(w, r, token, trackID, ext)
				return
			}
		}
	}

	if len(parts) == 4 && parts[0] == "" && parts[1] == "stream" && parts[2] == "live" {
		fname := parts[3]
		if len(fname) > 4 && strings.EqualFold(fname[len(fname)-4:], ".mp3") {
			token := fname[:len(fname)-4]
			if token != "" {
				h.serveLive(w, r, token)
				return
			}
		}
	}

	writeStreamJSON(w, r, http.StatusNotFound, map[string]string{"error": "not_found"})
}

func (h *streamOnlyHandler) serveTrack(w http.ResponseWriter, r *http.Request, token, trackID, ext string) {
	if h.tokens == nil {
		writeStreamJSON(w, r, http.StatusForbidden, map[string]string{"error": "forbidden"})
		return
	}
	status, err := h.tokens.Validate(token, KindTrack, trackID, ext)
	if err != nil {
		msg := "forbidden"
		if status == http.StatusGone {
			msg = "token_expired"
		}
		writeStreamJSON(w, r, status, map[string]string{"error": msg})
		return
	}
	h.tokens.Touch(token)

	if h.lookup == nil || h.provider == nil {
		writeStreamJSON(w, r, http.StatusNotFound, map[string]string{"error": "track_not_found"})
		return
	}
	track, err := h.lookup(r.Context(), trackID)
	if err != nil || track == nil {
		writeStreamJSON(w, r, http.StatusNotFound, map[string]string{"error": "track_not_found"})
		return
	}

	rawFmt := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(track.Format)), ".")
	transcode := (ext == "mp3" && rawFmt != "mp3") || strings.EqualFold(track.PlayableReason, "transcode")

	obj, err := h.provider.Resolve(r.Context(), *track, transcode)
	if err != nil {
		switch {
		case errors.Is(err, media.ErrDRMBlocked):
			writeStreamJSON(w, r, http.StatusUnprocessableEntity, map[string]string{"error": "drm_blocked"})
		case errors.Is(err, media.ErrNotFound):
			writeStreamJSON(w, r, http.StatusNotFound, map[string]string{"error": "track_missing"})
		case errors.Is(err, media.ErrDiskFull):
			writeStreamJSON(w, r, http.StatusInsufficientStorage, map[string]string{"error": "cache_disk_full"})
		case errors.Is(err, media.ErrTranscodeUnavailable):
			writeStreamJSON(w, r, http.StatusBadGateway, map[string]string{"error": "transcode_unavailable"})
		case errors.Is(err, media.ErrUnsupported):
			writeStreamJSON(w, r, http.StatusUnprocessableEntity, map[string]string{"error": "unsupported_format"})
		default:
			writeStreamJSON(w, r, http.StatusInternalServerError, map[string]string{"error": "stream_error"})
		}
		return
	}

	rc, err := obj.Open(r.Context())
	if err != nil {
		writeStreamJSON(w, r, http.StatusNotFound, map[string]string{"error": "track_missing"})
		return
	}
	defer func() { _ = rc.Close() }()

	if err := http.NewResponseController(w).SetWriteDeadline(time.Time{}); err != nil {
		// ResponseWriter in unit tests (e.g. httptest.ResponseRecorder) may not support deadlines.
	}

	w.Header().Set("Content-Type", obj.ContentType)
	w.Header().Set("Cache-Control", "private, no-store")
	if obj.ETag != "" {
		w.Header().Set("ETag", obj.ETag)
	}

	name := obj.Path
	if name == "" {
		name = trackID + "." + ext
	}
	ServeMediaContent(w, r, name, obj.ModTime, rc)
}

func (h *streamOnlyHandler) serveLive(w http.ResponseWriter, r *http.Request, token string) {
	if h.tokens == nil {
		writeStreamJSON(w, r, http.StatusForbidden, map[string]string{"error": "forbidden"})
		return
	}
	status, err := h.tokens.Validate(token, KindLive, KindLive, "mp3")
	if err != nil {
		msg := "forbidden"
		if status == http.StatusGone {
			msg = "token_expired"
		}
		writeStreamJSON(w, r, status, map[string]string{"error": msg})
		return
	}
	if h.relay == nil || !h.relay.Status().Active {
		writeStreamJSON(w, r, http.StatusServiceUnavailable, map[string]string{"error": "relay_inactive"})
		return
	}

	preroll, ch, unsub, ok := h.relay.Subscribe(token)
	if !ok {
		writeStreamJSON(w, r, http.StatusServiceUnavailable, map[string]string{"error": "relay_inactive"})
		return
	}
	defer unsub()

	h.tokens.Touch(token)

	_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})

	// Intentionally omit Content-Length and Accept-Ranges for Sonos S1 MP3 radio compatibility.
	w.Header().Set("Content-Type", "audio/mpeg")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("icy-name", "DJayJay SoundHub Live")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)

	if r.Method == http.MethodHead {
		return
	}

	flusher, _ := w.(http.Flusher)
	for _, chunk := range preroll {
		if _, err := w.Write(chunk); err != nil {
			return
		}
	}
	if flusher != nil {
		flusher.Flush()
	}

	ctxDone := r.Context().Done()
	for {
		select {
		case <-ctxDone:
			return
		case chunk, open := <-ch:
			if !open {
				return
			}
			if _, err := w.Write(chunk); err != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
	}
}

func writeStreamJSON(w http.ResponseWriter, r *http.Request, status int, payload any) {
	body, err := json.Marshal(payload)
	if err != nil {
		body = []byte(`{"error":"internal_error"}`)
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}

func hasControlChars(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7F {
			return true
		}
	}
	return false
}

func isAlnum(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')) {
			return false
		}
	}
	return true
}
