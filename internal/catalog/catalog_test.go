package catalog

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestClassifyFormat(t *testing.T) {
	tests := []struct {
		name       string
		extOrPath  string
		header     []byte
		wantFormat string
		wantReason string
	}{
		{"mp3", "track.mp3", []byte("ID3\x04\x00"), FormatMP3, PlayableNative},
		{"m4a", "song.m4a", []byte("\x00\x00\x00\x18ftypM4A "), FormatM4A, PlayableNative},
		{"mp4_alias", "song.MP4", []byte("\x00\x00\x00\x18ftypisom"), FormatM4A, PlayableNative},
		{"aac", "clip.aac", []byte{0xFF, 0xF1, 0x50, 0x80}, FormatAAC, PlayableNative},
		{"wav", "beat.wav", []byte("RIFF\x24\x00\x00\x00WAVEfmt "), FormatWAV, PlayableNative},
		{"flac", "lossless.flac", []byte("fLaC\x00\x00\x00\x22"), FormatFLAC, PlayableNative},
		{"ogg", "vorbis.ogg", []byte("OggS\x00\x02\x00\x00"), FormatOGG, PlayableTranscode},
		{"opus", "voice.opus", []byte("OggS\x00\x02\x00\x00OpusHead"), FormatOPUS, PlayableTranscode},
		{"aiff", "studio.aif", []byte("FORM\x00\x00\x00\x20AIFF"), FormatAIFF, PlayableTranscode},
		{"wma", "legacy.wma", []byte{0x30, 0x26, 0xB2, 0x75, 0x8E, 0x66, 0xCF, 0x11}, FormatWMA, PlayableTranscode},
		{"m4p_ext", "protected.m4p", nil, FormatM4P, PlayableDRMM4P},
		{"m4a_drms_atom", "disguised.m4a", []byte("\x00\x00\x00\x18ftypM4A \x00\x00\x00\x08moovdrms"), FormatM4P, PlayableDRMM4P},
		{"m4a_sinf_atom", "apple.m4a", []byte("\x00\x00\x00\x18ftypmp42\x00\x00\x00\x08sinf"), FormatM4P, PlayableDRMM4P},
		{"m4p_brand", "unknown", []byte("\x00\x00\x00\x18ftypM4P "), FormatM4P, PlayableDRMM4P},
		{"unsupported", "readme.txt", []byte("hello"), "txt", PlayableUnsupported},
		{"empty", "", nil, "", PlayableUnsupported},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotFmt, gotReason := ClassifyFormat(tc.extOrPath, tc.header)
			if gotFmt != tc.wantFormat || gotReason != tc.wantReason {
				t.Fatalf("ClassifyFormat(%q) = (%q, %q), want (%q, %q)",
					tc.extOrPath, gotFmt, gotReason, tc.wantFormat, tc.wantReason)
			}
		})
	}
}

func TestCamelotCompatibility(t *testing.T) {
	cases := []struct {
		a, b string
		want float64
	}{
		{"8A", "8A", 1.0},
		{"8a", " 8A ", 1.0},
		{"8A", "8B", 0.9},
		{"8B", "8A", 0.9},
		{"8A", "9A", 0.9},
		{"8A", "7A", 0.9},
		{"12A", "1A", 0.9},
		{"1A", "12A", 0.9},
		{"8A", "10A", 0.7},
		{"11B", "1B", 0.7},
		{"8A", "6A", 0.0},
		{"8A", "3B", 0.0},
		{"", "8A", 0.0},
		{"13A", "8A", 0.0},
	}
	for _, tc := range cases {
		got := CamelotCompatibility(tc.a, tc.b)
		if got != tc.want {
			t.Errorf("CamelotCompatibility(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestStoreCRUDAnalysisPeaksCratesAndConcurrency(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "catalog.sqlite")
	store, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	id1, err := store.UpsertTrack(ctx, Track{
		Path:           "trance/adagio.mp3",
		Source:         "local",
		Title:          "Adagio for Strings",
		Artist:         "Tiësto",
		Album:          "Just Be",
		Genre:          "Trance",
		Year:           2004,
		DurationMs:     240000,
		BitrateKbps:    320,
		SampleRate:     44100,
		Format:         FormatMP3,
		PlayableReason: PlayableNative,
		FileSize:       9600000,
		MtimeUnix:      1700000001,
		BPM:            138.0,
		KeyCamelot:     "8A",
	})
	if err != nil {
		t.Fatalf("UpsertTrack 1: %v", err)
	}
	id2, err := store.UpsertTrack(ctx, Track{
		Path:           "house/around_the_world.ogg",
		Source:         "local",
		Title:          "Around the World",
		Artist:         "Daft Punk",
		Album:          "Homework",
		Genre:          "House",
		DurationMs:     420000,
		Format:         FormatOGG,
		PlayableReason: PlayableTranscode,
		FileSize:       8100000,
		MtimeUnix:      1700000002,
		BPM:            121.0,
		KeyCamelot:     "9A",
	})
	if err != nil {
		t.Fatalf("UpsertTrack 2: %v", err)
	}
	id3, err := store.UpsertTrack(ctx, Track{
		Path:           "drm/locked.m4p",
		Source:         "local",
		Title:          "Locked Track",
		Artist:         "Various",
		Format:         FormatM4P,
		PlayableReason: PlayableDRMM4P,
	})
	if err != nil {
		t.Fatalf("UpsertTrack 3: %v", err)
	}

	got1, err := store.GetTrack(ctx, id1)
	if err != nil {
		t.Fatalf("GetTrack: %v", err)
	}
	if got1.Artist != "Tiësto" || got1.KeyCamelot != "8A" {
		t.Fatalf("unexpected GetTrack result: %+v", got1)
	}

	// Diacritic-insensitive FTS5 search ("tiesto" matches "Tiësto").
	res, err := store.Search(ctx, SearchOpts{Query: "tiesto"})
	if err != nil {
		t.Fatalf("Search diacritic: %v", err)
	}
	if res.Total != 1 || res.Tracks[0].ID != id1 {
		t.Fatalf("expected Tiësto match, got %+v", res)
	}

	// Harmonic search from 8A should match both 8A (1.0) and 9A (0.9) sorted by HarmonicScore DESC.
	hRes, err := store.Search(ctx, SearchOpts{HarmonicOf: "8A"})
	if err != nil {
		t.Fatalf("Search harmonic: %v", err)
	}
	if hRes.Total != 2 || hRes.Tracks[0].ID != id1 || hRes.Tracks[0].HarmonicScore != 1.0 || hRes.Tracks[1].ID != id2 || hRes.Tracks[1].HarmonicScore != 0.9 {
		t.Fatalf("unexpected harmonic search: %+v", hRes)
	}

	// Analysis roundtrip + sync to Track.
	err = store.PutAnalysis(ctx, Analysis{
		TrackID:       id2,
		BPM:           122.5,
		KeyCamelot:    "8B",
		KeyConfidence: 0.92,
		LUFS:          -9.4,
		ReplayGainDB:  -4.6,
		CuePointsJSON: `[{"slot":0,"time_ms":32000}]`,
		MixInMs:       16000,
		MixOutMs:      390000,
		Provenance:    "web-analyzer-v1",
	})
	if err != nil {
		t.Fatalf("PutAnalysis: %v", err)
	}
	ana, err := store.GetAnalysis(ctx, id2)
	if err != nil || ana.BPM != 122.5 || ana.KeyCamelot != "8B" {
		t.Fatalf("GetAnalysis: %+v, err=%v", ana, err)
	}
	got2, err := store.GetTrack(ctx, id2)
	if err != nil || got2.BPM != 122.5 || got2.KeyCamelot != "8B" {
		t.Fatalf("expected synced analysis on Track, got %+v (err=%v)", got2, err)
	}

	// Peaks cap (> 256 KiB rejected, valid stored & retrieved).
	if err := store.PutPeaks(ctx, Peaks{TrackID: id1, Peaks: make([]byte, MaxPeaksBytes+1)}); err == nil {
		t.Fatal("expected error when peaks exceed 256 KiB")
	}
	if err := store.PutPeaks(ctx, Peaks{TrackID: id1, SampleRate: 44100, BinsPerSec: 100, DurationMs: 240000, Peaks: []byte{1, 2, 3, 4}}); err != nil {
		t.Fatalf("PutPeaks: %v", err)
	}
	pk, err := store.GetPeaks(ctx, id1)
	if err != nil || len(pk.Peaks) != 4 {
		t.Fatalf("GetPeaks: %+v, err=%v", pk, err)
	}

	// Crates CRUD + Search(CrateID).
	crateID, err := store.SaveCrate(ctx, Crate{Owner: "alice@example.com", Name: "Warmup", TrackIDs: []int64{id2, id1}})
	if err != nil {
		t.Fatalf("SaveCrate: %v", err)
	}
	cRes, err := store.Search(ctx, SearchOpts{CrateID: crateID})
	if err != nil || cRes.Total != 2 || cRes.Tracks[0].ID != id2 || cRes.Tracks[1].ID != id1 {
		t.Fatalf("Crate search order mismatch: %+v, err=%v", cRes, err)
	}
	crates, err := store.ListCrates(ctx, "alice@example.com")
	if err != nil || len(crates) != 1 || len(crates[0].TrackIDs) != 2 {
		t.Fatalf("ListCrates: %+v, err=%v", crates, err)
	}
	if err := store.DeleteCrate(ctx, crateID, "bob@example.com"); err != ErrNotFound {
		t.Fatalf("expected ErrNotFound deleting wrong owner crate, got %v", err)
	}
	if err := store.DeleteCrate(ctx, crateID, "alice@example.com"); err != nil {
		t.Fatalf("DeleteCrate: %v", err)
	}

	// Stats check before prune.
	st, err := store.Stats(ctx)
	if err != nil {
		t.Fatalf("Stats: %v", err)
	}
	if st.TotalTracks != 3 || st.PlayableNative != 1 || st.NeedsTranscode != 1 || st.BlockedDRM != 1 || st.AnalyzedTracks != 2 {
		t.Fatalf("unexpected Stats: %+v", st)
	}

	// PruneMissing removes id3.
	pruned, err := store.PruneMissing(ctx, "local", map[string]struct{}{
		"trance/adagio.mp3":          {},
		"house/around_the_world.ogg": {},
	})
	if err != nil || pruned != 1 {
		t.Fatalf("PruneMissing = (%d, %v), want (1, nil)", pruned, err)
	}
	if _, err := store.GetTrack(ctx, id3); err != ErrNotFound {
		t.Fatalf("expected ErrNotFound after prune, got %v", err)
	}

	// Concurrent reads + writes under -race.
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				if j%2 == 0 {
					_, _ = store.Search(ctx, SearchOpts{Query: "daft"})
				} else {
					_, _ = store.UpsertTrack(ctx, Track{
						Path:   fmt.Sprintf("concurrent/track_%d_%d.mp3", idx, j),
						Source: "local",
						Title:  "Concurrent Beat",
						Artist: "Synth Runner",
					})
				}
			}
		}(g)
	}
	wg.Wait()
}

func seedTracks(t testing.TB, store *Store, total int) {
	t.Helper()
	ctx := context.Background()
	genres := []string{"House", "Techno", "Trance", "Electronic", "Ambient", "Breaks"}
	camelots := []string{"1A", "2A", "3A", "4A", "5A", "6A", "7A", "8A", "9A", "10A", "11A", "12A", "8B", "9B", "10B"}

	batch := make([]Track, 0, total)
	targetSpecial := total / 2
	for i := 0; i < total; i++ {
		artist := fmt.Sprintf("Artist%03d", i%250)
		if i%250 == 0 {
			artist = "Daft Punk"
		} else if i%250 == 1 {
			artist = "Bicep"
		}
		genre := genres[(i/250)%len(genres)]
		cam := camelots[(i/250)%len(camelots)]
		title := fmt.Sprintf("Mix%05d", i)
		if i == targetSpecial {
			artist = "Röyksopp"
			title = "Eple Horizon"
		}
		batch = append(batch, Track{
			Path:           fmt.Sprintf("lib/%02d/t%05d.mp3", i%100, i),
			Source:         "local",
			Title:          title,
			Artist:         artist,
			Album:          fmt.Sprintf("Vol%d", i%50),
			Genre:          genre,
			DurationMs:     210000 + (i%120)*1000,
			BitrateKbps:    320,
			SampleRate:     44100,
			Format:         FormatMP3,
			PlayableReason: PlayableNative,
			BPM:            118.0 + float64(i%20),
			KeyCamelot:     cam,
		})
	}
	if _, err := store.UpsertTracks(ctx, batch); err != nil {
		t.Fatalf("seed UpsertTracks: %v", err)
	}
}

func TestFTS5Latency25kRows(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "bench25k.sqlite")
	store, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	rows := 25000
	if raceDetectorEnabled {
		// Under -race, modernc.org/sqlite VM instrumentation slows bulk 25k FTS5 inserts ~30x;
		// keep -race fast (<10s) with 5,000 rows and verify full 25,000 rows in non-race & benchmark runs.
		rows = 5000
	}
	seedStart := time.Now()
	seedTracks(t, store, rows)
	t.Logf("seeded %d rows + FTS5 in %v (race=%v)", rows, time.Since(seedStart), raceDetectorEnabled)

	// Warm page cache once, then assert every query meets the < 25ms SLA.
	if _, err := store.Search(ctx, SearchOpts{Query: "royksopp", Limit: 50}); err != nil {
		t.Fatalf("warmup Search: %v", err)
	}

	queries := []SearchOpts{
		{Query: "royksopp eple", Limit: 25},
		{Query: "daft punk", BPMMin: 120, BPMMax: 132, HarmonicOf: "8A", Limit: 50},
		{Query: "techno mix00", Limit: 50},
		{Query: "bicep", Format: "mp3", Limit: 50},
	}

	for _, q := range queries {
		start := time.Now()
		res, err := store.Search(ctx, q)
		elapsed := time.Since(start)
		if err != nil {
			t.Fatalf("Search(%+v): %v", q, err)
		}
		if res.Total == 0 {
			t.Fatalf("Search(%+v) returned 0 results", q)
		}
		t.Logf("FTS5 %d-row query=%q total=%d elapsed=%v", rows, q.Query, res.Total, elapsed)
		if !raceDetectorEnabled && elapsed >= 25*time.Millisecond {
			t.Fatalf("FTS5 25k query %q took %v (>= 25ms SLA)", q.Query, elapsed)
		}
	}
}

func BenchmarkFTS5Search25k(b *testing.B) {
	ctx := context.Background()
	dbPath := filepath.Join(b.TempDir(), "bench25k.sqlite")
	store, err := Open(dbPath)
	if err != nil {
		b.Fatalf("Open: %v", err)
	}
	defer store.Close()

	seedTracks(b, store, 25000)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res, err := store.Search(ctx, SearchOpts{
			Query:      "daft",
			HarmonicOf: "8A",
			Limit:      50,
		})
		if err != nil {
			b.Fatalf("Search: %v", err)
		}
		if res.Total == 0 {
			b.Fatal("expected matches")
		}
	}
	b.StopTimer()
	if nsPerOp := b.Elapsed().Nanoseconds() / int64(max(1, b.N)); nsPerOp >= int64(25*time.Millisecond) {
		b.Fatalf("BenchmarkFTS5Search25k exceeded 25ms/op SLA: %v/op", time.Duration(nsPerOp))
	}
}
