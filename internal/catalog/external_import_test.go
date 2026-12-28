package catalog

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

func createLegacyExternalCatalogDB(t *testing.T, dbPath string, includeExtra bool) {
	t.Helper()
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	ddl := `
	CREATE TABLE tracks (
		id INTEGER PRIMARY KEY,
		filename TEXT,
		relative_path TEXT,
		full_path TEXT,
		title TEXT,
		artist TEXT,
		album TEXT,
		genre TEXT,
		year INTEGER,
		duration_sec REAL,
		bitrate_kbps INTEGER,
		format TEXT,
		file_size_bytes INTEGER,
		clean_title TEXT,
		clean_artist TEXT,
		duplicate_group TEXT,
		duplicate_count INTEGER,
		duplicate_rank INTEGER,
		is_best_quality INTEGER
	);`
	if _, err := db.Exec(ddl); err != nil {
		t.Fatal(err)
	}

	rows := []struct {
		rel      string
		title    string
		artist   string
		album    string
		genre    string
		year     int
		durSec   float64
		kbps     int
		format   string
		size     int64
		cTitle   string
		cArtist  string
		dupRank  int
		bestQual int
	}{
		{"House/Midnight Pulse.mp3", "", "", "Club Vol 1", "House", 2024, 210.5, 320, "MP3", 8420000, "Midnight Pulse", "Solstice DJ", 1, 1},
		{"House/Midnight Pulse (Low).mp3", "Midnight Pulse", "Solstice DJ", "Club Vol 1", "House", 2024, 210.5, 128, "MP3", 3200000, "Midnight Pulse", "Solstice DJ", 2, 0},
		{"Breaks/Acid Rain.wma", "Acid Rain", "Vector Unit", "Tape", "Breaks", 2005, 180.0, 192, "WMA", 4320000, "Acid Rain", "Vector Unit", 1, 1},
		{"Vault/Locked.m4p", "Locked Tune", "Legacy", "Vault", "Pop", 2006, 200.0, 128, "M4P", 3200000, "Locked Tune", "Legacy", 1, 1},
		{"../escape/secret.mp3", "Bad Path", "Attacker", "", "", 2024, 10.0, 128, "MP3", 1000, "Bad Path", "Attacker", 1, 1},
	}
	if includeExtra {
		rows = append(rows, struct {
			rel      string
			title    string
			artist   string
			album    string
			genre    string
			year     int
			durSec   float64
			kbps     int
			format   string
			size     int64
			cTitle   string
			cArtist  string
			dupRank  int
			bestQual int
		}{"Ambient/Dawn Drift.flac", "Dawn Drift", "Nora", "Mist", "Ambient", 2025, 245.25, 950, "FLAC", 28000000, "Dawn Drift", "Nora", 1, 1})
	}

	stmt, err := db.Prepare(`
		INSERT INTO tracks (
			relative_path, title, artist, album, genre, year,
			duration_sec, bitrate_kbps, format, file_size_bytes,
			clean_title, clean_artist, duplicate_rank, is_best_quality
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`)
	if err != nil {
		t.Fatal(err)
	}
	defer stmt.Close()

	for _, r := range rows {
		if _, err := stmt.Exec(
			r.rel, r.title, r.artist, r.album, r.genre, r.year,
			r.durSec, r.kbps, r.format, r.size,
			r.cTitle, r.cArtist, r.dupRank, r.bestQual,
		); err != nil {
			t.Fatal(err)
		}
	}
}

func TestImportExternalCatalogReadOnlyAndIdempotent(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	extDir := filepath.Join(tmp, "ro_mount")
	if err := os.MkdirAll(extDir, 0o755); err != nil {
		t.Fatal(err)
	}
	extDBPath := filepath.Join(extDir, "music_catalog.sqlite")
	createLegacyExternalCatalogDB(t, extDBPath, true)

	// Simulate Kubernetes read-only directory + file mount (chmod 0444 / 0555).
	if err := os.Chmod(extDBPath, 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(extDir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = os.Chmod(extDir, 0o755)
		_ = os.Chmod(extDBPath, 0o644)
	})

	store, err := Open(filepath.Join(tmp, "djayjay.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	ctx := context.Background()
	rep, err := store.ImportExternalCatalog(ctx, ExternalImportOpts{
		DBPath:          extDBPath,
		Source:          "sftp",
		OnlyBestQuality: true,
	})
	if err != nil {
		t.Fatalf("ImportExternalCatalog error = %v", err)
	}
	// 6 total rows: 1 duplicate (is_best_quality=0 filtered out), 1 unsafe path skipped -> 4 imported.
	if rep.Imported != 4 || rep.Skipped != 1 || rep.Unchanged {
		t.Fatalf("unexpected import report: %+v", rep)
	}

	// Verify FTS5 search, Source='sftp', clean_title fallback, WMA transcode, and M4P DRM gate.
	res, err := store.Search(ctx, SearchOpts{Query: "Midnight", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Tracks) != 1 || res.Tracks[0].Source != "sftp" || res.Tracks[0].Artist != "Solstice DJ" || res.Tracks[0].DurationMs != 210500 {
		t.Fatalf("unexpected Midnight search result: %+v", res.Tracks)
	}

	// Persist DJ analysis on surviving track to verify forced re-import preserves analysis.
	if err := store.PutAnalysis(ctx, Analysis{TrackID: res.Tracks[0].ID, BPM: 124.0, KeyCamelot: "8A"}); err != nil {
		t.Fatal(err)
	}

	wmaRes, err := store.Search(ctx, SearchOpts{Query: "Acid Rain", Limit: 10})
	if err != nil || len(wmaRes.Tracks) != 1 || wmaRes.Tracks[0].PlayableReason != PlayableTranscode {
		t.Fatalf("expected WMA track as transcode, got err=%v tracks=%+v", err, wmaRes)
	}
	m4pRes, err := store.Search(ctx, SearchOpts{Query: "Locked", Limit: 10})
	if err != nil || len(m4pRes.Tracks) != 1 || m4pRes.Tracks[0].PlayableReason != PlayableDRMM4P {
		t.Fatalf("expected M4P track as drm_m4p, got err=%v tracks=%+v", err, m4pRes)
	}

	// Second call without Force skips fast via signature match.
	rep2, err := store.ImportExternalCatalog(ctx, ExternalImportOpts{
		DBPath:          extDBPath,
		Source:          "sftp",
		OnlyBestQuality: true,
	})
	if err != nil || !rep2.Unchanged {
		t.Fatalf("expected fast unchanged skip, got err=%v rep=%+v", err, rep2)
	}

	// Rewrite external catalog without Dawn Drift and force sync -> prunes Dawn Drift, preserves Midnight BPM.
	if err := os.Chmod(extDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(extDBPath, 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(extDBPath)
	createLegacyExternalCatalogDB(t, extDBPath, false)

	rep3, err := store.ImportExternalCatalog(ctx, ExternalImportOpts{
		DBPath:          extDBPath,
		Source:          "sftp",
		OnlyBestQuality: true,
		Force:           true,
	})
	if err != nil {
		t.Fatalf("forced re-import failed: %v", err)
	}
	if rep3.Imported != 3 || rep3.Pruned != 1 {
		t.Fatalf("unexpected forced re-import report: %+v", rep3)
	}

	afterMid, err := store.Search(ctx, SearchOpts{Query: "Midnight", Limit: 5})
	if err != nil || len(afterMid.Tracks) != 1 || afterMid.Tracks[0].BPM != 124.0 {
		t.Fatalf("expected surviving track analysis preserved, got err=%v tracks=%+v", err, afterMid)
	}
}
