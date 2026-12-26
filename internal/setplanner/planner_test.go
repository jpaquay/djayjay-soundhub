package setplanner

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/jpaquay/djayjay-soundhub/internal/catalog"
)

func seedPlannerStore(t *testing.T) *catalog.Store {
	t.Helper()
	ctx := context.Background()
	store, err := catalog.Open(filepath.Join(t.TempDir(), "planner.sqlite"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	tracks := []catalog.Track{
		{Path: "t1.mp3", Title: "Warm Opener", Artist: "A", Genre: "Ambient", DurationMs: 240000, Format: catalog.FormatMP3, PlayableReason: catalog.PlayableNative, BPM: 118, KeyCamelot: "8A", LUFS: -14},
		{Path: "t2.mp3", Title: "Groove Rise", Artist: "B", Genre: "House", DurationMs: 240000, Format: catalog.FormatMP3, PlayableReason: catalog.PlayableNative, BPM: 121, KeyCamelot: "9A", LUFS: -11},
		{Path: "t3.ogg", Title: "Half Time Bridge", Artist: "C", Genre: "Techno", DurationMs: 260000, Format: catalog.FormatOGG, PlayableReason: catalog.PlayableTranscode, BPM: 61, KeyCamelot: "9B", LUFS: -9},
		{Path: "t4.flac", Title: "Peak Anthem", Artist: "D", Genre: "Techno", DurationMs: 300000, Format: catalog.FormatFLAC, PlayableReason: catalog.PlayableNative, BPM: 126, KeyCamelot: "11B", LUFS: -6},
		{Path: "t5.m4p", Title: "Locked FairPlay", Artist: "E", DurationMs: 200000, Format: catalog.FormatM4P, PlayableReason: catalog.PlayableDRMM4P, BPM: 124, KeyCamelot: "8A"},
		{Path: "t6.xyz", Title: "Unsupported Codec", Artist: "F", DurationMs: 200000, Format: "xyz", PlayableReason: catalog.PlayableUnsupported, BPM: 124, KeyCamelot: "8A"},
	}
	if _, err := store.UpsertTracks(ctx, tracks); err != nil {
		t.Fatalf("UpsertTracks: %v", err)
	}
	return store
}

func TestPlanSetSkipsIneligibleAndBuildsHarmonicBridge(t *testing.T) {
	ctx := context.Background()
	store := seedPlannerStore(t)

	resp, err := PlanSet(ctx, store, SetPlanRequest{
		Arc:         ArcHarmonic,
		SeedTrackID: 1,
	})
	if err != nil {
		t.Fatalf("PlanSet: %v", err)
	}
	if len(resp.Skipped) != 2 {
		t.Fatalf("expected 2 skipped tracks (drm_m4p + unsupported), got %+v", resp.Skipped)
	}
	if len(resp.Tracks) != 4 {
		t.Fatalf("expected 4 planned tracks, got %d", len(resp.Tracks))
	}
	if resp.Tracks[0].Track.ID != 1 {
		t.Fatalf("expected seed track 1 first, got %d", resp.Tracks[0].Track.ID)
	}
	if len(resp.Transitions) != 3 {
		t.Fatalf("expected 3 transitions, got %d", len(resp.Transitions))
	}

	// Verify half-time BPM bridge (121 <-> 61) was detected cleanly.
	foundHalfTime := false
	for _, tr := range resp.Transitions {
		if tr.BridgeMode == "half_time" || tr.BridgeMode == "double_time" {
			foundHalfTime = true
		}
		if tr.MixInMs <= 0 || tr.MixOutMs <= 0 {
			t.Fatalf("expected non-zero mix hints on transition %+v", tr)
		}
	}
	if !foundHalfTime {
		t.Fatalf("expected half_time/double_time bridge across 121/61 BPM, got %+v", resp.Transitions)
	}
}

func TestPlanSetEnergyCurves(t *testing.T) {
	ctx := context.Background()
	store := seedPlannerStore(t)

	warm, err := PlanSet(ctx, store, SetPlanRequest{Arc: ArcWarmUp})
	if err != nil {
		t.Fatalf("PlanSet warm_up: %v", err)
	}
	if len(warm.Tracks) != 4 || warm.Tracks[0].Energy > warm.Tracks[len(warm.Tracks)-1].Energy {
		t.Fatalf("warm_up curve did not trend upward: start=%v end=%v",
			warm.Tracks[0].Energy, warm.Tracks[len(warm.Tracks)-1].Energy)
	}

	cool, err := PlanSet(ctx, store, SetPlanRequest{Arc: ArcCooldown})
	if err != nil {
		t.Fatalf("PlanSet cooldown: %v", err)
	}
	if len(cool.Tracks) != 4 || cool.Tracks[0].Energy < cool.Tracks[len(cool.Tracks)-1].Energy {
		t.Fatalf("cooldown curve did not trend downward: start=%v end=%v",
			cool.Tracks[0].Energy, cool.Tracks[len(cool.Tracks)-1].Energy)
	}

	peak, err := PlanSet(ctx, store, SetPlanRequest{Arc: ArcPeak})
	if err != nil {
		t.Fatalf("PlanSet peak: %v", err)
	}
	if peak.Arc != ArcPeak || len(peak.Tracks) != 4 {
		t.Fatalf("unexpected peak response: %+v", peak)
	}
}
