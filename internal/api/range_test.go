package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAudioAndProxyRangeHardening(t *testing.T) {
	env := newTestEnv(t, nil)

	// Query track file size for Content-Range assertions.
	tr, err := env.store.GetTrack(t.Context(), env.wavID)
	if err != nil {
		t.Fatal(err)
	}
	wantStar := fmt.Sprintf("bytes */%d", tr.FileSize)

	badRanges := []struct {
		name     string
		rangeHdr string
	}{
		{"malformed", "bytes=nope"},
		{"negative_start", "bytes=-10-20"},
		{"inverted", "bytes=100-10"},
		{"overflow", "bytes=0-999999999999999999999999"},
		{"out_of_bounds", fmt.Sprintf("bytes=%d-", tr.FileSize)},
		{"multi_range", "bytes=0-3,8-11"},
		{"suffix_zero", "bytes=-0"},
	}

	for _, tc := range badRanges {
		t.Run("audio_"+tc.name, func(t *testing.T) {
			req, _ := http.NewRequest(http.MethodGet, fmt.Sprintf("%s/api/audio/%d", env.ts.URL, env.wavID), nil)
			req.Header.Set("Range", tc.rangeHdr)
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			if res.StatusCode != http.StatusRequestedRangeNotSatisfiable {
				t.Fatalf("status=%d, want 416 for Range=%q", res.StatusCode, tc.rangeHdr)
			}
			if got := res.Header.Get("Content-Range"); got != wantStar {
				t.Fatalf("Content-Range=%q, want %q", got, wantStar)
			}
		})
	}

	// Verify validatedProxyRange rejects malformed/multi-range before hitting upstream.
	for _, hdr := range []string{"bytes=-10-5", "bytes=10-2", "bytes=0-1,2-3", "bytes=99999999999999999999999-"} {
		req := httptest.NewRequest(http.MethodGet, "/api/sources/audius/stream/abc", nil)
		req.Header.Set("Range", hdr)
		rec := httptest.NewRecorder()
		if _, ok := validatedProxyRange(rec, req); ok {
			t.Fatalf("expected validatedProxyRange to reject %q", hdr)
		}
		if rec.Code != http.StatusRequestedRangeNotSatisfiable || !strings.HasPrefix(rec.Header().Get("Content-Range"), "bytes */") {
			t.Fatalf("unexpected 416 response for %q: code=%d cr=%q", hdr, rec.Code, rec.Header().Get("Content-Range"))
		}
	}
}
