package media

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/jpaquay/djayjay-soundhub/internal/catalog"
	"github.com/jpaquay/djayjay-soundhub/internal/security"
	"golang.org/x/sync/singleflight"
)

const maxArtBytes = 10 << 20 // 10 MiB

type rootMount struct {
	absDir  string
	realDir string
	root    *os.Root
}

// LocalConfig configures a root-confined LocalProvider.
type LocalConfig struct {
	Roots         []string
	ArtDir        string
	Cache         *LRUCache
	FFmpegBin     string
	DisableFFmpeg bool
}

// LocalProvider resolves and serves audio files from configured os.OpenRoot roots,
// enforces DRM blocking, optionally transcodes via ffmpeg behind Semaphore(2) + nice,
// and serves SHA-256-validated cover art from artDir.
type LocalProvider struct {
	roots        []rootMount
	artRoot      *os.Root
	cache        *LRUCache
	ffmpegBin    string
	niceBin      string
	transcodeSem chan struct{}
	sf           singleflight.Group
}

// NewLocalProvider opens os.Root handles for each configured music root and optional artDir.
func NewLocalProvider(cfg LocalConfig) (*LocalProvider, error) {
	p := &LocalProvider{
		cache:        cfg.Cache,
		transcodeSem: make(chan struct{}, 2),
	}

	for _, r := range cfg.Roots {
		trimmed := strings.TrimSpace(r)
		if trimmed == "" {
			continue
		}
		absDir, err := filepath.Abs(trimmed)
		if err != nil {
			_ = p.Close()
			return nil, fmt.Errorf("media: resolve root %q: %w", trimmed, err)
		}
		root, err := os.OpenRoot(absDir)
		if err != nil {
			_ = p.Close()
			return nil, fmt.Errorf("media: open root %q: %w", absDir, err)
		}
		realDir, err := filepath.EvalSymlinks(absDir)
		if err != nil {
			realDir = absDir
		}
		p.roots = append(p.roots, rootMount{
			absDir:  absDir,
			realDir: realDir,
			root:    root,
		})
	}

	if strings.TrimSpace(cfg.ArtDir) != "" {
		absArt, err := filepath.Abs(cfg.ArtDir)
		if err != nil {
			_ = p.Close()
			return nil, fmt.Errorf("media: resolve artDir: %w", err)
		}
		if err := os.MkdirAll(absArt, 0o750); err != nil {
			_ = p.Close()
			return nil, fmt.Errorf("media: mkdir artDir: %w", err)
		}
		artRoot, err := os.OpenRoot(absArt)
		if err != nil {
			_ = p.Close()
			return nil, fmt.Errorf("media: open artDir root: %w", err)
		}
		p.artRoot = artRoot
	}

	if !cfg.DisableFFmpeg {
		if strings.TrimSpace(cfg.FFmpegBin) != "" {
			if resolved, err := exec.LookPath(cfg.FFmpegBin); err == nil {
				p.ffmpegBin = resolved
			}
		} else if resolved, err := exec.LookPath("ffmpeg"); err == nil {
			p.ffmpegBin = resolved
		}
		if p.ffmpegBin != "" {
			if nicePath, err := exec.LookPath("nice"); err == nil {
				p.niceBin = nicePath
			}
		}
	}

	return p, nil
}

// Close releases all os.Root file descriptors held by the provider.
func (p *LocalProvider) Close() error {
	var firstErr error
	for _, rm := range p.roots {
		if rm.root != nil {
			if err := rm.root.Close(); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	p.roots = nil
	if p.artRoot != nil {
		if err := p.artRoot.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
		p.artRoot = nil
	}
	return firstErr
}

func (p *LocalProvider) Name() string {
	return "local"
}

func (p *LocalProvider) Capabilities() ProviderCaps {
	return ProviderCaps{
		Local:     len(p.roots) > 0,
		GCS:       false,
		Transcode: p.ffmpegBin != "",
	}
}

func (p *LocalProvider) Resolve(ctx context.Context, track catalog.Track, transcode bool) (*MediaObject, error) {
	if err := CheckTrackPlayable(track); err != nil {
		return nil, err
	}
	if len(p.roots) == 0 {
		return nil, ErrNotFound
	}

	rm, rel, info, err := p.findInRoots(track.Path)
	if err != nil {
		return nil, err
	}

	rawFmt := resolveTrackFormat(track, rel)
	if rawFmt == "m4p" {
		return nil, ErrDRMBlocked
	}
	if !trackNeedsTranscode(track, rawFmt, transcode) {
		etag := fmt.Sprintf("\"%x-%x\"", info.ModTime().UnixNano(), info.Size())
		rootHandle := rm.root
		return &MediaObject{
			Path:        rel,
			ContentType: ContentTypeForExt(rawFmt),
			Ext:         rawFmt,
			Size:        info.Size(),
			ModTime:     info.ModTime(),
			ETag:        etag,
			Open: func(_ context.Context) (io.ReadSeekCloser, error) {
				f, openErr := rootHandle.Open(rel)
				if openErr != nil {
					if errors.Is(openErr, os.ErrNotExist) {
						return nil, ErrNotFound
					}
					return nil, openErr
				}
				return f, nil
			},
		}, nil
	}

	return p.resolveTranscoded(ctx, rm, rel, info)
}

func (p *LocalProvider) findInRoots(trackPath string) (rootMount, string, os.FileInfo, error) {
	cleaned := strings.TrimSpace(trackPath)
	if cleaned == "" {
		return rootMount{}, "", nil, ErrNotFound
	}

	if filepath.IsAbs(cleaned) {
		absTarget := filepath.Clean(cleaned)
		for _, rm := range p.roots {
			relOS, err := filepath.Rel(rm.absDir, absTarget)
			if err != nil || relOS == "." || relOS == ".." || strings.HasPrefix(relOS, ".."+string(filepath.Separator)) {
				continue
			}
			safeRel, err := security.SafeRelPath(filepath.ToSlash(relOS))
			if err != nil {
				continue
			}
			info, err := rm.root.Stat(safeRel)
			if err == nil && info.Mode().IsRegular() {
				return rm, safeRel, info, nil
			}
		}
		return rootMount{}, "", nil, ErrNotFound
	}

	safeRel, err := security.SafeRelPath(cleaned)
	if err != nil {
		return rootMount{}, "", nil, ErrNotFound
	}
	for _, rm := range p.roots {
		info, err := rm.root.Stat(safeRel)
		if err == nil && info.Mode().IsRegular() {
			return rm, safeRel, info, nil
		}
	}
	return rootMount{}, "", nil, ErrNotFound
}

func (p *LocalProvider) resolveTranscoded(ctx context.Context, rm rootMount, rel string, info os.FileInfo) (*MediaObject, error) {
	if p.ffmpegBin == "" {
		return nil, ErrTranscodeUnavailable
	}

	sum := sha256.Sum256([]byte(rm.absDir + "\x00" + rel))
	cacheKey := fmt.Sprintf("tx_%s_%x.mp3", hex.EncodeToString(sum[:12]), info.ModTime().UnixNano())

	if p.cache != nil {
		if _, sz, modTime, ok := p.cache.Get(cacheKey); ok {
			etag := fmt.Sprintf("\"%x-%x\"", modTime.UnixNano(), sz)
			return &MediaObject{
				Path:        cacheKey,
				ContentType: ContentTypeForExt("mp3"),
				Ext:         "mp3",
				Size:        sz,
				ModTime:     modTime,
				ETag:        etag,
				Open: func(_ context.Context) (io.ReadSeekCloser, error) {
					f, _, err := p.cache.Open(cacheKey)
					return f, err
				},
			}, nil
		}
	}

	absSrc := filepath.Join(rm.absDir, filepath.FromSlash(rel))
	realSrc, err := filepath.EvalSymlinks(absSrc)
	if err != nil || !isSubpath(rm.realDir, realSrc) {
		return nil, ErrNotFound
	}

	if p.cache == nil {
		data, err := p.runFFmpegToBytes(ctx, realSrc)
		if err != nil {
			return nil, err
		}
		etag := fmt.Sprintf("\"%x-%x\"", info.ModTime().UnixNano(), len(data))
		return &MediaObject{
			Path:        rel + ".mp3",
			ContentType: ContentTypeForExt("mp3"),
			Ext:         "mp3",
			Size:        int64(len(data)),
			ModTime:     info.ModTime(),
			ETag:        etag,
			Open: func(_ context.Context) (io.ReadSeekCloser, error) {
				return &bytesReadSeekCloser{data: data}, nil
			},
		}, nil
	}

	type txResult struct {
		size    int64
		modTime int64
	}
	v, err, _ := p.sf.Do(cacheKey, func() (any, error) {
		if _, sz, mt, ok := p.cache.Get(cacheKey); ok {
			return txResult{size: sz, modTime: mt.UnixNano()}, nil
		}
		_, sz, err := p.cache.PutFromWriter(cacheKey, func(w io.Writer) error {
			return p.runFFmpegToWriter(ctx, realSrc, w)
		})
		if err != nil {
			return nil, err
		}
		_, _, mt, ok := p.cache.Get(cacheKey)
		if !ok {
			return txResult{size: sz, modTime: info.ModTime().UnixNano()}, nil
		}
		return txResult{size: sz, modTime: mt.UnixNano()}, nil
	})
	if err != nil {
		return nil, err
	}
	res := v.(txResult)
	_, sz, modTime, ok := p.cache.Get(cacheKey)
	if !ok {
		sz = res.size
		modTime = info.ModTime()
	}
	etag := fmt.Sprintf("\"%x-%x\"", modTime.UnixNano(), sz)
	return &MediaObject{
		Path:        cacheKey,
		ContentType: ContentTypeForExt("mp3"),
		Ext:         "mp3",
		Size:        sz,
		ModTime:     modTime,
		ETag:        etag,
		Open: func(_ context.Context) (io.ReadSeekCloser, error) {
			f, _, openErr := p.cache.Open(cacheKey)
			return f, openErr
		},
	}, nil
}

func (p *LocalProvider) runFFmpegToWriter(ctx context.Context, srcPath string, w io.Writer) error {
	select {
	case p.transcodeSem <- struct{}{}:
		defer func() { <-p.transcodeSem }()
	case <-ctx.Done():
		return ctx.Err()
	}

	args := []string{
		"-nostdin",
		"-hide_banner",
		"-loglevel", "error",
		"-protocol_whitelist", "file,pipe",
		"-max_alloc", "134217728",
		"-threads", "1",
		"-i", srcPath,
		"-vn",
		"-c:a", "libmp3lame",
		"-b:a", "192k",
		"-f", "mp3",
		"pipe:1",
	}

	var cmd *exec.Cmd
	if p.niceBin != "" {
		niceArgs := append([]string{"-n", "10", p.ffmpegBin}, args...)
		cmd = exec.CommandContext(ctx, p.niceBin, niceArgs...)
	} else {
		cmd = exec.CommandContext(ctx, p.ffmpegBin, args...)
	}
	cmd.Stdout = w
	var errBuf strings.Builder
	cmd.Stderr = &errBuf
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("media: ffmpeg transcode failed: %w (%s)", err, strings.TrimSpace(errBuf.String()))
	}
	return nil
}

func (p *LocalProvider) runFFmpegToBytes(ctx context.Context, srcPath string) ([]byte, error) {
	var buf limitedBuffer
	buf.max = 256 << 20 // 256 MiB safety cap
	if err := p.runFFmpegToWriter(ctx, srcPath, &buf); err != nil {
		return nil, err
	}
	return buf.data, nil
}

// ReadArt reads SHA-256 content-addressed cover art from artDir via os.Root.
func (p *LocalProvider) ReadArt(_ context.Context, artHash string) ([]byte, string, error) {
	normHash, err := ValidateArtHash(artHash)
	if err != nil || p.artRoot == nil {
		return nil, "", ErrNotFound
	}
	for _, ext := range []string{"jpg", "png", "webp"} {
		name := normHash + "." + ext
		f, err := p.artRoot.Open(name)
		if err != nil {
			continue
		}
		data, readErr := io.ReadAll(io.LimitReader(f, maxArtBytes+1))
		_ = f.Close()
		if readErr != nil || len(data) > maxArtBytes {
			return nil, "", ErrNotFound
		}
		return data, ArtContentType(ext), nil
	}
	return nil, "", ErrNotFound
}

func isSubpath(base, target string) bool {
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

type limitedBuffer struct {
	data []byte
	max  int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.max > 0 && len(b.data)+len(p) > b.max {
		return 0, errors.New("media: transcode output exceeded limit")
	}
	b.data = append(b.data, p...)
	return len(p), nil
}

type bytesReadSeekCloser struct {
	data []byte
	pos  int64
}

func (b *bytesReadSeekCloser) Read(p []byte) (int, error) {
	if b.pos >= int64(len(b.data)) {
		return 0, io.EOF
	}
	n := copy(p, b.data[b.pos:])
	b.pos += int64(n)
	return n, nil
}

func (b *bytesReadSeekCloser) Seek(offset int64, whence int) (int64, error) {
	var next int64
	switch whence {
	case io.SeekStart:
		next = offset
	case io.SeekCurrent:
		next = b.pos + offset
	case io.SeekEnd:
		next = int64(len(b.data)) + offset
	default:
		return 0, errors.New("media: invalid seek whence")
	}
	if next < 0 {
		return 0, errors.New("media: negative seek position")
	}
	b.pos = next
	return next, nil
}

func (b *bytesReadSeekCloser) Close() error {
	return nil
}
