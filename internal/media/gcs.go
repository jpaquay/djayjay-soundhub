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
	"path"
	"strings"
	"time"

	"cloud.google.com/go/storage"
	"github.com/jpaquay/djayjay-soundhub/internal/catalog"
	"github.com/jpaquay/djayjay-soundhub/internal/security"
	"golang.org/x/sync/singleflight"
)

// GCSBucketClient abstracts cloud.google.com/go/storage object reads for unit testing.
type GCSBucketClient interface {
	StatObject(ctx context.Context, bucket, object string) (size int64, modTime time.Time, contentType string, err error)
	OpenObjectReader(ctx context.Context, bucket, object string) (io.ReadCloser, error)
}

type storageBucketClient struct {
	client *storage.Client
}

// NewStorageBucketClient wraps a real *storage.Client as a GCSBucketClient.
func NewStorageBucketClient(client *storage.Client) GCSBucketClient {
	return &storageBucketClient{client: client}
}

func (s *storageBucketClient) StatObject(ctx context.Context, bucket, object string) (int64, time.Time, string, error) {
	attrs, err := s.client.Bucket(bucket).Object(object).Attrs(ctx)
	if err != nil {
		if errors.Is(err, storage.ErrObjectNotExist) {
			return 0, time.Time{}, "", ErrNotFound
		}
		return 0, time.Time{}, "", err
	}
	return attrs.Size, attrs.Updated, attrs.ContentType, nil
}

func (s *storageBucketClient) OpenObjectReader(ctx context.Context, bucket, object string) (io.ReadCloser, error) {
	rc, err := s.client.Bucket(bucket).Object(object).NewReader(ctx)
	if err != nil {
		if errors.Is(err, storage.ErrObjectNotExist) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return rc, nil
}

// GCSConfig configures a GCSProvider backed by an LRUCache and singleflight deduplication.
type GCSConfig struct {
	Bucket        string
	Prefix        string
	Client        GCSBucketClient
	Cache         *LRUCache
	FFmpegBin     string
	DisableFFmpeg bool
}

// GCSProvider fetches tracks from Google Cloud Storage into an LRUCache with singleflight
// deduplication so concurrent HTTP Range requests fetch each object only once.
type GCSProvider struct {
	bucket       string
	prefix       string
	client       GCSBucketClient
	cache        *LRUCache
	ffmpegBin    string
	niceBin      string
	transcodeSem chan struct{}
	sf           singleflight.Group
}

// NewGCSProvider creates a GCSProvider. If cfg.Client is nil and cfg.Bucket != "",
// the caller should inject a StorageBucketClient or mock GCSBucketClient.
func NewGCSProvider(cfg GCSConfig) (*GCSProvider, error) {
	if cfg.Cache == nil {
		return nil, errors.New("media: GCSProvider requires a non-nil LRUCache")
	}
	prefix := strings.Trim(strings.TrimSpace(cfg.Prefix), "/")
	p := &GCSProvider{
		bucket:       strings.TrimSpace(cfg.Bucket),
		prefix:       prefix,
		client:       cfg.Client,
		cache:        cfg.Cache,
		transcodeSem: make(chan struct{}, 2),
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

func (p *GCSProvider) Name() string {
	return "gcs"
}

func (p *GCSProvider) Capabilities() ProviderCaps {
	return ProviderCaps{
		Local:     false,
		GCS:       p.bucket != "" && p.client != nil,
		Transcode: p.ffmpegBin != "",
	}
}

func (p *GCSProvider) objectKey(relPath string) (string, string, error) {
	safeRel, err := security.SafeRelPath(relPath)
	if err != nil {
		return "", "", ErrNotFound
	}
	if p.prefix == "" {
		return safeRel, safeRel, nil
	}
	joined := path.Clean(p.prefix + "/" + safeRel)
	if !strings.HasPrefix(joined, p.prefix+"/") {
		return "", "", ErrNotFound
	}
	return safeRel, joined, nil
}

func (p *GCSProvider) Resolve(ctx context.Context, track catalog.Track, transcode bool) (*MediaObject, error) {
	if err := CheckTrackPlayable(track); err != nil {
		return nil, err
	}
	if p.bucket == "" || p.client == nil {
		return nil, ErrNotFound
	}

	safeRel, objKey, err := p.objectKey(track.Path)
	if err != nil {
		return nil, err
	}

	rawFmt := resolveTrackFormat(track, safeRel)
	if rawFmt == "m4p" {
		return nil, ErrDRMBlocked
	}
	needsTranscode := trackNeedsTranscode(track, rawFmt, transcode)
	if needsTranscode && p.ffmpegBin == "" {
		return nil, ErrTranscodeUnavailable
	}

	outExt := rawFmt
	if needsTranscode {
		outExt = "mp3"
	}
	if outExt == "" {
		return nil, ErrUnsupported
	}

	rawSum := sha256.Sum256([]byte(fmt.Sprintf("%s/%s|%d", p.bucket, objKey, track.MtimeUnix)))
	rawKey := fmt.Sprintf("gcs_%s.%s", hex.EncodeToString(rawSum[:12]), rawFmt)
	servedKey := rawKey
	if needsTranscode {
		servedKey = fmt.Sprintf("gcstx_%s.mp3", hex.EncodeToString(rawSum[:12]))
	}

	if _, sz, modTime, ok := p.cache.Get(servedKey); ok {
		return p.cachedMediaObject(servedKey, outExt, sz, modTime), nil
	}

	_, err, _ = p.sf.Do(servedKey, func() (any, error) {
		if _, sz, _, ok := p.cache.Get(servedKey); ok {
			return sz, nil
		}
		if !needsTranscode {
			rc, openErr := p.client.OpenObjectReader(ctx, p.bucket, objKey)
			if openErr != nil {
				return nil, openErr
			}
			defer rc.Close()
			_, sz, putErr := p.cache.Put(servedKey, rc)
			return sz, putErr
		}

		if _, _, _, ok := p.cache.Get(rawKey); !ok {
			if _, innerErr, _ := p.sf.Do(rawKey, func() (any, error) {
				if _, sz, _, ok := p.cache.Get(rawKey); ok {
					return sz, nil
				}
				rc, openErr := p.client.OpenObjectReader(ctx, p.bucket, objKey)
				if openErr != nil {
					return nil, openErr
				}
				defer rc.Close()
				_, sz, putErr := p.cache.Put(rawKey, rc)
				return sz, putErr
			}); innerErr != nil {
				return nil, innerErr
			}
		}

		rawPath, _, _, ok := p.cache.Get(rawKey)
		if !ok {
			return nil, ErrNotFound
		}
		_, sz, putErr := p.cache.PutFromWriter(servedKey, func(w io.Writer) error {
			return p.runFFmpegToWriter(ctx, rawPath, w)
		})
		return sz, putErr
	})
	if err != nil {
		return nil, err
	}

	_, sz, modTime, ok := p.cache.Get(servedKey)
	if !ok {
		return nil, ErrNotFound
	}
	return p.cachedMediaObject(servedKey, outExt, sz, modTime), nil
}

func (p *GCSProvider) cachedMediaObject(cacheKey, ext string, size int64, modTime time.Time) *MediaObject {
	etag := fmt.Sprintf("\"%x-%x\"", modTime.UnixNano(), size)
	return &MediaObject{
		Path:        cacheKey,
		ContentType: ContentTypeForExt(ext),
		Ext:         ext,
		Size:        size,
		ModTime:     modTime,
		ETag:        etag,
		Open: func(_ context.Context) (io.ReadSeekCloser, error) {
			f, _, err := p.cache.Open(cacheKey)
			return f, err
		},
	}
}

func (p *GCSProvider) runFFmpegToWriter(ctx context.Context, srcPath string, w io.Writer) error {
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
		return fmt.Errorf("media: gcs ffmpeg transcode failed: %w (%s)", err, strings.TrimSpace(errBuf.String()))
	}
	return nil
}

// ReadArt fetches SHA-256 content-addressed cover art from GCS (with local cache fallback).
func (p *GCSProvider) ReadArt(ctx context.Context, artHash string) ([]byte, string, error) {
	normHash, err := ValidateArtHash(artHash)
	if err != nil || p.bucket == "" || p.client == nil {
		return nil, "", ErrNotFound
	}

	for _, ext := range []string{"jpg", "png", "webp"} {
		cacheKey := "art_" + normHash + "." + ext
		if f, _, err := p.cache.Open(cacheKey); err == nil {
			data, readErr := io.ReadAll(io.LimitReader(f, maxArtBytes+1))
			_ = f.Close()
			if readErr == nil && len(data) <= maxArtBytes {
				return data, ArtContentType(ext), nil
			}
		}
	}

	type artResult struct {
		data []byte
		mime string
	}
	v, err, _ := p.sf.Do("art_"+normHash, func() (any, error) {
		for _, ext := range []string{"jpg", "png", "webp"} {
			objName := path.Join(p.prefix, "art", normHash+"."+ext)
			if p.prefix == "" {
				objName = path.Join("art", normHash+"."+ext)
			}
			rc, openErr := p.client.OpenObjectReader(ctx, p.bucket, objName)
			if openErr != nil {
				if errors.Is(openErr, ErrNotFound) || errors.Is(openErr, os.ErrNotExist) {
					continue
				}
				return nil, openErr
			}
			data, readErr := io.ReadAll(io.LimitReader(rc, maxArtBytes+1))
			_ = rc.Close()
			if readErr != nil || len(data) > maxArtBytes {
				continue
			}
			_, _ = p.cache.PutBytes("art_"+normHash+"."+ext, data)
			return artResult{data: data, mime: ArtContentType(ext)}, nil
		}
		return nil, ErrNotFound
	})
	if err != nil {
		return nil, "", err
	}
	res := v.(artResult)
	return res.data, res.mime, nil
}
