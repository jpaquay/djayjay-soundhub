package profile

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jpaquay/djayjay-soundhub/internal/auth"
)

const (
	MaxCratesPerUser           = 50
	MaxTracksPerCrate          = 250
	MaxCuesPerUser             = 500
	MaxHotCuesPerTrack         = 8
	MaxMIDIMappings            = 32
	SettingSessionRevokedAfter = "session_revoked_after"
)

var (
	ErrUnauthorized  = errors.New("profile: unauthorized principal")
	ErrNotFound      = errors.New("profile: not found")
	ErrInvalid       = errors.New("profile: invalid input")
	ErrQuotaExceeded = errors.New("profile: quota exceeded")
)

// Preferences holds user-tunable DJ booth preferences persisted per tenant.
type Preferences struct {
	Theme              string `json:"theme" firestore:"theme"`
	Density            string `json:"density" firestore:"density"`
	WaveZoomSec        int    `json:"wave_zoom_sec" firestore:"wave_zoom_sec"`
	AutoGainTargetLUFS int    `json:"auto_gain_target_lufs" firestore:"auto_gain_target_lufs"`
	CrossfaderMode     string `json:"crossfader_mode" firestore:"crossfader_mode"`
	RoutingMode        string `json:"routing_mode" firestore:"routing_mode"`
	PreferredSinkLabel string `json:"preferred_sink_label" firestore:"preferred_sink_label"`
	KeyLockDefault     bool   `json:"key_lock_default" firestore:"key_lock_default"`
	QuantizeDefault    bool   `json:"quantize_default" firestore:"quantize_default"`
}

// Profile represents a persistent authenticated user profile.
type Profile struct {
	UID          string            `json:"uid" firestore:"uid"`
	Email        string            `json:"email" firestore:"email"`
	DisplayName  string            `json:"display_name" firestore:"display_name"`
	AuthMethod   string            `json:"auth_method" firestore:"auth_method"`
	Preferences  Preferences       `json:"preferences" firestore:"preferences"`
	MIDIMappings map[string]string `json:"midi_mappings" firestore:"midi_mappings"`
	CratesCount  int               `json:"crates_count,omitempty" firestore:"-"`
	CuesCount    int               `json:"cues_count,omitempty" firestore:"-"`
	CreatedAt    string            `json:"created_at" firestore:"created_at"`
	UpdatedAt    string            `json:"updated_at" firestore:"updated_at"`
	LastSeenAt   string            `json:"last_seen_at" firestore:"last_seen_at"`
}

// SavedCrateTrack describes a track reference stored inside a cloud crate.
type SavedCrateTrack struct {
	ID          string  `json:"id,omitempty" firestore:"id,omitempty"`
	Source      string  `json:"source" firestore:"source"`
	LocalKey    string  `json:"local_key,omitempty" firestore:"local_key,omitempty"`
	Title       string  `json:"title" firestore:"title"`
	Artist      string  `json:"artist" firestore:"artist"`
	BPM         float64 `json:"bpm,omitempty" firestore:"bpm,omitempty"`
	KeyCamelot  string  `json:"key_camelot,omitempty" firestore:"key_camelot,omitempty"`
	DurationSec float64 `json:"duration_sec,omitempty" firestore:"duration_sec,omitempty"`
}

// SavedCrate holds a user's persisted crate / mix set list.
type SavedCrate struct {
	ID        string            `json:"id" firestore:"id"`
	Name      string            `json:"name" firestore:"name"`
	Tracks    []SavedCrateTrack `json:"tracks" firestore:"tracks"`
	CreatedAt string            `json:"created_at" firestore:"created_at"`
	UpdatedAt string            `json:"updated_at" firestore:"updated_at"`
}

// HotCue stores one saved hot-cue marker (slots 0..7).
type HotCue struct {
	Index     int     `json:"index" firestore:"index"`
	PosSec    float64 `json:"pos_sec" firestore:"pos_sec"`
	Label     string  `json:"label,omitempty" firestore:"label,omitempty"`
	ColorSlot int     `json:"color_slot,omitempty" firestore:"color_slot,omitempty"`
}

// TrackCues stores user-saved cue points and BPM/key overrides for a single track key.
type TrackCues struct {
	TrackKey   string   `json:"track_key" firestore:"track_key"`
	BPM        float64  `json:"bpm,omitempty" firestore:"bpm,omitempty"`
	KeyCamelot string   `json:"key_camelot,omitempty" firestore:"key_camelot,omitempty"`
	MixInMs    int      `json:"mix_in_ms,omitempty" firestore:"mix_in_ms,omitempty"`
	MixOutMs   int      `json:"mix_out_ms,omitempty" firestore:"mix_out_ms,omitempty"`
	HotCues    []HotCue `json:"hot_cues" firestore:"hot_cues"`
	UpdatedAt  string   `json:"updated_at" firestore:"updated_at"`
}

// ProfileExport bundles a user's complete portable profile export.
type ProfileExport struct {
	Profile   Profile      `json:"profile"`
	Crates    []SavedCrate `json:"crates"`
	TrackCues []TrackCues  `json:"track_cues"`
	Backend   string       `json:"backend"`
}

// DefaultPreferences returns clean defaults matching the initial booth state.
func DefaultPreferences() Preferences {
	return Preferences{
		Theme:              "glass",
		Density:            "pro",
		WaveZoomSec:        8,
		AutoGainTargetLUFS: -14,
		CrossfaderMode:     "smooth",
		RoutingMode:        "auto",
		KeyLockDefault:     false,
		QuantizeDefault:    true,
	}
}

// TenantID derives a stable, path-safe Firestore/SQLite tenant UID for authenticated principals.
// Google OAuth and Cloud IAP share canonical "g_<numeric_sub>" IDs for the same Google account.
// Demo, LAN, and anonymous principals fail closed with ErrUnauthorized.
func TenantID(p *auth.Principal) (string, error) {
	if p == nil {
		return "", ErrUnauthorized
	}
	method := strings.ToLower(strings.TrimSpace(p.AuthMethod))
	sub := strings.TrimSpace(p.Subject)
	if sub == "" || method == "" || method == "demo" || method == "lan" {
		return "", ErrUnauthorized
	}
	if method == "none" {
		if sub == "local" {
			return "local", nil
		}
		return "", ErrUnauthorized
	}

	if method == "google-oauth" || method == "iap" {
		cleanSub := strings.TrimPrefix(sub, "accounts.google.com:")
		if isASCIIDigits(cleanSub) {
			return "g_" + cleanSub, nil
		}
	}

	seed := method + ":" + strings.ToLower(sub)
	sum := sha256.Sum256([]byte(seed))
	return "u_" + hex.EncodeToString(sum[:16]), nil
}

// ValidateDocID ensures document IDs contain only safe filename/Firestore ID characters
// and cannot traverse collections or contain NUL/control bytes.
func ValidateDocID(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 128 || s == "." || s == ".." {
		return "", fmt.Errorf("%w: invalid identifier", ErrInvalid)
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		valid := (c >= 'a' && c <= 'z') ||
			(c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') ||
			c == '.' || c == '_' || c == '-' || c == ':'
		if !valid {
			return "", fmt.Errorf("%w: invalid character in identifier", ErrInvalid)
		}
	}
	return s, nil
}

// SanitizeDisplayName strips control characters and bounds display names to 80 runes.
func SanitizeDisplayName(raw string) string {
	return sanitizeText(raw, 80)
}

// ValidatePreferences normalizes and validates user preferences.
func ValidatePreferences(in Preferences) (Preferences, error) {
	def := DefaultPreferences()
	out := in

	if strings.TrimSpace(out.Theme) == "" {
		out.Theme = def.Theme
	}
	switch strings.ToLower(strings.TrimSpace(out.Theme)) {
	case "glass", "oled", "daylight":
		out.Theme = strings.ToLower(strings.TrimSpace(out.Theme))
	default:
		return Preferences{}, fmt.Errorf("%w: invalid theme %q", ErrInvalid, in.Theme)
	}

	if strings.TrimSpace(out.Density) == "" {
		out.Density = def.Density
	}
	switch strings.ToLower(strings.TrimSpace(out.Density)) {
	case "pro", "party", "beatbox":
		out.Density = strings.ToLower(strings.TrimSpace(out.Density))
	case "automix":
		out.Density = "party"
	default:
		return Preferences{}, fmt.Errorf("%w: invalid density %q", ErrInvalid, in.Density)
	}

	if out.WaveZoomSec == 0 {
		out.WaveZoomSec = def.WaveZoomSec
	}
	switch out.WaveZoomSec {
	case 4, 8, 16:
	default:
		return Preferences{}, fmt.Errorf("%w: invalid wave_zoom_sec %d", ErrInvalid, in.WaveZoomSec)
	}

	if out.AutoGainTargetLUFS == 0 {
		out.AutoGainTargetLUFS = def.AutoGainTargetLUFS
	}
	switch out.AutoGainTargetLUFS {
	case -14, -9:
	default:
		return Preferences{}, fmt.Errorf("%w: invalid auto_gain_target_lufs %d", ErrInvalid, in.AutoGainTargetLUFS)
	}

	if strings.TrimSpace(out.CrossfaderMode) == "" {
		out.CrossfaderMode = def.CrossfaderMode
	}
	switch strings.ToLower(strings.TrimSpace(out.CrossfaderMode)) {
	case "smooth", "filter", "echo", "cut":
		out.CrossfaderMode = strings.ToLower(strings.TrimSpace(out.CrossfaderMode))
	default:
		return Preferences{}, fmt.Errorf("%w: invalid crossfader_mode %q", ErrInvalid, in.CrossfaderMode)
	}

	if strings.TrimSpace(out.RoutingMode) == "" {
		out.RoutingMode = def.RoutingMode
	}
	switch strings.ToLower(strings.TrimSpace(out.RoutingMode)) {
	case "auto", "direct", "live_relay":
		out.RoutingMode = strings.ToLower(strings.TrimSpace(out.RoutingMode))
	default:
		return Preferences{}, fmt.Errorf("%w: invalid routing_mode %q", ErrInvalid, in.RoutingMode)
	}

	out.PreferredSinkLabel = sanitizeText(out.PreferredSinkLabel, 120)
	return out, nil
}

// ValidateMIDIMappings bounds and sanitizes user MIDI controller Learn bindings.
func ValidateMIDIMappings(in map[string]string) (map[string]string, error) {
	if len(in) == 0 {
		return map[string]string{}, nil
	}
	if len(in) > MaxMIDIMappings {
		return nil, fmt.Errorf("%w: too many MIDI mappings (max %d)", ErrQuotaExceeded, MaxMIDIMappings)
	}
	out := make(map[string]string, len(in))
	for rawKey, rawVal := range in {
		key := strings.TrimSpace(rawKey)
		val := strings.TrimSpace(rawVal)
		if key == "" || len(key) > 40 || val == "" || len(val) > 64 {
			return nil, fmt.Errorf("%w: invalid MIDI mapping entry", ErrInvalid)
		}
		if _, err := ValidateDocID(key); err != nil {
			return nil, fmt.Errorf("%w: invalid MIDI signature", ErrInvalid)
		}
		out[key] = sanitizeText(val, 64)
	}
	return out, nil
}

// ValidateCrate checks crate limits and sanitizes track items.
func ValidateCrate(in SavedCrate) (SavedCrate, error) {
	out := SavedCrate{
		ID:        strings.TrimSpace(in.ID),
		Name:      sanitizeText(in.Name, 80),
		CreatedAt: in.CreatedAt,
		UpdatedAt: in.UpdatedAt,
	}
	if out.Name == "" {
		return SavedCrate{}, fmt.Errorf("%w: crate name is required", ErrInvalid)
	}
	if out.ID != "" {
		id, err := ValidateDocID(out.ID)
		if err != nil {
			return SavedCrate{}, err
		}
		out.ID = id
	}
	if len(in.Tracks) > MaxTracksPerCrate {
		return SavedCrate{}, fmt.Errorf("%w: crate tracks exceed limit %d", ErrQuotaExceeded, MaxTracksPerCrate)
	}

	tracks := make([]SavedCrateTrack, 0, len(in.Tracks))
	for _, tr := range in.Tracks {
		clean := SavedCrateTrack{
			ID:       sanitizeText(tr.ID, 128),
			Source:   strings.ToLower(sanitizeText(tr.Source, 24)),
			LocalKey: sanitizeText(tr.LocalKey, 160),
			Title:    sanitizeText(tr.Title, 160),
			Artist:   sanitizeText(tr.Artist, 160),
		}
		if clean.Source == "" {
			clean.Source = "library"
		}
		switch clean.Source {
		case "demo", "local_file", "library":
		default:
			return SavedCrate{}, fmt.Errorf("%w: invalid crate track source %q", ErrInvalid, tr.Source)
		}
		if math.IsNaN(tr.BPM) || math.IsInf(tr.BPM, 0) || tr.BPM < 0 || tr.BPM > 300 {
			return SavedCrate{}, fmt.Errorf("%w: invalid track BPM", ErrInvalid)
		}
		clean.BPM = tr.BPM
		if math.IsNaN(tr.DurationSec) || math.IsInf(tr.DurationSec, 0) || tr.DurationSec < 0 || tr.DurationSec > 86400 {
			return SavedCrate{}, fmt.Errorf("%w: invalid track duration", ErrInvalid)
		}
		clean.DurationSec = tr.DurationSec
		clean.KeyCamelot = sanitizeText(tr.KeyCamelot, 8)
		if clean.Title == "" && clean.ID == "" && clean.LocalKey == "" {
			continue
		}
		tracks = append(tracks, clean)
	}
	out.Tracks = tracks
	return out, nil
}

// ValidateTrackCues checks per-track hot cue markers and analysis overrides.
func ValidateTrackCues(in TrackCues) (TrackCues, error) {
	key, err := ValidateDocID(in.TrackKey)
	if err != nil {
		return TrackCues{}, err
	}
	if math.IsNaN(in.BPM) || math.IsInf(in.BPM, 0) || in.BPM < 0 || in.BPM > 300 {
		return TrackCues{}, fmt.Errorf("%w: invalid BPM", ErrInvalid)
	}
	if in.MixInMs < 0 || in.MixOutMs < 0 {
		return TrackCues{}, fmt.Errorf("%w: mix cue offsets must be >= 0", ErrInvalid)
	}
	if len(in.HotCues) > MaxHotCuesPerTrack {
		return TrackCues{}, fmt.Errorf("%w: max %d hot cues per track", ErrQuotaExceeded, MaxHotCuesPerTrack)
	}

	seenIdx := make(map[int]bool, len(in.HotCues))
	cues := make([]HotCue, 0, len(in.HotCues))
	for _, hc := range in.HotCues {
		if hc.Index < 0 || hc.Index >= MaxHotCuesPerTrack {
			return TrackCues{}, fmt.Errorf("%w: hot cue index %d out of range", ErrInvalid, hc.Index)
		}
		if math.IsNaN(hc.PosSec) || math.IsInf(hc.PosSec, 0) || hc.PosSec < 0 || hc.PosSec > 86400 {
			return TrackCues{}, fmt.Errorf("%w: invalid hot cue position", ErrInvalid)
		}
		if hc.ColorSlot < 0 || hc.ColorSlot > 8 {
			return TrackCues{}, fmt.Errorf("%w: invalid hot cue color slot", ErrInvalid)
		}
		if seenIdx[hc.Index] {
			continue
		}
		seenIdx[hc.Index] = true
		cues = append(cues, HotCue{
			Index:     hc.Index,
			PosSec:    hc.PosSec,
			Label:     sanitizeText(hc.Label, 40),
			ColorSlot: hc.ColorSlot,
		})
	}

	return TrackCues{
		TrackKey:   key,
		BPM:        in.BPM,
		KeyCamelot: sanitizeText(in.KeyCamelot, 8),
		MixInMs:    in.MixInMs,
		MixOutMs:   in.MixOutMs,
		HotCues:    cues,
		UpdatedAt:  in.UpdatedAt,
	}, nil
}

func isASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func sanitizeText(raw string, maxRunes int) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || maxRunes <= 0 {
		return ""
	}
	var b strings.Builder
	count := 0
	for _, r := range trimmed {
		if count >= maxRunes {
			break
		}
		if r == utf8.RuneError {
			continue
		}
		if unicode.IsControl(r) && r != ' ' {
			continue
		}
		b.WriteRune(r)
		count++
	}
	return strings.TrimSpace(b.String())
}
