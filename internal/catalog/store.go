package catalog

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	_ "modernc.org/sqlite"
)

var memDBCounter atomic.Uint64

const schemaSQL = `
CREATE TABLE IF NOT EXISTS tracks (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	path TEXT NOT NULL,
	source TEXT NOT NULL DEFAULT 'local',
	title TEXT NOT NULL DEFAULT '',
	artist TEXT NOT NULL DEFAULT '',
	album TEXT NOT NULL DEFAULT '',
	genre TEXT NOT NULL DEFAULT '',
	year INTEGER NOT NULL DEFAULT 0,
	duration_ms INTEGER NOT NULL DEFAULT 0,
	bitrate_kbps INTEGER NOT NULL DEFAULT 0,
	sample_rate INTEGER NOT NULL DEFAULT 0,
	format TEXT NOT NULL DEFAULT '',
	playable_reason TEXT NOT NULL DEFAULT 'native',
	file_size INTEGER NOT NULL DEFAULT 0,
	mtime_unix INTEGER NOT NULL DEFAULT 0,
	art_hash TEXT NOT NULL DEFAULT '',
	bpm REAL NOT NULL DEFAULT 0,
	key_camelot TEXT NOT NULL DEFAULT '',
	key_confidence REAL NOT NULL DEFAULT 0,
	lufs_integrated REAL NOT NULL DEFAULT 0,
	replay_gain_db REAL NOT NULL DEFAULT 0,
	cue_points_json TEXT NOT NULL DEFAULT '[]',
	mix_in_ms INTEGER NOT NULL DEFAULT 0,
	mix_out_ms INTEGER NOT NULL DEFAULT 0,
	analysis_provenance TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL DEFAULT (unixepoch()),
	updated_at INTEGER NOT NULL DEFAULT (unixepoch()),
	UNIQUE(source, path)
);
CREATE INDEX IF NOT EXISTS idx_tracks_bpm ON tracks(bpm);
CREATE INDEX IF NOT EXISTS idx_tracks_key ON tracks(key_camelot);

CREATE VIRTUAL TABLE IF NOT EXISTS tracks_fts USING fts5(
	title,
	artist,
	album,
	genre,
	content='tracks',
	content_rowid='id',
	tokenize='unicode61 remove_diacritics 2'
);

CREATE TRIGGER IF NOT EXISTS tracks_ai AFTER INSERT ON tracks BEGIN
	INSERT INTO tracks_fts(rowid, title, artist, album, genre)
	VALUES (new.id, new.title, new.artist, new.album, new.genre);
END;

CREATE TRIGGER IF NOT EXISTS tracks_ad AFTER DELETE ON tracks BEGIN
	INSERT INTO tracks_fts(tracks_fts, rowid, title, artist, album, genre)
	VALUES ('delete', old.id, old.title, old.artist, old.album, old.genre);
END;

CREATE TRIGGER IF NOT EXISTS tracks_au AFTER UPDATE OF title, artist, album, genre ON tracks BEGIN
	INSERT INTO tracks_fts(tracks_fts, rowid, title, artist, album, genre)
	VALUES ('delete', old.id, old.title, old.artist, old.album, old.genre);
	INSERT INTO tracks_fts(rowid, title, artist, album, genre)
	VALUES (new.id, new.title, new.artist, new.album, new.genre);
END;

CREATE TABLE IF NOT EXISTS dj_analysis (
	track_id INTEGER PRIMARY KEY REFERENCES tracks(id) ON DELETE CASCADE,
	bpm REAL NOT NULL DEFAULT 0,
	key_camelot TEXT NOT NULL DEFAULT '',
	key_confidence REAL NOT NULL DEFAULT 0,
	lufs_integrated REAL NOT NULL DEFAULT 0,
	replay_gain_db REAL NOT NULL DEFAULT 0,
	cue_points_json TEXT NOT NULL DEFAULT '[]',
	mix_in_ms INTEGER NOT NULL DEFAULT 0,
	mix_out_ms INTEGER NOT NULL DEFAULT 0,
	provenance TEXT NOT NULL DEFAULT '',
	updated_at INTEGER NOT NULL DEFAULT (unixepoch())
);

CREATE TABLE IF NOT EXISTS dj_peaks (
	track_id INTEGER PRIMARY KEY REFERENCES tracks(id) ON DELETE CASCADE,
	sample_rate INTEGER NOT NULL DEFAULT 44100,
	bins_per_sec REAL NOT NULL DEFAULT 100.0,
	duration_ms INTEGER NOT NULL DEFAULT 0,
	peaks BLOB NOT NULL,
	updated_at INTEGER NOT NULL DEFAULT (unixepoch())
);

CREATE TABLE IF NOT EXISTS crates (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	owner TEXT NOT NULL DEFAULT '',
	name TEXT NOT NULL,
	created_at INTEGER NOT NULL DEFAULT (unixepoch()),
	updated_at INTEGER NOT NULL DEFAULT (unixepoch())
);
CREATE INDEX IF NOT EXISTS idx_crates_owner ON crates(owner);

CREATE TABLE IF NOT EXISTS crate_tracks (
	crate_id INTEGER NOT NULL REFERENCES crates(id) ON DELETE CASCADE,
	track_id INTEGER NOT NULL REFERENCES tracks(id) ON DELETE CASCADE,
	position INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (crate_id, track_id)
);
CREATE INDEX IF NOT EXISTS idx_crate_tracks_pos ON crate_tracks(crate_id, position);

CREATE TABLE IF NOT EXISTS catalog_meta (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
`

// Store manages the SQLite WAL + FTS5 music catalog, DJ analysis, waveform peaks, and crates.
type Store struct {
	db      *sql.DB
	writeMu sync.Mutex
}

// Open opens or initializes the SQLite catalog database at dbPath in WAL mode
// with busy_timeout=5000, foreign_keys=ON, and connection pooling (4 open/idle).
func Open(dbPath string) (*Store, error) {
	if strings.TrimSpace(dbPath) == "" {
		return nil, errors.New("catalog: dbPath must not be empty")
	}

	var dsn string
	isMem := dbPath == ":memory:" || strings.HasPrefix(dbPath, "file::memory:")
	if isMem {
		id := memDBCounter.Add(1)
		dsn = fmt.Sprintf(
			"file:djayjay_mem_%d?mode=memory&cache=shared&_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)&_pragma=temp_store(MEMORY)",
			id,
		)
	} else {
		dir := filepath.Dir(dbPath)
		if dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, fmt.Errorf("catalog: create db dir: %w", err)
			}
		}
		absPath, err := filepath.Abs(dbPath)
		if err != nil {
			return nil, fmt.Errorf("catalog: resolve db path: %w", err)
		}
		u := url.URL{Scheme: "file", Path: absPath}
		q := u.Query()
		q.Add("_pragma", "journal_mode(WAL)")
		q.Add("_pragma", "busy_timeout(5000)")
		q.Add("_pragma", "foreign_keys(ON)")
		q.Add("_pragma", "synchronous(NORMAL)")
		q.Add("_pragma", "temp_store(MEMORY)")
		q.Add("_pragma", "mmap_size(67108864)")
		q.Add("_pragma", "cache_size(-32000)")
		u.RawQuery = q.Encode()
		dsn = u.String()
	}

	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("catalog: open sqlite: %w", err)
	}
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(4)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("catalog: ping sqlite: %w", err)
	}
	if _, err := db.ExecContext(ctx, schemaSQL); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("catalog: init schema: %w", err)
	}

	return &Store{db: db}, nil
}

// Close closes the underlying SQLite database pool.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

func normalizeTrackForWrite(t *Track) {
	if t.Source == "" {
		t.Source = "local"
	}
	if t.Format == "" || t.PlayableReason == "" {
		fmtName, reason := ClassifyFormat(t.Path, nil)
		if t.Format == "" {
			t.Format = fmtName
		}
		if t.PlayableReason == "" {
			t.PlayableReason = reason
		}
	} else {
		t.Format = normalizeExt(t.Format)
	}
	if t.CuePointsJSON == "" {
		t.CuePointsJSON = "[]"
	}
	if t.KeyCamelot != "" {
		if n, m, ok := ParseCamelot(t.KeyCamelot); ok {
			t.KeyCamelot = strconv.Itoa(n) + string(m)
		}
	}
}

const upsertTrackSQL = `
INSERT INTO tracks (
	path, source, title, artist, album, genre, year,
	duration_ms, bitrate_kbps, sample_rate, format, playable_reason,
	file_size, mtime_unix, art_hash,
	bpm, key_camelot, key_confidence, lufs_integrated, replay_gain_db,
	cue_points_json, mix_in_ms, mix_out_ms, analysis_provenance, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, unixepoch())
ON CONFLICT(source, path) DO UPDATE SET
	title = excluded.title,
	artist = excluded.artist,
	album = excluded.album,
	genre = excluded.genre,
	year = excluded.year,
	duration_ms = excluded.duration_ms,
	bitrate_kbps = excluded.bitrate_kbps,
	sample_rate = excluded.sample_rate,
	format = excluded.format,
	playable_reason = excluded.playable_reason,
	file_size = excluded.file_size,
	mtime_unix = excluded.mtime_unix,
	art_hash = CASE WHEN excluded.art_hash != '' THEN excluded.art_hash ELSE tracks.art_hash END,
	bpm = CASE WHEN tracks.bpm > 0 THEN tracks.bpm ELSE excluded.bpm END,
	key_camelot = CASE WHEN tracks.key_camelot != '' THEN tracks.key_camelot ELSE excluded.key_camelot END,
	key_confidence = CASE WHEN tracks.key_confidence > 0 THEN tracks.key_confidence ELSE excluded.key_confidence END,
	lufs_integrated = CASE WHEN tracks.lufs_integrated != 0 THEN tracks.lufs_integrated ELSE excluded.lufs_integrated END,
	replay_gain_db = CASE WHEN tracks.replay_gain_db != 0 THEN tracks.replay_gain_db ELSE excluded.replay_gain_db END,
	cue_points_json = CASE WHEN tracks.cue_points_json != '[]' AND tracks.cue_points_json != '' THEN tracks.cue_points_json ELSE excluded.cue_points_json END,
	mix_in_ms = CASE WHEN tracks.mix_in_ms > 0 THEN tracks.mix_in_ms ELSE excluded.mix_in_ms END,
	mix_out_ms = CASE WHEN tracks.mix_out_ms > 0 THEN tracks.mix_out_ms ELSE excluded.mix_out_ms END,
	analysis_provenance = CASE WHEN tracks.analysis_provenance != '' THEN tracks.analysis_provenance ELSE excluded.analysis_provenance END,
	updated_at = unixepoch()
RETURNING id
`

// UpsertTrack inserts or updates a track keyed by (source, path) and returns its row ID.
func (s *Store) UpsertTrack(ctx context.Context, t Track) (int64, error) {
	normalizeTrackForWrite(&t)
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	var id int64
	err := s.db.QueryRowContext(ctx, upsertTrackSQL,
		t.Path, t.Source, t.Title, t.Artist, t.Album, t.Genre, t.Year,
		t.DurationMs, t.BitrateKbps, t.SampleRate, t.Format, t.PlayableReason,
		t.FileSize, t.MtimeUnix, t.ArtHash,
		t.BPM, t.KeyCamelot, t.KeyConfidence, t.LUFS, t.ReplayGainDB,
		t.CuePointsJSON, t.MixInMs, t.MixOutMs, t.AnalysisProvenance,
	).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("catalog: upsert track: %w", err)
	}
	return id, nil
}

const upsertTrackConflictSuffix = `
ON CONFLICT(source, path) DO UPDATE SET
	title = excluded.title,
	artist = excluded.artist,
	album = excluded.album,
	genre = excluded.genre,
	year = excluded.year,
	duration_ms = excluded.duration_ms,
	bitrate_kbps = excluded.bitrate_kbps,
	sample_rate = excluded.sample_rate,
	format = excluded.format,
	playable_reason = excluded.playable_reason,
	file_size = excluded.file_size,
	mtime_unix = excluded.mtime_unix,
	art_hash = CASE WHEN excluded.art_hash != '' THEN excluded.art_hash ELSE tracks.art_hash END,
	bpm = CASE WHEN tracks.bpm > 0 THEN tracks.bpm ELSE excluded.bpm END,
	key_camelot = CASE WHEN tracks.key_camelot != '' THEN tracks.key_camelot ELSE excluded.key_camelot END,
	key_confidence = CASE WHEN tracks.key_confidence > 0 THEN tracks.key_confidence ELSE excluded.key_confidence END,
	lufs_integrated = CASE WHEN tracks.lufs_integrated != 0 THEN tracks.lufs_integrated ELSE excluded.lufs_integrated END,
	replay_gain_db = CASE WHEN tracks.replay_gain_db != 0 THEN tracks.replay_gain_db ELSE excluded.replay_gain_db END,
	cue_points_json = CASE WHEN tracks.cue_points_json != '[]' AND tracks.cue_points_json != '' THEN tracks.cue_points_json ELSE excluded.cue_points_json END,
	mix_in_ms = CASE WHEN tracks.mix_in_ms > 0 THEN tracks.mix_in_ms ELSE excluded.mix_in_ms END,
	mix_out_ms = CASE WHEN tracks.mix_out_ms > 0 THEN tracks.mix_out_ms ELSE excluded.mix_out_ms END,
	analysis_provenance = CASE WHEN tracks.analysis_provenance != '' THEN tracks.analysis_provenance ELSE excluded.analysis_provenance END,
	updated_at = unixepoch()
`

// UpsertTracks inserts or updates multiple tracks inside a single transaction
// using multi-row INSERT batches to minimize driver/VM overhead.
func (s *Store) UpsertTracks(ctx context.Context, tracks []Track) (int, error) {
	if len(tracks) == 0 {
		return 0, nil
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("catalog: begin upsert batch: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	const colsSQL = `INSERT INTO tracks (
	path, source, title, artist, album, genre, year,
	duration_ms, bitrate_kbps, sample_rate, format, playable_reason,
	file_size, mtime_unix, art_hash,
	bpm, key_camelot, key_confidence, lufs_integrated, replay_gain_db,
	cue_points_json, mix_in_ms, mix_out_ms, analysis_provenance, updated_at
) VALUES `
	const rowTuple = `(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, unixepoch())`
	const chunkRows = 200 // 200 * 24 = 4800 SQL parameters (< 32766 SQLite limit)

	// Prepare the full-chunk statement once for the hot loop.
	var fullStmt *sql.Stmt
	if len(tracks) >= chunkRows {
		fullSQL := colsSQL + strings.Repeat(rowTuple+",", chunkRows-1) + rowTuple + upsertTrackConflictSuffix
		fullStmt, err = tx.PrepareContext(ctx, fullSQL)
		if err != nil {
			return 0, fmt.Errorf("catalog: prepare multi-row upsert: %w", err)
		}
		defer fullStmt.Close()
	}

	args := make([]any, 0, chunkRows*24)
	count := 0
	for i := 0; i < len(tracks); i += chunkRows {
		end := i + chunkRows
		if end > len(tracks) {
			end = len(tracks)
		}
		n := end - i
		args = args[:0]
		for j := i; j < end; j++ {
			t := tracks[j]
			normalizeTrackForWrite(&t)
			args = append(args,
				t.Path, t.Source, t.Title, t.Artist, t.Album, t.Genre, int64(t.Year),
				int64(t.DurationMs), int64(t.BitrateKbps), int64(t.SampleRate), t.Format, t.PlayableReason,
				t.FileSize, t.MtimeUnix, t.ArtHash,
				t.BPM, t.KeyCamelot, t.KeyConfidence, t.LUFS, t.ReplayGainDB,
				t.CuePointsJSON, int64(t.MixInMs), int64(t.MixOutMs), t.AnalysisProvenance,
			)
		}
		if n == chunkRows && fullStmt != nil {
			if _, err := fullStmt.ExecContext(ctx, args...); err != nil {
				return count, fmt.Errorf("catalog: exec multi-row upsert: %w", err)
			}
		} else {
			tailSQL := colsSQL + strings.Repeat(rowTuple+",", n-1) + rowTuple + upsertTrackConflictSuffix
			if _, err := tx.ExecContext(ctx, tailSQL, args...); err != nil {
				return count, fmt.Errorf("catalog: exec tail upsert: %w", err)
			}
		}
		count += n
	}

	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("catalog: commit upsert batch: %w", err)
	}
	return count, nil
}

// OptimizeFTS merges FTS5 b-tree segments for optimal query latency after bulk imports.
func (s *Store) OptimizeFTS(ctx context.Context) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err := s.db.ExecContext(ctx, `INSERT INTO tracks_fts(tracks_fts) VALUES('optimize')`)
	return err
}

// ListTrackSignatures returns existing path -> TrackSig entries for incremental scanning.
func (s *Store) ListTrackSignatures(ctx context.Context, source string) (map[string]TrackSig, error) {
	if source == "" {
		source = "local"
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT path, id, file_size, mtime_unix, art_hash FROM tracks WHERE source = ?`,
		source,
	)
	if err != nil {
		return nil, fmt.Errorf("catalog: list track signatures: %w", err)
	}
	defer rows.Close()

	out := make(map[string]TrackSig)
	for rows.Next() {
		var path string
		var sig TrackSig
		if err := rows.Scan(&path, &sig.ID, &sig.FileSize, &sig.MtimeUnix, &sig.ArtHash); err != nil {
			return nil, fmt.Errorf("catalog: scan track signature: %w", err)
		}
		out[path] = sig
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("catalog: iterate track signatures: %w", err)
	}
	return out, nil
}

// PruneMissing removes any tracks for source whose Path is absent from seenPaths.
func (s *Store) PruneMissing(ctx context.Context, source string, seenPaths map[string]struct{}) (int, error) {
	if source == "" {
		source = "local"
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("catalog: begin prune: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.QueryContext(ctx, `SELECT id, path FROM tracks WHERE source = ?`, source)
	if err != nil {
		return 0, fmt.Errorf("catalog: query prune candidates: %w", err)
	}
	var toDelete []int64
	for rows.Next() {
		var id int64
		var p string
		if err := rows.Scan(&id, &p); err != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("catalog: scan prune row: %w", err)
		}
		if _, ok := seenPaths[p]; !ok {
			toDelete = append(toDelete, id)
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, fmt.Errorf("catalog: iterate prune rows: %w", err)
	}
	_ = rows.Close()

	const chunkSize = 500
	deleted := 0
	for i := 0; i < len(toDelete); i += chunkSize {
		end := i + chunkSize
		if end > len(toDelete) {
			end = len(toDelete)
		}
		chunk := toDelete[i:end]
		placeholders := strings.Repeat("?,", len(chunk)-1) + "?"
		args := make([]any, len(chunk))
		for j, id := range chunk {
			args[j] = id
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM tracks WHERE id IN (`+placeholders+`)`, args...)
		if err != nil {
			return deleted, fmt.Errorf("catalog: delete pruned tracks: %w", err)
		}
		n, _ := res.RowsAffected()
		deleted += int(n)
	}

	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("catalog: commit prune: %w", err)
	}
	return deleted, nil
}

const selectTrackCols = `
	t.id, t.path, t.source, t.title, t.artist, t.album, t.genre, t.year,
	t.duration_ms, t.bitrate_kbps, t.sample_rate, t.format, t.playable_reason,
	t.file_size, t.mtime_unix, t.art_hash,
	COALESCE(NULLIF(a.bpm, 0), t.bpm),
	COALESCE(NULLIF(a.key_camelot, ''), t.key_camelot),
	COALESCE(NULLIF(a.key_confidence, 0), t.key_confidence),
	COALESCE(NULLIF(a.lufs_integrated, 0), t.lufs_integrated),
	COALESCE(NULLIF(a.replay_gain_db, 0), t.replay_gain_db),
	CASE WHEN a.cue_points_json IS NOT NULL AND a.cue_points_json != '' AND a.cue_points_json != '[]'
	     THEN a.cue_points_json ELSE t.cue_points_json END,
	COALESCE(NULLIF(a.mix_in_ms, 0), t.mix_in_ms),
	COALESCE(NULLIF(a.mix_out_ms, 0), t.mix_out_ms),
	COALESCE(NULLIF(a.provenance, ''), t.analysis_provenance)
`

func scanTrack(row interface{ Scan(dest ...any) error }) (Track, error) {
	var t Track
	err := row.Scan(
		&t.ID, &t.Path, &t.Source, &t.Title, &t.Artist, &t.Album, &t.Genre, &t.Year,
		&t.DurationMs, &t.BitrateKbps, &t.SampleRate, &t.Format, &t.PlayableReason,
		&t.FileSize, &t.MtimeUnix, &t.ArtHash,
		&t.BPM, &t.KeyCamelot, &t.KeyConfidence, &t.LUFS, &t.ReplayGainDB,
		&t.CuePointsJSON, &t.MixInMs, &t.MixOutMs, &t.AnalysisProvenance,
	)
	return t, err
}

// GetTrack fetches a single track by ID, returning ErrNotFound if absent.
func (s *Store) GetTrack(ctx context.Context, id int64) (*Track, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+selectTrackCols+` FROM tracks t LEFT JOIN dj_analysis a ON a.track_id = t.id WHERE t.id = ?`,
		id,
	)
	t, err := scanTrack(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("catalog: get track %d: %w", id, err)
	}
	return &t, nil
}

// buildFTSQuery extracts Unicode alphanumeric tokens and formats a safe FTS5
// prefix AND query: `"tok1"* "tok2"*`. Returns "" if no indexable tokens exist.
func buildFTSQuery(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	var tokens []string
	seen := make(map[string]struct{})
	var cur strings.Builder

	flush := func() {
		if cur.Len() == 0 {
			return
		}
		tok := strings.ToLower(cur.String())
		cur.Reset()
		if _, exists := seen[tok]; exists {
			return
		}
		seen[tok] = struct{}{}
		escaped := strings.ReplaceAll(tok, `"`, `""`)
		tokens = append(tokens, `"`+escaped+`"*`)
	}

	for _, r := range raw {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			cur.WriteRune(r)
		} else {
			flush()
			if len(tokens) >= 12 {
				break
			}
		}
	}
	if len(tokens) < 12 {
		flush()
	}
	return strings.Join(tokens, " ")
}

func escapeLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + r.Replace(s) + "%"
}

// Search queries tracks using FTS5 prefix search (with LIKE fallback for symbol-only
// queries), numeric/Camelot/crate filters, and harmonic compatibility scoring.
func (s *Store) Search(ctx context.Context, opts SearchOpts) (*SearchResult, error) {
	start := time.Now()

	limit := opts.Limit
	if limit <= 0 {
		limit = 50
	} else if limit > 2000 {
		limit = 2000
	}
	offset := opts.Offset
	if offset < 0 {
		offset = 0
	}

	var fromSQL string
	var joins []string
	var where []string
	var args []any

	ftsQuery := buildFTSQuery(opts.Query)
	usingFTS := false
	if ftsQuery != "" {
		usingFTS = true
		fromSQL = ` FROM tracks_fts JOIN tracks t ON t.id = tracks_fts.rowid`
		where = append(where, `tracks_fts MATCH ?`)
		args = append(args, ftsQuery)
	} else {
		fromSQL = ` FROM tracks t`
		if trimmed := strings.TrimSpace(opts.Query); trimmed != "" {
			pat := escapeLike(trimmed)
			where = append(where, `(t.title LIKE ? ESCAPE '\' OR t.artist LIKE ? ESCAPE '\' OR t.album LIKE ? ESCAPE '\' OR t.genre LIKE ? ESCAPE '\')`)
			args = append(args, pat, pat, pat, pat)
		}
	}

	if opts.CrateID > 0 {
		joins = append(joins, `JOIN crate_tracks ct ON ct.track_id = t.id AND ct.crate_id = ?`)
		args = append(args, opts.CrateID)
	}

	if opts.BPMMin > 0 {
		where = append(where, `t.bpm >= ?`)
		args = append(args, opts.BPMMin)
	}
	if opts.BPMMax > 0 {
		where = append(where, `t.bpm <= ?`)
		args = append(args, opts.BPMMax)
	}
	if opts.KeyCamelot != "" {
		if n, m, ok := ParseCamelot(opts.KeyCamelot); ok {
			where = append(where, `t.key_camelot = ?`)
			args = append(args, strconv.Itoa(n)+string(m))
		} else {
			where = append(where, `1 = 0`)
		}
	}

	var compatMap map[string]float64
	if opts.HarmonicOf != "" {
		compatMap = CompatibleCamelotKeys(opts.HarmonicOf)
		if len(compatMap) == 0 {
			where = append(where, `1 = 0`)
		} else {
			keys := make([]string, 0, len(compatMap))
			for k := range compatMap {
				keys = append(keys, k)
			}
			placeholders := strings.Repeat("?,", len(keys)-1) + "?"
			where = append(where, `t.key_camelot IN (`+placeholders+`)`)
			for _, k := range keys {
				args = append(args, k)
			}
		}
	}

	if opts.Format != "" {
		where = append(where, `t.format = ?`)
		args = append(args, normalizeExt(opts.Format))
	}

	joinSQL := ""
	if len(joins) > 0 {
		joinSQL = " " + strings.Join(joins, " ")
	}
	whereSQL := ""
	if len(where) > 0 {
		whereSQL = " WHERE " + strings.Join(where, " AND ")
	}

	var querySQL string
	var queryArgs []any
	effectiveSort := resolvedSortKey(opts, usingFTS, compatMap)
	needBM25 := usingFTS && (effectiveSort == "relevance" || effectiveSort == "bm25")
	orderSQL := buildSearchOrder(opts, usingFTS, compatMap, "m._rank")

	if needBM25 {
		// Check match count first only when using bm25 so ultra-broad (>2000 hit) queries
		// skip O(N) bm25 scoring while preserving sub-5ms FTS5 speed.
		var preTotal int
		countSQL := `SELECT COUNT(*)` + fromSQL + joinSQL + whereSQL
		if err := s.db.QueryRowContext(ctx, countSQL, args...).Scan(&preTotal); err != nil {
			return nil, fmt.Errorf("catalog: search count: %w", err)
		}
		if preTotal == 0 || offset >= preTotal {
			return &SearchResult{
				Tracks:    []Track{},
				Total:     preTotal,
				ElapsedMs: float64(time.Since(start).Microseconds()) / 1000.0,
			}, nil
		}
		if preTotal <= 2000 {
			querySQL = `WITH matched AS (
				SELECT t.id AS id, bm25(tracks_fts) AS _rank` +
				fromSQL + joinSQL + whereSQL + `
				ORDER BY _rank, t.id ASC
				LIMIT ? OFFSET ?
			)
			SELECT ?, ` + selectTrackCols + `
			FROM matched m
			JOIN tracks t ON t.id = m.id
			LEFT JOIN dj_analysis a ON a.track_id = t.id
			ORDER BY m._rank, t.id ASC`
			queryArgs = append(append([]any(nil), args...), limit, offset, preTotal)
		} else {
			querySQL = `SELECT ?, ` + selectTrackCols +
				fromSQL + ` LEFT JOIN dj_analysis a ON a.track_id = t.id` +
				joinSQL + whereSQL + ` ORDER BY t.id ASC LIMIT ? OFFSET ?`
			queryArgs = append([]any{preTotal}, args...)
			queryArgs = append(queryArgs, limit, offset)
		}
	} else {
		querySQL = `SELECT COUNT(*) OVER() AS _total, ` + selectTrackCols +
			fromSQL + ` LEFT JOIN dj_analysis a ON a.track_id = t.id` +
			joinSQL + whereSQL + orderSQL + ` LIMIT ? OFFSET ?`
		queryArgs = append(append([]any(nil), args...), limit, offset)
	}

	rows, err := s.db.QueryContext(ctx, querySQL, queryArgs...)
	if err != nil {
		return nil, fmt.Errorf("catalog: search rows: %w", err)
	}
	defer rows.Close()

	total := 0
	tracks := make([]Track, 0, min(limit, 64))
	for rows.Next() {
		var t Track
		if err := rows.Scan(
			&total,
			&t.ID, &t.Path, &t.Source, &t.Title, &t.Artist, &t.Album, &t.Genre, &t.Year,
			&t.DurationMs, &t.BitrateKbps, &t.SampleRate, &t.Format, &t.PlayableReason,
			&t.FileSize, &t.MtimeUnix, &t.ArtHash,
			&t.BPM, &t.KeyCamelot, &t.KeyConfidence, &t.LUFS, &t.ReplayGainDB,
			&t.CuePointsJSON, &t.MixInMs, &t.MixOutMs, &t.AnalysisProvenance,
		); err != nil {
			return nil, fmt.Errorf("catalog: scan search track: %w", err)
		}
		if len(compatMap) > 0 {
			t.HarmonicScore = compatMap[t.KeyCamelot]
		}
		tracks = append(tracks, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("catalog: iterate search rows: %w", err)
	}

	// If offset > 0 skipped past the end, fetch accurate total count.
	if !needBM25 && len(tracks) == 0 && offset > 0 {
		countSQL := `SELECT COUNT(*)` + fromSQL + joinSQL + whereSQL
		if err := s.db.QueryRowContext(ctx, countSQL, args...).Scan(&total); err != nil {
			return nil, fmt.Errorf("catalog: search count: %w", err)
		}
	}

	return &SearchResult{
		Tracks:    tracks,
		Total:     total,
		ElapsedMs: float64(time.Since(start).Microseconds()) / 1000.0,
	}, nil
}

func resolvedSortKey(opts SearchOpts, usingFTS bool, compatMap map[string]float64) string {
	sortKey := strings.ToLower(strings.TrimSpace(opts.Sort))
	if sortKey == "" {
		switch {
		case len(compatMap) > 0:
			return "harmonic"
		case opts.CrateID > 0:
			return "crate"
		case usingFTS:
			return "relevance"
		default:
			return "artist"
		}
	}
	return sortKey
}

func buildSearchOrder(opts SearchOpts, usingFTS bool, compatMap map[string]float64, rankExpr string) string {
	sortKey := resolvedSortKey(opts, usingFTS, compatMap)

	switch sortKey {
	case "harmonic":
		if len(compatMap) > 0 {
			var cases strings.Builder
			cases.WriteString(" ORDER BY CASE t.key_camelot ")
			for k, score := range compatMap {
				fmt.Fprintf(&cases, "WHEN '%s' THEN %.1f ", k, score)
			}
			cases.WriteString("ELSE 0 END DESC, t.bpm ASC, t.id ASC")
			return cases.String()
		}
		return ` ORDER BY t.key_camelot ASC, t.bpm ASC, t.id ASC`
	case "relevance", "bm25":
		if usingFTS {
			return ` ORDER BY ` + rankExpr + `, t.id ASC`
		}
		return ` ORDER BY t.artist ASC, t.title ASC, t.id ASC`
	case "bpm", "bpm_asc":
		return ` ORDER BY CASE WHEN t.bpm <= 0 THEN 1 ELSE 0 END ASC, t.bpm ASC, t.id ASC`
	case "bpm_desc":
		return ` ORDER BY t.bpm DESC, t.id ASC`
	case "title":
		return ` ORDER BY t.title COLLATE NOCASE ASC, t.id ASC`
	case "duration":
		return ` ORDER BY t.duration_ms DESC, t.id ASC`
	case "recent":
		return ` ORDER BY t.updated_at DESC, t.id DESC`
	case "crate":
		if opts.CrateID > 0 {
			if usingFTS {
				return ` ORDER BY t.id ASC`
			}
			return ` ORDER BY ct.position ASC, t.id ASC`
		}
		return ` ORDER BY t.id ASC`
	default:
		return ` ORDER BY t.artist COLLATE NOCASE ASC, t.title COLLATE NOCASE ASC, t.id ASC`
	}
}

// Stats computes library totals, playability counts, and per-format distribution.
func (s *Store) Stats(ctx context.Context) (*LibraryStats, error) {
	stats := &LibraryStats{
		Formats: make(map[string]int),
	}
	err := s.db.QueryRowContext(ctx, `
		SELECT
			COUNT(*),
			COALESCE(SUM(CASE WHEN playable_reason = 'native' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN playable_reason = 'transcode' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN playable_reason = 'drm_m4p' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN bpm > 0 OR key_camelot != '' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(file_size), 0)
		FROM tracks
	`).Scan(
		&stats.TotalTracks,
		&stats.PlayableNative,
		&stats.NeedsTranscode,
		&stats.BlockedDRM,
		&stats.AnalyzedTracks,
		&stats.TotalBytes,
	)
	if err != nil {
		return nil, fmt.Errorf("catalog: stats aggregate: %w", err)
	}

	rows, err := s.db.QueryContext(ctx, `SELECT format, COUNT(*) FROM tracks GROUP BY format`)
	if err != nil {
		return nil, fmt.Errorf("catalog: stats formats: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var f string
		var c int
		if err := rows.Scan(&f, &c); err != nil {
			return nil, fmt.Errorf("catalog: scan format stat: %w", err)
		}
		if f == "" {
			f = "unknown"
		}
		stats.Formats[f] = c
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("catalog: iterate format stats: %w", err)
	}
	return stats, nil
}

// GetAnalysis retrieves DJ analysis metadata for trackID, returning ErrNotFound if absent.
func (s *Store) GetAnalysis(ctx context.Context, trackID int64) (*Analysis, error) {
	var a Analysis
	err := s.db.QueryRowContext(ctx, `
		SELECT track_id, bpm, key_camelot, key_confidence, lufs_integrated,
		       replay_gain_db, cue_points_json, mix_in_ms, mix_out_ms, provenance, updated_at
		FROM dj_analysis
		WHERE track_id = ?
	`, trackID).Scan(
		&a.TrackID, &a.BPM, &a.KeyCamelot, &a.KeyConfidence, &a.LUFS,
		&a.ReplayGainDB, &a.CuePointsJSON, &a.MixInMs, &a.MixOutMs, &a.Provenance, &a.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("catalog: get analysis %d: %w", trackID, err)
	}
	return &a, nil
}

// PutAnalysis validates and persists DJ analysis metadata for a track and syncs indexed track columns.
func (s *Store) PutAnalysis(ctx context.Context, a Analysis) error {
	if a.TrackID <= 0 {
		return errors.New("catalog: track_id must be positive")
	}
	if math.IsNaN(a.BPM) || math.IsInf(a.BPM, 0) || a.BPM < 0 || a.BPM > 300 {
		return errors.New("catalog: bpm out of range [0, 300]")
	}
	if math.IsNaN(a.KeyConfidence) || math.IsInf(a.KeyConfidence, 0) || a.KeyConfidence < 0 || a.KeyConfidence > 1 {
		return errors.New("catalog: key_confidence out of range [0, 1]")
	}
	if math.IsNaN(a.LUFS) || math.IsInf(a.LUFS, 0) || math.IsNaN(a.ReplayGainDB) || math.IsInf(a.ReplayGainDB, 0) {
		return errors.New("catalog: loudness fields must be finite")
	}
	if a.KeyCamelot != "" {
		n, m, ok := ParseCamelot(a.KeyCamelot)
		if !ok {
			return fmt.Errorf("catalog: invalid key_camelot %q", a.KeyCamelot)
		}
		a.KeyCamelot = strconv.Itoa(n) + string(m)
	}
	cues := strings.TrimSpace(a.CuePointsJSON)
	if cues == "" {
		cues = "[]"
	}
	if len(cues) > 4096 || !json.Valid([]byte(cues)) {
		return errors.New("catalog: cue_points_json must be valid JSON <= 4096 bytes")
	}
	a.CuePointsJSON = cues

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("catalog: begin put analysis: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var exists int
	if err := tx.QueryRowContext(ctx, `SELECT 1 FROM tracks WHERE id = ?`, a.TrackID).Scan(&exists); errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	} else if err != nil {
		return fmt.Errorf("catalog: check track for analysis: %w", err)
	}

	_, err = tx.ExecContext(ctx, `
		INSERT INTO dj_analysis (
			track_id, bpm, key_camelot, key_confidence, lufs_integrated,
			replay_gain_db, cue_points_json, mix_in_ms, mix_out_ms, provenance, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, unixepoch())
		ON CONFLICT(track_id) DO UPDATE SET
			bpm = CASE WHEN excluded.bpm > 0 THEN excluded.bpm ELSE dj_analysis.bpm END,
			key_camelot = CASE WHEN excluded.key_camelot != '' THEN excluded.key_camelot ELSE dj_analysis.key_camelot END,
			key_confidence = CASE WHEN excluded.key_confidence > 0 THEN excluded.key_confidence ELSE dj_analysis.key_confidence END,
			lufs_integrated = CASE WHEN excluded.lufs_integrated != 0 THEN excluded.lufs_integrated ELSE dj_analysis.lufs_integrated END,
			replay_gain_db = CASE WHEN excluded.replay_gain_db != 0 THEN excluded.replay_gain_db ELSE dj_analysis.replay_gain_db END,
			cue_points_json = CASE WHEN excluded.cue_points_json != '[]' THEN excluded.cue_points_json ELSE dj_analysis.cue_points_json END,
			mix_in_ms = CASE WHEN excluded.mix_in_ms > 0 THEN excluded.mix_in_ms ELSE dj_analysis.mix_in_ms END,
			mix_out_ms = CASE WHEN excluded.mix_out_ms > 0 THEN excluded.mix_out_ms ELSE dj_analysis.mix_out_ms END,
			provenance = CASE WHEN excluded.provenance != '' THEN excluded.provenance ELSE dj_analysis.provenance END,
			updated_at = unixepoch()
	`, a.TrackID, a.BPM, a.KeyCamelot, a.KeyConfidence, a.LUFS, a.ReplayGainDB, a.CuePointsJSON, a.MixInMs, a.MixOutMs, a.Provenance)
	if err != nil {
		return fmt.Errorf("catalog: upsert dj_analysis: %w", err)
	}

	// Keep indexed columns on tracks synchronized for fast SQL range/key filtering.
	_, err = tx.ExecContext(ctx, `
		UPDATE tracks SET
			bpm = COALESCE(NULLIF((SELECT bpm FROM dj_analysis WHERE track_id = ?), 0), bpm),
			key_camelot = COALESCE(NULLIF((SELECT key_camelot FROM dj_analysis WHERE track_id = ?), ''), key_camelot),
			key_confidence = COALESCE(NULLIF((SELECT key_confidence FROM dj_analysis WHERE track_id = ?), 0), key_confidence),
			lufs_integrated = COALESCE(NULLIF((SELECT lufs_integrated FROM dj_analysis WHERE track_id = ?), 0), lufs_integrated),
			replay_gain_db = COALESCE(NULLIF((SELECT replay_gain_db FROM dj_analysis WHERE track_id = ?), 0), replay_gain_db),
			cue_points_json = COALESCE(NULLIF((SELECT cue_points_json FROM dj_analysis WHERE track_id = ?), '[]'), cue_points_json),
			mix_in_ms = COALESCE(NULLIF((SELECT mix_in_ms FROM dj_analysis WHERE track_id = ?), 0), mix_in_ms),
			mix_out_ms = COALESCE(NULLIF((SELECT mix_out_ms FROM dj_analysis WHERE track_id = ?), 0), mix_out_ms),
			analysis_provenance = COALESCE(NULLIF((SELECT provenance FROM dj_analysis WHERE track_id = ?), ''), analysis_provenance),
			updated_at = unixepoch()
		WHERE id = ?
	`, a.TrackID, a.TrackID, a.TrackID, a.TrackID, a.TrackID, a.TrackID, a.TrackID, a.TrackID, a.TrackID, a.TrackID)
	if err != nil {
		return fmt.Errorf("catalog: sync track analysis: %w", err)
	}

	return tx.Commit()
}

// GetPeaks retrieves stored waveform peak bytes for trackID, returning ErrNotFound if absent.
func (s *Store) GetPeaks(ctx context.Context, trackID int64) (*Peaks, error) {
	var p Peaks
	err := s.db.QueryRowContext(ctx, `
		SELECT track_id, sample_rate, bins_per_sec, duration_ms, peaks, updated_at
		FROM dj_peaks
		WHERE track_id = ?
	`, trackID).Scan(&p.TrackID, &p.SampleRate, &p.BinsPerSec, &p.DurationMs, &p.Peaks, &p.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("catalog: get peaks %d: %w", trackID, err)
	}
	return &p, nil
}

// PutPeaks stores waveform peaks for a track, enforcing the 256 KiB blob limit.
func (s *Store) PutPeaks(ctx context.Context, p Peaks) error {
	if p.TrackID <= 0 {
		return errors.New("catalog: track_id must be positive")
	}
	if len(p.Peaks) == 0 {
		return errors.New("catalog: peaks blob must not be empty")
	}
	if len(p.Peaks) > MaxPeaksBytes {
		return fmt.Errorf("catalog: peaks blob size %d exceeds %d bytes", len(p.Peaks), MaxPeaksBytes)
	}
	if p.SampleRate <= 0 {
		p.SampleRate = 44100
	}
	if p.BinsPerSec <= 0 || math.IsNaN(p.BinsPerSec) || math.IsInf(p.BinsPerSec, 0) {
		p.BinsPerSec = 100.0
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	var exists int
	if err := s.db.QueryRowContext(ctx, `SELECT 1 FROM tracks WHERE id = ?`, p.TrackID).Scan(&exists); errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	} else if err != nil {
		return fmt.Errorf("catalog: check track for peaks: %w", err)
	}

	_, err := s.db.ExecContext(ctx, `
		INSERT INTO dj_peaks (track_id, sample_rate, bins_per_sec, duration_ms, peaks, updated_at)
		VALUES (?, ?, ?, ?, ?, unixepoch())
		ON CONFLICT(track_id) DO UPDATE SET
			sample_rate = excluded.sample_rate,
			bins_per_sec = excluded.bins_per_sec,
			duration_ms = excluded.duration_ms,
			peaks = excluded.peaks,
			updated_at = unixepoch()
	`, p.TrackID, p.SampleRate, p.BinsPerSec, p.DurationMs, p.Peaks)
	if err != nil {
		return fmt.Errorf("catalog: put peaks: %w", err)
	}
	return nil
}

// ListCrates returns crates (all crates when owner == "", otherwise filtered by owner)
// along with their ordered TrackIDs.
func (s *Store) ListCrates(ctx context.Context, owner string) ([]Crate, error) {
	var rows *sql.Rows
	var err error
	if owner == "" {
		rows, err = s.db.QueryContext(ctx, `SELECT id, owner, name, created_at, updated_at FROM crates ORDER BY updated_at DESC, id ASC`)
	} else {
		rows, err = s.db.QueryContext(ctx, `SELECT id, owner, name, created_at, updated_at FROM crates WHERE owner = ? ORDER BY updated_at DESC, id ASC`, owner)
	}
	if err != nil {
		return nil, fmt.Errorf("catalog: list crates: %w", err)
	}
	defer rows.Close()

	var crates []Crate
	crateIdx := make(map[int64]int)
	for rows.Next() {
		var c Crate
		if err := rows.Scan(&c.ID, &c.Owner, &c.Name, &c.CreatedAt, &c.UpdatedAt); err != nil {
			return nil, fmt.Errorf("catalog: scan crate: %w", err)
		}
		c.TrackIDs = []int64{}
		crateIdx[c.ID] = len(crates)
		crates = append(crates, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("catalog: iterate crates: %w", err)
	}
	if len(crates) == 0 {
		return []Crate{}, nil
	}

	var trackRows *sql.Rows
	if owner == "" {
		trackRows, err = s.db.QueryContext(ctx, `SELECT crate_id, track_id FROM crate_tracks ORDER BY crate_id, position ASC`)
	} else {
		trackRows, err = s.db.QueryContext(ctx, `
			SELECT ct.crate_id, ct.track_id
			FROM crate_tracks ct
			JOIN crates c ON c.id = ct.crate_id
			WHERE c.owner = ?
			ORDER BY ct.crate_id, ct.position ASC
		`, owner)
	}
	if err != nil {
		return nil, fmt.Errorf("catalog: list crate tracks: %w", err)
	}
	defer trackRows.Close()

	for trackRows.Next() {
		var cid, tid int64
		if err := trackRows.Scan(&cid, &tid); err != nil {
			return nil, fmt.Errorf("catalog: scan crate track: %w", err)
		}
		if idx, ok := crateIdx[cid]; ok {
			crates[idx].TrackIDs = append(crates[idx].TrackIDs, tid)
		}
	}
	if err := trackRows.Err(); err != nil {
		return nil, fmt.Errorf("catalog: iterate crate tracks: %w", err)
	}
	return crates, nil
}

// SaveCrate creates a new crate (when c.ID <= 0) or updates an existing crate
// and replaces its ordered track membership.
func (s *Store) SaveCrate(ctx context.Context, c Crate) (int64, error) {
	c.Name = strings.TrimSpace(c.Name)
	if c.Name == "" {
		return 0, errors.New("catalog: crate name must not be empty")
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("catalog: begin save crate: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	id := c.ID
	if id <= 0 {
		err = tx.QueryRowContext(ctx, `
			INSERT INTO crates (owner, name, created_at, updated_at)
			VALUES (?, ?, unixepoch(), unixepoch())
			RETURNING id
		`, c.Owner, c.Name).Scan(&id)
		if err != nil {
			return 0, fmt.Errorf("catalog: insert crate: %w", err)
		}
	} else {
		var res sql.Result
		if c.Owner != "" {
			res, err = tx.ExecContext(ctx, `UPDATE crates SET name = ?, updated_at = unixepoch() WHERE id = ? AND owner = ?`, c.Name, id, c.Owner)
		} else {
			res, err = tx.ExecContext(ctx, `UPDATE crates SET name = ?, updated_at = unixepoch() WHERE id = ?`, c.Name, id)
		}
		if err != nil {
			return 0, fmt.Errorf("catalog: update crate: %w", err)
		}
		affected, _ := res.RowsAffected()
		if affected == 0 {
			return 0, ErrNotFound
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM crate_tracks WHERE crate_id = ?`, id); err != nil {
			return 0, fmt.Errorf("catalog: clear crate tracks: %w", err)
		}
	}

	seen := make(map[int64]struct{}, len(c.TrackIDs))
	pos := 0
	for _, tid := range c.TrackIDs {
		if tid <= 0 {
			continue
		}
		if _, dup := seen[tid]; dup {
			continue
		}
		seen[tid] = struct{}{}
		if _, err := tx.ExecContext(ctx, `INSERT INTO crate_tracks (crate_id, track_id, position) VALUES (?, ?, ?)`, id, tid, pos); err != nil {
			return 0, fmt.Errorf("catalog: insert crate track %d: %w", tid, err)
		}
		pos++
	}

	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("catalog: commit crate: %w", err)
	}
	return id, nil
}

// DeleteCrate deletes a crate by ID (enforcing owner match when owner != "").
func (s *Store) DeleteCrate(ctx context.Context, id int64, owner string) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	var res sql.Result
	var err error
	if owner != "" {
		res, err = s.db.ExecContext(ctx, `DELETE FROM crates WHERE id = ? AND owner = ?`, id, owner)
	} else {
		res, err = s.db.ExecContext(ctx, `DELETE FROM crates WHERE id = ?`, id)
	}
	if err != nil {
		return fmt.Errorf("catalog: delete crate %d: %w", id, err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// GetMeta retrieves a persisted key-value metadata string from catalog_meta.
func (s *Store) GetMeta(ctx context.Context, key string) (string, error) {
	var val string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM catalog_meta WHERE key = ?`, key).Scan(&val)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("catalog: get meta %q: %w", key, err)
	}
	return val, nil
}

// SetMeta upserts a metadata key-value entry in catalog_meta.
func (s *Store) SetMeta(ctx context.Context, key, value string) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO catalog_meta (key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value
	`, key, value); err != nil {
		return fmt.Errorf("catalog: set meta %q: %w", key, err)
	}
	return nil
}
