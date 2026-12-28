package media

import (
	"context"
	"errors"
	"io"
	"os/exec"
	"path"
	"strings"
	"time"

	"github.com/jpaquay/djayjay-soundhub/internal/catalog"
)

// Sentinel errors returned by media providers and caches.
var (
	ErrDRMBlocked           = errors.New("media: drm protected track")
	ErrNotFound             = errors.New("media: track or asset not found")
	ErrTranscodeUnavailable = errors.New("media: transcode unavailable")
	ErrUnsupported          = errors.New("media: unsupported format or operation")
	ErrDiskFull             = errors.New("media: cache disk space below minimum")
)

// MediaObject represents a resolved playable audio stream or cached file.
type MediaObject struct {
	Path        string
	ContentType string
	Ext         string
	Size        int64
	ModTime     time.Time
	ETag        string
	Open        func(ctx context.Context) (io.ReadSeekCloser, error)
}

// ProviderCaps advertises which media backends and transcoding features are active.
type ProviderCaps struct {
	Local     bool `json:"local"`
	GCS       bool `json:"gcs"`
	SFTP      bool `json:"sftp"`
	Transcode bool `json:"transcode"`
}

// Provider resolves tracks into seekable MediaObjects and retrieves cover art.
type Provider interface {
	Name() string
	Resolve(ctx context.Context, track catalog.Track, transcode bool) (*MediaObject, error)
	ReadArt(ctx context.Context, artHash string) ([]byte, string, error)
	Capabilities() ProviderCaps
}

var mimeByExt = map[string]string{
	"mp3":  "audio/mpeg",
	"m4a":  "audio/mp4",
	"mp4":  "audio/mp4",
	"aac":  "audio/aac",
	"ogg":  "audio/ogg",
	"opus": "audio/opus",
	"wav":  "audio/wav",
	"aiff": "audio/aiff",
	"aif":  "audio/aiff",
	"flac": "audio/flac",
	"wma":  "audio/x-ms-wma",
}

var artMimeByExt = map[string]string{
	"jpg":  "image/jpeg",
	"jpeg": "image/jpeg",
	"png":  "image/png",
	"webp": "image/webp",
}

// ContentTypeForExt returns the HTTP Content-Type for an audio file extension.
func ContentTypeForExt(ext string) string {
	norm := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(ext)), ".")
	if mime, ok := mimeByExt[norm]; ok {
		return mime
	}
	return "application/octet-stream"
}

// ArtContentType returns the HTTP Content-Type for a cover art extension.
func ArtContentType(ext string) string {
	norm := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(ext)), ".")
	if mime, ok := artMimeByExt[norm]; ok {
		return mime
	}
	return "application/octet-stream"
}

// ValidateArtHash verifies that artHash is a valid 64-character hex SHA-256 digest
// and returns the canonical lowercase form.
func ValidateArtHash(artHash string) (string, error) {
	h := strings.TrimSpace(artHash)
	if len(h) != 64 {
		return "", ErrNotFound
	}
	for i := 0; i < len(h); i++ {
		c := h[i]
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
		if !isHex {
			return "", ErrNotFound
		}
	}
	return strings.ToLower(h), nil
}

// CheckTrackPlayable enforces the DRM and unsupported-format gates on a track.
func CheckTrackPlayable(track catalog.Track) error {
	reason := strings.ToLower(strings.TrimSpace(track.PlayableReason))
	fmtNorm := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(track.Format)), ".")
	extNorm := strings.TrimPrefix(strings.ToLower(path.Ext(strings.TrimSpace(track.Path))), ".")

	if reason == "drm_m4p" || fmtNorm == "m4p" || extNorm == "m4p" {
		return ErrDRMBlocked
	}
	if reason == "unsupported" {
		return ErrUnsupported
	}
	return nil
}

func resolveTrackFormat(track catalog.Track, relPath string) string {
	fmtNorm := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(track.Format)), ".")
	if fmtNorm != "" {
		return fmtNorm
	}
	if relPath != "" {
		return strings.TrimPrefix(strings.ToLower(path.Ext(relPath)), ".")
	}
	return strings.TrimPrefix(strings.ToLower(path.Ext(track.Path)), ".")
}

func trackNeedsTranscode(track catalog.Track, rawFmt string, transcode bool) bool {
	reason := strings.ToLower(strings.TrimSpace(track.PlayableReason))
	if reason == "transcode" || reason == "transcode_mp3" {
		return rawFmt != "mp3"
	}
	return transcode && rawFmt != "mp3"
}

func resolveFFmpegBins(disableFFmpeg bool, customBin string) (ffmpegBin, niceBin string) {
	if disableFFmpeg {
		return "", ""
	}
	if strings.TrimSpace(customBin) != "" {
		if resolved, err := exec.LookPath(strings.TrimSpace(customBin)); err == nil {
			ffmpegBin = resolved
		}
	} else if resolved, err := exec.LookPath("ffmpeg"); err == nil {
		ffmpegBin = resolved
	}
	if ffmpegBin != "" {
		if nicePath, err := exec.LookPath("nice"); err == nil {
			niceBin = nicePath
		}
	}
	return ffmpegBin, niceBin
}
