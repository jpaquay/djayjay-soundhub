package catalog

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/jpaquay/djayjay-soundhub/internal/security"
)

const externalSigMetaKey = "external_catalog_sig"

// ExternalImportOpts configures importing an external read-only SQLite music catalog
// into DJayJay's writable FTS5/analysis SQLite store.
type ExternalImportOpts struct {
	DBPath          string
	Source          string
	OnlyBestQuality bool
	Force           bool
}

// ExternalImportReport summarizes an external SQLite catalog sync run.
type ExternalImportReport struct {
	Imported  int   `json:"imported"`
	Skipped   int   `json:"skipped"`
	Pruned    int   `json:"pruned"`
	Unchanged bool  `json:"unchanged"`
	ElapsedMs int64 `json:"elapsed_ms"`
}

// ImportExternalCatalog opens DBPath strictly read-only (mode=ro&immutable=1) and
// synchronizes its tracks into s, supporting both legacy external catalog schemas
// (relative_path, duration_sec, file_size_bytes, clean_title, is_best_quality)
// and canonical DJayJay track schemas.
func (s *Store) ImportExternalCatalog(ctx context.Context, opts ExternalImportOpts) (ExternalImportReport, error) {
	start := time.Now()
	var rep ExternalImportReport

	dbPath := strings.TrimSpace(opts.DBPath)
	if dbPath == "" {
		return rep, errors.New("catalog: external db path is empty")
	}
	absPath, err := filepath.Abs(dbPath)
	if err != nil {
		return rep, fmt.Errorf("catalog: resolve external db path: %w", err)
	}
	fi, err := os.Stat(absPath)
	if err != nil {
		return rep, fmt.Errorf("catalog: stat external db: %w", err)
	}
	if fi.IsDir() {
		return rep, fmt.Errorf("catalog: external db path %q is a directory", absPath)
	}

	source := strings.ToLower(strings.TrimSpace(opts.Source))
	if source == "" {
		source = "local"
	}

	sig := fmt.Sprintf("%s|%d|%d|%s|%t", absPath, fi.Size(), fi.ModTime().UnixNano(), source, opts.OnlyBestQuality)
	if !opts.Force {
		prevSig, merr := s.GetMeta(ctx, externalSigMetaKey)
		if merr == nil && prevSig == sig {
			if st, serr := s.Stats(ctx); serr == nil && st.TotalTracks > 0 {
				rep.Unchanged = true
				rep.ElapsedMs = time.Since(start).Milliseconds()
				return rep, nil
			}
		}
	}

	u := url.URL{Scheme: "file", Path: absPath}
	q := u.Query()
	q.Set("mode", "ro")
	q.Set("immutable", "1")
	u.RawQuery = q.Encode()

	extDB, err := sql.Open("sqlite", u.String())
	if err != nil {
		return rep, fmt.Errorf("catalog: open external db: %w", err)
	}
	defer func() { _ = extDB.Close() }()
	extDB.SetMaxOpenConns(1)

	if err := extDB.PingContext(ctx); err != nil {
		return rep, fmt.Errorf("catalog: ping external db: %w", err)
	}

	cols, err := inspectExternalTrackColumns(ctx, extDB)
	if err != nil {
		return rep, err
	}

	pathCol := ""
	switch {
	case cols["relative_path"]:
		pathCol = "relative_path"
	case cols["path"]:
		pathCol = "path"
	default:
		return rep, errors.New("catalog: external tracks table missing path or relative_path column")
	}

	strExpr := func(col string) string {
		if cols[col] {
			return fmt.Sprintf("COALESCE(%s, '')", col)
		}
		return "''"
	}
	intExpr := func(col string) string {
		if cols[col] {
			return fmt.Sprintf("COALESCE(%s, 0)", col)
		}
		return "0"
	}
	realExpr := func(col string) string {
		if cols[col] {
			return fmt.Sprintf("COALESCE(%s, 0.0)", col)
		}
		return "0.0"
	}

	titleExpr := strExpr("title")
	if cols["title"] && cols["clean_title"] {
		titleExpr = "COALESCE(NULLIF(title, ''), NULLIF(clean_title, ''), '')"
	} else if cols["clean_title"] {
		titleExpr = "COALESCE(clean_title, '')"
	}
	artistExpr := strExpr("artist")
	if cols["artist"] && cols["clean_artist"] {
		artistExpr = "COALESCE(NULLIF(artist, ''), NULLIF(clean_artist, ''), '')"
	} else if cols["clean_artist"] {
		artistExpr = "COALESCE(clean_artist, '')"
	}

	whereClause := ""
	if opts.OnlyBestQuality && cols["is_best_quality"] {
		var hasBest int
		if err := extDB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM tracks WHERE is_best_quality = 1 LIMIT 1)`).Scan(&hasBest); err == nil && hasBest == 1 {
			whereClause = " WHERE is_best_quality = 1"
		}
	}

	querySQL := fmt.Sprintf(`
		SELECT
			COALESCE(%s, ''),
			%s, %s, %s, %s, %s,
			%s, %s, %s, %s,
			%s, %s, %s, %s,
			%s, %s
		FROM tracks%s
	`,
		pathCol,
		titleExpr, artistExpr, strExpr("album"), strExpr("genre"), intExpr("year"),
		intExpr("duration_ms"), realExpr("duration_sec"), intExpr("bitrate_kbps"), intExpr("sample_rate"),
		strExpr("format"), strExpr("playable_reason"), intExpr("file_size"), intExpr("file_size_bytes"),
		realExpr("bpm"), strExpr("key_camelot"),
		whereClause,
	)

	rows, err := extDB.QueryContext(ctx, querySQL)
	if err != nil {
		return rep, fmt.Errorf("catalog: query external tracks: %w", err)
	}
	defer rows.Close()

	seenPaths := make(map[string]struct{})
	const batchCap = 2000
	batch := make([]Track, 0, batchCap)

	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		n, uerr := s.UpsertTracks(ctx, batch)
		if uerr != nil {
			return uerr
		}
		rep.Imported += n
		batch = batch[:0]
		return nil
	}

	for rows.Next() {
		var (
			rawPath       string
			title         string
			artist        string
			album         string
			genre         string
			year          int
			durationMs    int
			durationSec   float64
			bitrateKbps   int
			sampleRate    int
			rawFmt        string
			rawReason     string
			fileSize      int64
			fileSizeBytes int64
			bpm           float64
			keyCamelot    string
		)
		if err := rows.Scan(
			&rawPath,
			&title, &artist, &album, &genre, &year,
			&durationMs, &durationSec, &bitrateKbps, &sampleRate,
			&rawFmt, &rawReason, &fileSize, &fileSizeBytes,
			&bpm, &keyCamelot,
		); err != nil {
			return rep, fmt.Errorf("catalog: scan external track: %w", err)
		}

		cleanPath := strings.TrimSpace(strings.ReplaceAll(rawPath, "\\", "/"))
		cleanPath = strings.TrimLeft(cleanPath, "/")
		rel, perr := security.SafeRelPath(cleanPath)
		if perr != nil {
			rep.Skipped++
			continue
		}
		if _, dup := seenPaths[rel]; dup {
			rep.Skipped++
			continue
		}
		seenPaths[rel] = struct{}{}

		if durationMs <= 0 && durationSec > 0 {
			durationMs = int(math.Round(durationSec * 1000.0))
		}
		if fileSize <= 0 && fileSizeBytes > 0 {
			fileSize = fileSizeBytes
		}
		if title = strings.TrimSpace(title); title == "" {
			base := path.Base(rel)
			ext := path.Ext(base)
			title = strings.TrimSuffix(base, ext)
		}
		if artist = strings.TrimSpace(artist); artist == "" {
			artist = "Unknown"
		}

		extHint := rel
		if path.Ext(rel) == "" && strings.TrimSpace(rawFmt) != "" {
			extHint = rawFmt
		}
		fmtName, reason := ClassifyFormat(extHint, nil)
		if strings.EqualFold(strings.TrimSpace(rawReason), PlayableDRMM4P) {
			reason = PlayableDRMM4P
		}

		batch = append(batch, Track{
			Path:           rel,
			Source:         source,
			Title:          title,
			Artist:         artist,
			Album:          strings.TrimSpace(album),
			Genre:          strings.TrimSpace(genre),
			Year:           year,
			DurationMs:     durationMs,
			BitrateKbps:    bitrateKbps,
			SampleRate:     sampleRate,
			Format:         fmtName,
			PlayableReason: reason,
			FileSize:       fileSize,
			BPM:            bpm,
			KeyCamelot:     strings.TrimSpace(keyCamelot),
		})

		if len(batch) >= batchCap {
			if err := flush(); err != nil {
				return rep, err
			}
		}
	}
	if err := rows.Err(); err != nil {
		return rep, fmt.Errorf("catalog: iterate external tracks: %w", err)
	}
	_ = rows.Close()

	if err := flush(); err != nil {
		return rep, err
	}

	if len(seenPaths) > 0 {
		pruned, perr := s.PruneMissing(ctx, source, seenPaths)
		if perr != nil {
			return rep, perr
		}
		rep.Pruned = pruned
		_ = s.OptimizeFTS(ctx)
	}

	if err := s.SetMeta(ctx, externalSigMetaKey, sig); err != nil {
		return rep, err
	}
	rep.ElapsedMs = time.Since(start).Milliseconds()
	return rep, nil
}

func inspectExternalTrackColumns(ctx context.Context, extDB *sql.DB) (map[string]bool, error) {
	rows, err := extDB.QueryContext(ctx, `PRAGMA table_info(tracks)`)
	if err != nil {
		return nil, fmt.Errorf("catalog: inspect external schema: %w", err)
	}
	defer rows.Close()

	cols := make(map[string]bool)
	for rows.Next() {
		var (
			cid     int
			name    string
			colType string
			notnull int
			dflt    sql.NullString
			pk      int
		)
		if err := rows.Scan(&cid, &name, &colType, &notnull, &dflt, &pk); err != nil {
			return nil, fmt.Errorf("catalog: scan table_info: %w", err)
		}
		cols[strings.ToLower(strings.TrimSpace(name))] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("catalog: iterate table_info: %w", err)
	}
	if len(cols) == 0 {
		return nil, errors.New("catalog: external db has no tracks table")
	}
	return cols, nil
}
