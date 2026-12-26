package scanner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/jpaquay/djayjay-soundhub/internal/catalog"
)

// ScanReport summarizes the outcome of a ScanDirs invocation.
type ScanReport struct {
	Scanned   int     `json:"scanned"`
	Added     int     `json:"added"`
	Updated   int     `json:"updated"`
	Skipped   int     `json:"skipped"`
	Pruned    int     `json:"pruned"`
	Errors    int     `json:"errors"`
	ElapsedMs float64 `json:"elapsed_ms"`
}

var audioExtensions = map[string]struct{}{
	".mp3":  {},
	".m4a":  {},
	".mp4":  {},
	".aac":  {},
	".ogg":  {},
	".opus": {},
	".wav":  {},
	".aiff": {},
	".aif":  {},
	".flac": {},
	".wma":  {},
	".m4p":  {},
}

type scanJob struct {
	absPath  string
	relPath  string
	fileSize int64
	mtime    int64
	existing bool
}

type scanResult struct {
	track    catalog.Track
	existing bool
	err      error
}

// ScanDirs concurrently scans audio files under dirs, enforces symlink containment
// inside each root, skips unchanged files via mtime+size, writes embedded cover art
// atomically to artDir/<sha256>.{jpg,png,webp}, upserts metadata into store, and
// prunes missing local tracks.
func ScanDirs(
	ctx context.Context,
	dirs []string,
	artDir string,
	store *catalog.Store,
	onProgress func(scanned, added, skipped int),
) (ScanReport, error) {
	start := time.Now()
	var report ScanReport

	if store == nil {
		return report, errors.New("scanner: store must not be nil")
	}

	if artDir != "" {
		if err := os.MkdirAll(artDir, 0o755); err != nil {
			return report, fmt.Errorf("scanner: create artDir: %w", err)
		}
	}

	existingSigs, err := store.ListTrackSignatures(ctx, "local")
	if err != nil {
		return report, fmt.Errorf("scanner: load existing signatures: %w", err)
	}

	resolvedRoots := make([]string, 0, len(dirs))
	for _, d := range dirs {
		d = strings.TrimSpace(d)
		if d == "" {
			continue
		}
		absRoot, err := filepath.Abs(d)
		if err != nil {
			return report, fmt.Errorf("scanner: resolve dir %q: %w", d, err)
		}
		realRoot, err := filepath.EvalSymlinks(absRoot)
		if err != nil {
			return report, fmt.Errorf("scanner: eval symlinks for %q: %w", d, err)
		}
		info, err := os.Stat(realRoot)
		if err != nil || !info.IsDir() {
			return report, fmt.Errorf("scanner: %q is not an accessible directory", d)
		}
		resolvedRoots = append(resolvedRoots, realRoot)
	}

	seenPaths := make(map[string]struct{})
	var jobs []scanJob
	var progressMu sync.Mutex

	emitProgress := func() {
		if onProgress == nil {
			return
		}
		progressMu.Lock()
		scanned, added, skipped := report.Scanned, report.Added+report.Updated, report.Skipped
		progressMu.Unlock()
		onProgress(scanned, added, skipped)
	}

	for _, root := range resolvedRoots {
		if ctx.Err() != nil {
			return report, ctx.Err()
		}

		walkErr := filepath.WalkDir(root, func(p string, d fs.DirEntry, wErr error) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if wErr != nil {
				report.Errors++
				return nil
			}

			name := d.Name()
			if p != root && (strings.HasPrefix(name, ".") || name == "@eaDir") {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}

			// Symlink escape check: EvalSymlinks must remain strictly inside root.
			realPath, err := filepath.EvalSymlinks(p)
			if err != nil {
				report.Errors++
				return nil
			}
			if !isWithinRoot(root, realPath) {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}

			if d.IsDir() {
				return nil
			}

			// Re-stat resolved target if entry was a symlink to a regular file.
			info, err := os.Stat(realPath)
			if err != nil || !info.Mode().IsRegular() {
				return nil
			}

			ext := strings.ToLower(filepath.Ext(name))
			if _, ok := audioExtensions[ext]; !ok {
				return nil
			}

			rel, err := filepath.Rel(root, p)
			if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
				return nil
			}
			relSlash := filepath.ToSlash(rel)
			seenPaths[relSlash] = struct{}{}

			fileSize := info.Size()
			mtime := info.ModTime().Unix()

			if prev, ok := existingSigs[relSlash]; ok && prev.FileSize == fileSize && prev.MtimeUnix == mtime {
				report.Scanned++
				report.Skipped++
				if report.Scanned%50 == 0 {
					emitProgress()
				}
				return nil
			}

			_, isExisting := existingSigs[relSlash]
			jobs = append(jobs, scanJob{
				absPath:  realPath,
				relPath:  relSlash,
				fileSize: fileSize,
				mtime:    mtime,
				existing: isExisting,
			})
			return nil
		})
		if walkErr != nil {
			return report, walkErr
		}
	}

	// Process files needing parsing via a bounded worker pool.
	if len(jobs) > 0 {
		workers := runtime.NumCPU()
		if workers < 2 {
			workers = 2
		} else if workers > 8 {
			workers = 8
		}
		if len(jobs) < workers {
			workers = len(jobs)
		}

		jobCh := make(chan scanJob, workers*2)
		resCh := make(chan scanResult, workers*2)
		var artMu sync.Mutex

		var wg sync.WaitGroup
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for job := range jobCh {
					if ctx.Err() != nil {
						return
					}
					t, err := parseJob(job, artDir, &artMu)
					resCh <- scanResult{track: t, existing: job.existing, err: err}
				}
			}()
		}

		go func() {
			defer close(jobCh)
			for _, j := range jobs {
				select {
				case <-ctx.Done():
					return
				case jobCh <- j:
				}
			}
		}()

		go func() {
			wg.Wait()
			close(resCh)
		}()

		const batchSize = 250
		batch := make([]catalog.Track, 0, batchSize)
		batchExisting := 0

		flushBatch := func() error {
			if len(batch) == 0 {
				return nil
			}
			if _, err := store.UpsertTracks(ctx, batch); err != nil {
				return err
			}
			report.Updated += batchExisting
			report.Added += len(batch) - batchExisting
			batch = batch[:0]
			batchExisting = 0
			emitProgress()
			return nil
		}

		for res := range resCh {
			report.Scanned++
			if res.err != nil {
				report.Errors++
				continue
			}
			batch = append(batch, res.track)
			if res.existing {
				batchExisting++
			}
			if len(batch) >= batchSize {
				if err := flushBatch(); err != nil {
					return report, err
				}
			}
		}
		if err := flushBatch(); err != nil {
			return report, err
		}
	}

	if ctx.Err() != nil {
		return report, ctx.Err()
	}

	pruned, err := store.PruneMissing(ctx, "local", seenPaths)
	if err != nil {
		return report, fmt.Errorf("scanner: prune missing: %w", err)
	}
	report.Pruned = pruned
	report.ElapsedMs = float64(time.Since(start).Microseconds()) / 1000.0
	emitProgress()
	return report, nil
}

func isWithinRoot(root, target string) bool {
	if target == root {
		return true
	}
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return false
	}
	return true
}

func parseJob(job scanJob, artDir string, artMu *sync.Mutex) (catalog.Track, error) {
	f, err := os.Open(job.absPath)
	if err != nil {
		return catalog.Track{}, err
	}
	defer f.Close()

	meta, err := ParseAudioTags(f, job.relPath)
	if err != nil {
		return catalog.Track{}, err
	}

	var artHash string
	if len(meta.ArtData) > 0 {
		sum := sha256.Sum256(meta.ArtData)
		artHash = hex.EncodeToString(sum[:])
		if artDir != "" {
			if err := writeArtAtomic(artDir, artHash, meta.ArtMIME, meta.ArtData, artMu); err != nil {
				// Non-fatal: keep track metadata even if art write fails.
				artHash = ""
			}
		}
	}

	return catalog.Track{
		Path:           job.relPath,
		Source:         "local",
		Title:          meta.Title,
		Artist:         meta.Artist,
		Album:          meta.Album,
		Genre:          meta.Genre,
		Year:           meta.Year,
		DurationMs:     meta.DurationMs,
		BitrateKbps:    meta.BitrateKbps,
		SampleRate:     meta.SampleRate,
		Format:         meta.Format,
		PlayableReason: meta.PlayableReason,
		FileSize:       job.fileSize,
		MtimeUnix:      job.mtime,
		ArtHash:        artHash,
		BPM:            meta.BPM,
		KeyCamelot:     meta.KeyCamelot,
	}, nil
}

func artExtFromMIME(mime string, data []byte) string {
	switch strings.ToLower(strings.TrimSpace(mime)) {
	case "image/png":
		return ".png"
	case "image/webp":
		return ".webp"
	case "image/jpeg", "image/jpg":
		return ".jpg"
	}
	switch sniffImageMIME(data) {
	case "image/png":
		return ".png"
	case "image/webp":
		return ".webp"
	default:
		return ".jpg"
	}
}

func writeArtAtomic(artDir, artHash, mime string, data []byte, artMu *sync.Mutex) error {
	ext := artExtFromMIME(mime, data)
	dst := filepath.Join(artDir, artHash+ext)

	artMu.Lock()
	defer artMu.Unlock()

	if _, err := os.Stat(dst); err == nil {
		return nil // already cached
	}

	tmp, err := os.CreateTemp(artDir, ".art-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		return err
	}
	cleanup = false
	return nil
}
