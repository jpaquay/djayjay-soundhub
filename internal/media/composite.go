package media

import (
	"context"
	"strings"

	"github.com/jpaquay/djayjay-soundhub/internal/catalog"
)

// CompositeProvider routes track resolution by track.Source ("gcs", "sftp", or "local").
type CompositeProvider struct {
	local *LocalProvider
	gcs   *GCSProvider
	sftp  *SFTPProvider
}

// NewCompositeProvider constructs a CompositeProvider from optional local and GCS providers.
func NewCompositeProvider(local *LocalProvider, gcs *GCSProvider) *CompositeProvider {
	return &CompositeProvider{
		local: local,
		gcs:   gcs,
	}
}

// SetSFTP attaches an optional SFTPProvider for "sftp" catalog tracks.
func (c *CompositeProvider) SetSFTP(sftp *SFTPProvider) {
	if c == nil {
		return
	}
	c.sftp = sftp
}

func (c *CompositeProvider) Name() string {
	return "composite"
}

func (c *CompositeProvider) Capabilities() ProviderCaps {
	var caps ProviderCaps
	if c.local != nil {
		lc := c.local.Capabilities()
		caps.Local = lc.Local
		caps.Transcode = caps.Transcode || lc.Transcode
	}
	if c.gcs != nil {
		gc := c.gcs.Capabilities()
		caps.GCS = gc.GCS
		caps.Transcode = caps.Transcode || gc.Transcode
	}
	if c.sftp != nil {
		sc := c.sftp.Capabilities()
		caps.SFTP = sc.SFTP
		caps.Transcode = caps.Transcode || sc.Transcode
	}
	return caps
}

func (c *CompositeProvider) Resolve(ctx context.Context, track catalog.Track, transcode bool) (*MediaObject, error) {
	if err := CheckTrackPlayable(track); err != nil {
		return nil, err
	}
	switch strings.ToLower(strings.TrimSpace(track.Source)) {
	case "gcs":
		if c.gcs == nil {
			return nil, ErrNotFound
		}
		return c.gcs.Resolve(ctx, track, transcode)
	case "sftp":
		if c.sftp == nil {
			return nil, ErrNotFound
		}
		return c.sftp.Resolve(ctx, track, transcode)
	case "local", "":
		if c.local == nil {
			return nil, ErrNotFound
		}
		return c.local.Resolve(ctx, track, transcode)
	default:
		return nil, ErrUnsupported
	}
}

func (c *CompositeProvider) ReadArt(ctx context.Context, artHash string) ([]byte, string, error) {
	if c.local != nil {
		if data, mime, err := c.local.ReadArt(ctx, artHash); err == nil {
			return data, mime, nil
		}
	}
	if c.gcs != nil {
		if data, mime, err := c.gcs.ReadArt(ctx, artHash); err == nil {
			return data, mime, nil
		}
	}
	return nil, "", ErrNotFound
}
