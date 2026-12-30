package stream

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jpaquay/djayjay-soundhub/internal/catalog"
	"github.com/jpaquay/djayjay-soundhub/internal/media"
)

func TestParseSingleByteRange(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		header    string
		size      int64
		wantStart int64
		wantEnd   int64
		wantHas   bool
		wantErr   error
	}{
		{name: "empty", header: "", size: 100, wantHas: false},
		{name: "whitespace", header: "   ", size: 100, wantHas: false},
		{name: "closed_valid", header: "bytes=0-9", size: 100, wantStart: 0, wantEnd: 9, wantHas: true},
		{name: "closed_case_insensitive", header: "BYTES=10-19", size: 100, wantStart: 10, wantEnd: 19, wantHas: true},
		{name: "closed_clamped_eof", header: "bytes=90-500", size: 100, wantStart: 90, wantEnd: 99, wantHas: true},
		{name: "open_ended", header: "bytes=25-", size: 100, wantStart: 25, wantEnd: 99, wantHas: true},
		{name: "open_ended_last_byte", header: "bytes=99-", size: 100, wantStart: 99, wantEnd: 99, wantHas: true},
		{name: "open_ended_oob", header: "bytes=100-", size: 100, wantErr: ErrRangeUnsatisfiable},
		{name: "open_ended_far_oob", header: "bytes=999999-", size: 100, wantErr: ErrRangeUnsatisfiable},
		{name: "suffix_valid", header: "bytes=-10", size: 100, wantStart: 90, wantEnd: 99, wantHas: true},
		{name: "suffix_larger_than_size", header: "bytes=-500", size: 100, wantStart: 0, wantEnd: 99, wantHas: true},
		{name: "suffix_zero", header: "bytes=-0", size: 100, wantErr: ErrRangeInvalid},
		{name: "suffix_empty_file", header: "bytes=-5", size: 0, wantErr: ErrRangeUnsatisfiable},
		{name: "closed_empty_file", header: "bytes=0-0", size: 0, wantErr: ErrRangeUnsatisfiable},
		{name: "open_empty_file", header: "bytes=0-", size: 0, wantErr: ErrRangeUnsatisfiable},
		{name: "inverted", header: "bytes=20-10", size: 100, wantErr: ErrRangeInvalid},
		{name: "negative_start", header: "bytes=-10-20", size: 100, wantErr: ErrRangeInvalid},
		{name: "negative_end", header: "bytes=0--5", size: 100, wantErr: ErrRangeInvalid},
		{name: "plus_prefix", header: "bytes=+0-+5", size: 100, wantErr: ErrRangeInvalid},
		{name: "empty_spec", header: "bytes=", size: 100, wantErr: ErrRangeInvalid},
		{name: "dash_only", header: "bytes=-", size: 100, wantErr: ErrRangeInvalid},
		{name: "no_dash", header: "bytes=12", size: 100, wantErr: ErrRangeInvalid},
		{name: "alpha", header: "bytes=abc-def", size: 100, wantErr: ErrRangeInvalid},
		{name: "no_equals", header: "bytes 0-10", size: 100, wantErr: ErrRangeInvalid},
		{name: "ctl_char", header: "bytes=0-5\r\nX: y", size: 100, wantErr: ErrRangeInvalid},
		{name: "overflow_start", header: "bytes=9999999999999999999999999-", size: 100, wantErr: ErrRangeInvalid},
		{name: "overflow_end", header: "bytes=0-9999999999999999999999999", size: 100, wantErr: ErrRangeInvalid},
		{name: "overflow_suffix", header: "bytes=-9999999999999999999999999", size: 100, wantErr: ErrRangeInvalid},
		{name: "multi_range", header: "bytes=0-3,6-9", size: 100, wantErr: ErrRangeMultiUnsupported},
		{name: "multi_range_bomb", header: "bytes=" + strings.Repeat("0-0,", 64) + "0-0", size: 100, wantErr: ErrRangeMultiUnsupported},
		{name: "unknown_unit_ignored", header: "items=0-5", size: 100, wantHas: false},
		{name: "syntax_only_valid", header: "bytes=0-1023", size: -1, wantStart: 0, wantEnd: 1023, wantHas: true},
		{name: "syntax_only_suffix", header: "bytes=-128", size: -1, wantStart: 0, wantEnd: -1, wantHas: true},
		{name: "syntax_only_open", header: "bytes=4096-", size: -1, wantStart: 4096, wantEnd: -1, wantHas: true},
		{name: "syntax_only_multi_rejected", header: "bytes=0-1,2-3", size: -1, wantErr: ErrRangeMultiUnsupported},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			start, end, has, err := ParseSingleByteRange(tc.header, tc.size)
			if err != tc.wantErr {
				t.Fatalf("ParseSingleByteRange(%q, %d) err=%v, want %v", tc.header, tc.size, err, tc.wantErr)
			}
			if err != nil {
				return
			}
			if has != tc.wantHas || start != tc.wantStart || end != tc.wantEnd {
				t.Fatalf("ParseSingleByteRange(%q, %d) = (%d,%d,%v), want (%d,%d,%v)",
					tc.header, tc.size, start, end, has, tc.wantStart, tc.wantEnd, tc.wantHas)
			}
		})
	}
}

func TestStreamHandlerRangeHardening(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	// Payload larger than 32 KiB chunk buffer to verify bounded streaming copy across chunks.
	payload := bytes.Repeat([]byte("0123456789ABCDEF"), 4096) // 65536 bytes
	if err := os.WriteFile(filepath.Join(root, "big.mp3"), payload, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "empty.mp3"), nil, 0o640); err != nil {
		t.Fatal(err)
	}

	lp, err := media.NewLocalProvider(media.LocalConfig{Roots: []string{root}, DisableFFmpeg: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lp.Close() }()

	tokens := NewTokenStore(DefaultTokenConfig())
	lookup := func(_ context.Context, id string) (*catalog.Track, error) {
		switch id {
		case "big":
			return &catalog.Track{ID: 1, Path: "big.mp3", Source: "local", Format: "mp3", PlayableReason: "native"}, nil
		case "empty":
			return &catalog.Track{ID: 2, Path: "empty.mp3", Source: "local", Format: "mp3", PlayableReason: "native"}, nil
		default:
			return nil, nil
		}
	}
	handler := NewStreamOnlyHandler(tokens, lp, lookup, nil)

	bigTok, err := tokens.Mint("spk-1", KindTrack, "big", "mp3")
	if err != nil {
		t.Fatal(err)
	}
	emptyTok, err := tokens.Mint("spk-1", KindTrack, "empty", "mp3")
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name             string
		method           string
		path             string
		rangeHdr         string
		wantCode         int
		wantContentRange string
		wantLen          int
		wantPrefix       string
	}{
		{
			name:             "valid_multichunk_range",
			method:           http.MethodGet,
			path:             "/stream/track/" + bigTok.Token + "/big.mp3",
			rangeHdr:         "bytes=100-50099",
			wantCode:         http.StatusPartialContent,
			wantContentRange: "bytes 100-50099/65536",
			wantLen:          50000,
			wantPrefix:       string(payload[100:112]),
		},
		{
			name:             "head_valid_range",
			method:           http.MethodHead,
			path:             "/stream/track/" + bigTok.Token + "/big.mp3",
			rangeHdr:         "bytes=0-15",
			wantCode:         http.StatusPartialContent,
			wantContentRange: "bytes 0-15/65536",
			wantLen:          0,
		},
		{
			name:             "open_ended_range",
			method:           http.MethodGet,
			path:             "/stream/track/" + bigTok.Token + "/big.mp3",
			rangeHdr:         "bytes=65520-",
			wantCode:         http.StatusPartialContent,
			wantContentRange: "bytes 65520-65535/65536",
			wantLen:          16,
			wantPrefix:       "0123456789AB",
		},
		{
			name:             "suffix_range",
			method:           http.MethodGet,
			path:             "/stream/track/" + bigTok.Token + "/big.mp3",
			rangeHdr:         "bytes=-8",
			wantCode:         http.StatusPartialContent,
			wantContentRange: "bytes 65528-65535/65536",
			wantLen:          8,
			wantPrefix:       "89ABCDEF",
		},
		{
			name:             "clamped_end_past_eof",
			method:           http.MethodGet,
			path:             "/stream/track/" + bigTok.Token + "/big.mp3",
			rangeHdr:         "bytes=65530-999999",
			wantCode:         http.StatusPartialContent,
			wantContentRange: "bytes 65530-65535/65536",
			wantLen:          6,
			wantPrefix:       "ABCDEF",
		},
		{
			name:             "malformed_alpha",
			method:           http.MethodGet,
			path:             "/stream/track/" + bigTok.Token + "/big.mp3",
			rangeHdr:         "bytes=foo-bar",
			wantCode:         http.StatusRequestedRangeNotSatisfiable,
			wantContentRange: "bytes */65536",
		},
		{
			name:             "negative_start",
			method:           http.MethodGet,
			path:             "/stream/track/" + bigTok.Token + "/big.mp3",
			rangeHdr:         "bytes=-10-20",
			wantCode:         http.StatusRequestedRangeNotSatisfiable,
			wantContentRange: "bytes */65536",
		},
		{
			name:             "inverted",
			method:           http.MethodGet,
			path:             "/stream/track/" + bigTok.Token + "/big.mp3",
			rangeHdr:         "bytes=500-100",
			wantCode:         http.StatusRequestedRangeNotSatisfiable,
			wantContentRange: "bytes */65536",
		},
		{
			name:             "overflow",
			method:           http.MethodGet,
			path:             "/stream/track/" + bigTok.Token + "/big.mp3",
			rangeHdr:         "bytes=99999999999999999999999-",
			wantCode:         http.StatusRequestedRangeNotSatisfiable,
			wantContentRange: "bytes */65536",
		},
		{
			name:             "out_of_bounds",
			method:           http.MethodGet,
			path:             "/stream/track/" + bigTok.Token + "/big.mp3",
			rangeHdr:         "bytes=65536-",
			wantCode:         http.StatusRequestedRangeNotSatisfiable,
			wantContentRange: "bytes */65536",
		},
		{
			name:             "multi_range_rejected",
			method:           http.MethodGet,
			path:             "/stream/track/" + bigTok.Token + "/big.mp3",
			rangeHdr:         "bytes=0-15,32-47",
			wantCode:         http.StatusRequestedRangeNotSatisfiable,
			wantContentRange: "bytes */65536",
		},
		{
			name:             "empty_file_range",
			method:           http.MethodGet,
			path:             "/stream/track/" + emptyTok.Token + "/empty.mp3",
			rangeHdr:         "bytes=0-0",
			wantCode:         http.StatusRequestedRangeNotSatisfiable,
			wantContentRange: "bytes */0",
		},
		{
			name:     "unknown_unit_serves_full",
			method:   http.MethodGet,
			path:     "/stream/track/" + bigTok.Token + "/big.mp3",
			rangeHdr: "items=0-10",
			wantCode: http.StatusOK,
			wantLen:  len(payload),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, nil)
			if tc.rangeHdr != "" {
				req.Header.Set("Range", tc.rangeHdr)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != tc.wantCode {
				t.Fatalf("status=%d, want %d (body=%q)", rec.Code, tc.wantCode, rec.Body.String())
			}
			if tc.wantContentRange != "" {
				if got := rec.Header().Get("Content-Range"); got != tc.wantContentRange {
					t.Fatalf("Content-Range=%q, want %q", got, tc.wantContentRange)
				}
			}
			if tc.wantCode == http.StatusPartialContent || tc.wantCode == http.StatusOK {
				body, _ := io.ReadAll(rec.Result().Body)
				if len(body) != tc.wantLen {
					t.Fatalf("body len=%d, want %d", len(body), tc.wantLen)
				}
				if tc.wantPrefix != "" && !strings.HasPrefix(string(body), tc.wantPrefix) {
					t.Fatalf("body prefix=%q, want %q", string(body[:min(len(body), len(tc.wantPrefix))]), tc.wantPrefix)
				}
			}
		})
	}
}

func TestServeMediaContentDirectIfRange(t *testing.T) {
	t.Parallel()
	data := []byte("ABCDEFGHIJKLMNOPQRSTUVWXYZ")
	mod := time.Unix(1700000000, 0).UTC()
	req := httptest.NewRequest(http.MethodGet, "/audio.mp3", nil)
	req.Header.Set("Range", "bytes=0-4")
	req.Header.Set("If-Range", mod.Format(http.TimeFormat))
	rec := httptest.NewRecorder()
	ServeMediaContent(rec, req, "audio.mp3", mod, bytes.NewReader(data))
	if rec.Code != http.StatusPartialContent || rec.Body.String() != "ABCDE" {
		t.Fatalf("If-Range matching got status=%d body=%q", rec.Code, rec.Body.String())
	}
}
