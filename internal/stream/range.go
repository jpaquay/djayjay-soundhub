package stream

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const streamCopyChunkBytes = 32 * 1024

var (
	// ErrRangeInvalid indicates a syntactically malformed, negative, inverted, or overflowing Range header.
	ErrRangeInvalid = errors.New("stream: invalid byte range")
	// ErrRangeMultiUnsupported indicates a multi-range header rejected to bound audio streaming bandwidth/memory.
	ErrRangeMultiUnsupported = errors.New("stream: multi-range requests are not supported")
	// ErrRangeUnsatisfiable indicates a syntactically valid byte range outside the media size.
	ErrRangeUnsatisfiable = errors.New("stream: range not satisfiable")
)

// ParseSingleByteRange validates and resolves an HTTP Range header against size.
// When size < 0, only syntax, single-range, non-negative, ordering, and int64 overflow
// checks are performed (for validating proxied upstream Range headers before knowing length).
// Unknown non-"bytes" range units are ignored per RFC 9110 section 14.1.1 (hasRange=false, err=nil).
func ParseSingleByteRange(rangeHeader string, size int64) (start, end int64, hasRange bool, err error) {
	if rangeHeader == "" {
		return 0, 0, false, nil
	}
	for i := 0; i < len(rangeHeader); i++ {
		c := rangeHeader[i]
		if c < 0x20 || c == 0x7f {
			return 0, 0, false, ErrRangeInvalid
		}
	}
	trimmed := strings.TrimSpace(rangeHeader)
	if trimmed == "" {
		return 0, 0, false, nil
	}

	eq := strings.IndexByte(trimmed, '=')
	if eq < 0 {
		return 0, 0, false, ErrRangeInvalid
	}
	unit := strings.TrimSpace(trimmed[:eq])
	if !strings.EqualFold(unit, "bytes") {
		// Per RFC 9110, servers ignore unrecognized range units and serve the full representation.
		return 0, 0, false, nil
	}

	spec := strings.TrimSpace(trimmed[eq+1:])
	if spec == "" {
		return 0, 0, false, ErrRangeInvalid
	}
	if strings.ContainsRune(spec, ',') {
		return 0, 0, false, ErrRangeMultiUnsupported
	}

	dash := strings.IndexByte(spec, '-')
	if dash < 0 || strings.IndexByte(spec[dash+1:], '-') >= 0 {
		return 0, 0, false, ErrRangeInvalid
	}

	startStr := strings.TrimSpace(spec[:dash])
	endStr := strings.TrimSpace(spec[dash+1:])
	if startStr == "" && endStr == "" {
		return 0, 0, false, ErrRangeInvalid
	}
	if startStr != "" && !isASCIIDigits(startStr) {
		return 0, 0, false, ErrRangeInvalid
	}
	if endStr != "" && !isASCIIDigits(endStr) {
		return 0, 0, false, ErrRangeInvalid
	}

	// Suffix byte-range-spec: bytes=-N
	if startStr == "" {
		suffix, pErr := strconv.ParseInt(endStr, 10, 64)
		if pErr != nil || suffix <= 0 {
			return 0, 0, false, ErrRangeInvalid
		}
		if size < 0 {
			return 0, -1, true, nil
		}
		if size == 0 {
			return 0, 0, false, ErrRangeUnsatisfiable
		}
		if suffix >= size {
			return 0, size - 1, true, nil
		}
		return size - suffix, size - 1, true, nil
	}

	parsedStart, pErr := strconv.ParseInt(startStr, 10, 64)
	if pErr != nil || parsedStart < 0 {
		return 0, 0, false, ErrRangeInvalid
	}

	// Open-ended byte-range-spec: bytes=N-
	if endStr == "" {
		if size < 0 {
			return parsedStart, -1, true, nil
		}
		if size == 0 || parsedStart >= size {
			return 0, 0, false, ErrRangeUnsatisfiable
		}
		return parsedStart, size - 1, true, nil
	}

	// Closed byte-range-spec: bytes=N-M
	parsedEnd, pErr := strconv.ParseInt(endStr, 10, 64)
	if pErr != nil || parsedEnd < 0 || parsedStart > parsedEnd {
		return 0, 0, false, ErrRangeInvalid
	}
	if size < 0 {
		return parsedStart, parsedEnd, true, nil
	}
	if size == 0 || parsedStart >= size {
		return 0, 0, false, ErrRangeUnsatisfiable
	}
	if parsedEnd >= size {
		parsedEnd = size - 1
	}
	return parsedStart, parsedEnd, true, nil
}

// WriteRangeNotSatisfiable writes an RFC 9110 416 response with Content-Range: bytes */<size>
// (or omits size as */* when size < 0).
func WriteRangeNotSatisfiable(w http.ResponseWriter, r *http.Request, size int64) {
	w.Header().Set("Accept-Ranges", "bytes")
	if size >= 0 {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", size))
	} else {
		w.Header().Set("Content-Range", "bytes */*")
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
	if r.Method != http.MethodHead {
		_, _ = w.Write([]byte("range not satisfiable\n"))
	}
}

// ServeMediaContent serves seekable audio content with hardened single-range parsing,
// explicit 416 Content-Range: bytes */<size> responses for malformed/negative/inverted/
// overflowing/out-of-bounds/multi-range requests, and bounded 32 KiB chunk streaming.
func ServeMediaContent(w http.ResponseWriter, r *http.Request, name string, modTime time.Time, content io.ReadSeeker) {
	rawRange := r.Header.Get("Range")
	if rawRange == "" {
		http.ServeContent(w, r, name, modTime, content)
		return
	}

	size, err := content.Seek(0, io.SeekEnd)
	if err != nil || size < 0 {
		http.Error(w, "could not seek media content", http.StatusInternalServerError)
		return
	}
	if _, err := content.Seek(0, io.SeekStart); err != nil {
		http.Error(w, "could not seek media content", http.StatusInternalServerError)
		return
	}

	start, end, hasRange, rangeErr := ParseSingleByteRange(rawRange, size)
	if rangeErr != nil {
		WriteRangeNotSatisfiable(w, r, size)
		return
	}
	if !hasRange {
		// Unknown range unit (e.g. "items=0-5"): ignore Range header and serve full content.
		r2 := r.Clone(r.Context())
		r2.Header.Del("Range")
		http.ServeContent(w, r2, name, modTime, content)
		return
	}

	// Preserve conditional If-Range validation via stdlib when present.
	if r.Header.Get("If-Range") != "" {
		http.ServeContent(w, r, name, modTime, content)
		return
	}

	if _, err := content.Seek(start, io.SeekStart); err != nil {
		http.Error(w, "could not seek media content", http.StatusInternalServerError)
		return
	}

	length := (end - start) + 1
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, size))
	w.Header().Set("Content-Length", strconv.FormatInt(length, 10))
	if !modTime.IsZero() && !modTime.Equal(time.Unix(0, 0)) {
		w.Header().Set("Last-Modified", modTime.UTC().Format(http.TimeFormat))
	}
	w.WriteHeader(http.StatusPartialContent)
	if r.Method == http.MethodHead {
		return
	}

	var buf [streamCopyChunkBytes]byte
	_, _ = io.CopyBuffer(w, io.LimitReader(content, length), buf[:])
}

func isASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
