package profile

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"strings"
	"time"

	"github.com/jpaquay/djayjay-soundhub/internal/auth"
)

// Store defines the multi-tenant profile, cloud crate, hot cue, and session-revocation store.
type Store interface {
	Backend() string
	Ping(ctx context.Context) error
	Close() error

	EnsureProfile(ctx context.Context, uid string, p *auth.Principal) (*Profile, error)
	GetProfile(ctx context.Context, uid string) (*Profile, error)
	UpdateProfile(ctx context.Context, uid string, displayName *string, prefs *Preferences, midi map[string]string) (*Profile, error)
	DeleteProfile(ctx context.Context, uid string) error

	ListCrates(ctx context.Context, uid string) ([]SavedCrate, error)
	SaveCrate(ctx context.Context, uid string, crate SavedCrate) (*SavedCrate, error)
	DeleteCrate(ctx context.Context, uid, crateID string) error

	ListTrackCues(ctx context.Context, uid string) ([]TrackCues, error)
	GetTrackCues(ctx context.Context, uid, trackKey string) (*TrackCues, error)
	PutTrackCues(ctx context.Context, uid string, cues TrackCues) (*TrackCues, error)
	DeleteTrackCues(ctx context.Context, uid, trackKey string) error

	GetSetting(ctx context.Context, uid, key string) (string, error)
	SetSetting(ctx context.Context, uid, key, value string) error
	IsSessionRevoked(ctx context.Context, uid string, issuedAtNano int64) bool
	RevokeSessionsBefore(ctx context.Context, uid string, revokedAtNano int64) error
}

func nowRFC3339() string {
	return time.Now().UTC().Format(time.RFC3339Nano)
}

func newID(prefix string) string {
	buf := make([]byte, 8)
	_, _ = rand.Read(buf)
	return prefix + hex.EncodeToString(buf)
}

func defaultDisplayName(p *auth.Principal) string {
	if p == nil {
		return "Guest DJ"
	}
	if name := SanitizeDisplayName(p.Name); name != "" {
		return name
	}
	if email := strings.TrimSpace(p.Email); email != "" {
		if at := strings.IndexByte(email, '@'); at > 0 {
			if clean := SanitizeDisplayName(email[:at]); clean != "" {
				return clean
			}
		}
		return SanitizeDisplayName(email)
	}
	return "DJ"
}
