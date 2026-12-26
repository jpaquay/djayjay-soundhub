package profile

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite"

	"github.com/jpaquay/djayjay-soundhub/internal/auth"
)

var memProfileCounter atomic.Uint64

const profileSchemaSQL = `
CREATE TABLE IF NOT EXISTS profiles (
	uid TEXT PRIMARY KEY,
	email TEXT NOT NULL DEFAULT '',
	display_name TEXT NOT NULL DEFAULT '',
	auth_method TEXT NOT NULL DEFAULT '',
	preferences_json TEXT NOT NULL DEFAULT '{}',
	midi_mappings_json TEXT NOT NULL DEFAULT '{}',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	last_seen_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS profile_crates (
	uid TEXT NOT NULL REFERENCES profiles(uid) ON DELETE CASCADE,
	id TEXT NOT NULL,
	name TEXT NOT NULL,
	tracks_json TEXT NOT NULL DEFAULT '[]',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	PRIMARY KEY (uid, id)
);

CREATE TABLE IF NOT EXISTS profile_cues (
	uid TEXT NOT NULL REFERENCES profiles(uid) ON DELETE CASCADE,
	track_key TEXT NOT NULL,
	bpm REAL NOT NULL DEFAULT 0,
	key_camelot TEXT NOT NULL DEFAULT '',
	mix_in_ms INTEGER NOT NULL DEFAULT 0,
	mix_out_ms INTEGER NOT NULL DEFAULT 0,
	hot_cues_json TEXT NOT NULL DEFAULT '[]',
	updated_at TEXT NOT NULL,
	PRIMARY KEY (uid, track_key)
);

CREATE TABLE IF NOT EXISTS profile_settings (
	uid TEXT NOT NULL,
	key TEXT NOT NULL,
	value TEXT NOT NULL DEFAULT '',
	updated_at TEXT NOT NULL,
	PRIMARY KEY (uid, key)
);
`

// SQLiteStore implements Store locally on modernc.org/sqlite with strict uid isolation.
type SQLiteStore struct {
	db      *sql.DB
	writeMu sync.Mutex
}

// OpenSQLite opens or creates the local SQLite profile store at dbPath (or ":memory:").
func OpenSQLite(dbPath string) (*SQLiteStore, error) {
	if strings.TrimSpace(dbPath) == "" {
		return nil, fmt.Errorf("%w: empty profile sqlite path", ErrInvalid)
	}

	var dsn string
	if dbPath == ":memory:" || strings.HasPrefix(dbPath, "file::memory:") {
		id := memProfileCounter.Add(1)
		dsn = fmt.Sprintf(
			"file:djayjay_profiles_%d?mode=memory&cache=shared&_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)",
			id,
		)
	} else {
		if dir := filepath.Dir(dbPath); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o750); err != nil {
				return nil, fmt.Errorf("profile sqlite mkdir: %w", err)
			}
		}
		abs, err := filepath.Abs(dbPath)
		if err != nil {
			return nil, fmt.Errorf("profile sqlite abs path: %w", err)
		}
		u := url.URL{Scheme: "file", Path: abs}
		q := u.Query()
		q.Add("_pragma", "journal_mode(WAL)")
		q.Add("_pragma", "busy_timeout(5000)")
		q.Add("_pragma", "foreign_keys(ON)")
		q.Add("_pragma", "synchronous(NORMAL)")
		u.RawQuery = q.Encode()
		dsn = u.String()
	}

	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open profile sqlite: %w", err)
	}
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(4)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping profile sqlite: %w", err)
	}
	if _, err := db.ExecContext(ctx, profileSchemaSQL); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("init profile schema: %w", err)
	}
	return &SQLiteStore{db: db}, nil
}

func (s *SQLiteStore) Backend() string { return "sqlite" }

func (s *SQLiteStore) Ping(ctx context.Context) error {
	return s.db.PingContext(ctx)
}

func (s *SQLiteStore) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

func (s *SQLiteStore) EnsureProfile(ctx context.Context, uid string, p *auth.Principal) (*Profile, error) {
	cleanUID, err := ValidateDocID(uid)
	if err != nil {
		return nil, ErrUnauthorized
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	now := nowRFC3339()
	email := ""
	method := ""
	if p != nil {
		email = strings.ToLower(sanitizeText(p.Email, 160))
		method = sanitizeText(p.AuthMethod, 32)
	}
	name := defaultDisplayName(p)

	var existing Profile
	var prefsRaw, midiRaw string
	err = s.db.QueryRowContext(
		ctx,
		`SELECT uid, email, display_name, auth_method, preferences_json, midi_mappings_json, created_at, updated_at, last_seen_at FROM profiles WHERE uid = ?`,
		cleanUID,
	).Scan(
		&existing.UID, &existing.Email, &existing.DisplayName, &existing.AuthMethod,
		&prefsRaw, &midiRaw, &existing.CreatedAt, &existing.UpdatedAt, &existing.LastSeenAt,
	)

	if errors.Is(err, sql.ErrNoRows) {
		defPrefs := DefaultPreferences()
		prefsB, _ := json.Marshal(defPrefs)
		_, insErr := s.db.ExecContext(
			ctx,
			`INSERT INTO profiles (uid, email, display_name, auth_method, preferences_json, midi_mappings_json, created_at, updated_at, last_seen_at) VALUES (?, ?, ?, ?, ?, '{}', ?, ?, ?)`,
			cleanUID, email, name, method, string(prefsB), now, now, now,
		)
		if insErr != nil {
			return nil, insErr
		}
		return s.getProfileLocked(ctx, cleanUID)
	}
	if err != nil {
		return nil, err
	}

	if email == "" {
		email = existing.Email
	}
	if method == "" {
		method = existing.AuthMethod
	}
	if _, updErr := s.db.ExecContext(
		ctx,
		`UPDATE profiles SET email = ?, auth_method = ?, last_seen_at = ? WHERE uid = ?`,
		email, method, now, cleanUID,
	); updErr != nil {
		return nil, updErr
	}
	return s.getProfileLocked(ctx, cleanUID)
}

func (s *SQLiteStore) GetProfile(ctx context.Context, uid string) (*Profile, error) {
	cleanUID, err := ValidateDocID(uid)
	if err != nil {
		return nil, ErrUnauthorized
	}
	return s.getProfileLocked(ctx, cleanUID)
}

func (s *SQLiteStore) getProfileLocked(ctx context.Context, uid string) (*Profile, error) {
	var p Profile
	var prefsRaw, midiRaw string
	err := s.db.QueryRowContext(
		ctx,
		`SELECT uid, email, display_name, auth_method, preferences_json, midi_mappings_json, created_at, updated_at, last_seen_at FROM profiles WHERE uid = ?`,
		uid,
	).Scan(&p.UID, &p.Email, &p.DisplayName, &p.AuthMethod, &prefsRaw, &midiRaw, &p.CreatedAt, &p.UpdatedAt, &p.LastSeenAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}

	p.Preferences = DefaultPreferences()
	if prefsRaw != "" {
		_ = json.Unmarshal([]byte(prefsRaw), &p.Preferences)
	}
	p.MIDIMappings = map[string]string{}
	if midiRaw != "" {
		_ = json.Unmarshal([]byte(midiRaw), &p.MIDIMappings)
	}
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM profile_crates WHERE uid = ?`, uid).Scan(&p.CratesCount)
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM profile_cues WHERE uid = ?`, uid).Scan(&p.CuesCount)
	return &p, nil
}

func (s *SQLiteStore) UpdateProfile(ctx context.Context, uid string, displayName *string, prefs *Preferences, midi map[string]string) (*Profile, error) {
	cleanUID, err := ValidateDocID(uid)
	if err != nil {
		return nil, ErrUnauthorized
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	cur, err := s.getProfileLocked(ctx, cleanUID)
	if err != nil {
		return nil, err
	}

	nextName := cur.DisplayName
	if displayName != nil {
		clean := SanitizeDisplayName(*displayName)
		if clean == "" {
			return nil, fmt.Errorf("%w: display_name cannot be empty", ErrInvalid)
		}
		nextName = clean
	}

	nextPrefs := cur.Preferences
	if prefs != nil {
		validated, verr := ValidatePreferences(*prefs)
		if verr != nil {
			return nil, verr
		}
		nextPrefs = validated
	}

	nextMIDI := cur.MIDIMappings
	if midi != nil {
		validated, merr := ValidateMIDIMappings(midi)
		if merr != nil {
			return nil, merr
		}
		nextMIDI = validated
	}

	prefsB, _ := json.Marshal(nextPrefs)
	midiB, _ := json.Marshal(nextMIDI)
	now := nowRFC3339()

	if _, err := s.db.ExecContext(
		ctx,
		`UPDATE profiles SET display_name = ?, preferences_json = ?, midi_mappings_json = ?, updated_at = ?, last_seen_at = ? WHERE uid = ?`,
		nextName, string(prefsB), string(midiB), now, now, cleanUID,
	); err != nil {
		return nil, err
	}
	return s.getProfileLocked(ctx, cleanUID)
}

func (s *SQLiteStore) DeleteProfile(ctx context.Context, uid string) error {
	cleanUID, err := ValidateDocID(uid)
	if err != nil {
		return ErrUnauthorized
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	res, err := s.db.ExecContext(ctx, `DELETE FROM profiles WHERE uid = ?`, cleanUID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *SQLiteStore) ListCrates(ctx context.Context, uid string) ([]SavedCrate, error) {
	cleanUID, err := ValidateDocID(uid)
	if err != nil {
		return nil, ErrUnauthorized
	}
	rows, err := s.db.QueryContext(
		ctx,
		`SELECT id, name, tracks_json, created_at, updated_at FROM profile_crates WHERE uid = ? ORDER BY updated_at DESC, id ASC`,
		cleanUID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []SavedCrate{}
	for rows.Next() {
		var c SavedCrate
		var tracksRaw string
		if err := rows.Scan(&c.ID, &c.Name, &tracksRaw, &c.CreatedAt, &c.UpdatedAt); err != nil {
			return nil, err
		}
		c.Tracks = []SavedCrateTrack{}
		if tracksRaw != "" {
			_ = json.Unmarshal([]byte(tracksRaw), &c.Tracks)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *SQLiteStore) SaveCrate(ctx context.Context, uid string, crate SavedCrate) (*SavedCrate, error) {
	cleanUID, err := ValidateDocID(uid)
	if err != nil {
		return nil, ErrUnauthorized
	}
	clean, err := ValidateCrate(crate)
	if err != nil {
		return nil, err
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	if clean.ID == "" {
		clean.ID = newID("crate_")
	}
	var existingCreated string
	err = s.db.QueryRowContext(
		ctx,
		`SELECT created_at FROM profile_crates WHERE uid = ? AND id = ?`,
		cleanUID, clean.ID,
	).Scan(&existingCreated)
	isNew := errors.Is(err, sql.ErrNoRows)
	if err != nil && !isNew {
		return nil, err
	}
	if isNew {
		if _, err := s.db.ExecContext(
			ctx,
			`INSERT OR IGNORE INTO profiles (uid, created_at, updated_at, last_seen_at) VALUES (?, ?, ?, ?)`,
			cleanUID, nowRFC3339(), nowRFC3339(), nowRFC3339(),
		); err != nil {
			return nil, err
		}
		var count int
		if cerr := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM profile_crates WHERE uid = ?`, cleanUID).Scan(&count); cerr != nil {
			return nil, cerr
		}
		if count >= MaxCratesPerUser {
			return nil, fmt.Errorf("%w: max %d crates per profile", ErrQuotaExceeded, MaxCratesPerUser)
		}
	}

	now := nowRFC3339()
	if existingCreated == "" {
		existingCreated = now
	}
	clean.CreatedAt = existingCreated
	clean.UpdatedAt = now
	tracksB, _ := json.Marshal(clean.Tracks)

	if _, err := s.db.ExecContext(
		ctx,
		`INSERT INTO profile_crates (uid, id, name, tracks_json, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)
		 ON CONFLICT(uid, id) DO UPDATE SET name = excluded.name, tracks_json = excluded.tracks_json, updated_at = excluded.updated_at`,
		cleanUID, clean.ID, clean.Name, string(tracksB), clean.CreatedAt, clean.UpdatedAt,
	); err != nil {
		return nil, err
	}
	return &clean, nil
}

func (s *SQLiteStore) DeleteCrate(ctx context.Context, uid, crateID string) error {
	cleanUID, err := ValidateDocID(uid)
	if err != nil {
		return ErrUnauthorized
	}
	cleanID, err := ValidateDocID(crateID)
	if err != nil {
		return err
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	res, err := s.db.ExecContext(ctx, `DELETE FROM profile_crates WHERE uid = ? AND id = ?`, cleanUID, cleanID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *SQLiteStore) ListTrackCues(ctx context.Context, uid string) ([]TrackCues, error) {
	cleanUID, err := ValidateDocID(uid)
	if err != nil {
		return nil, ErrUnauthorized
	}
	rows, err := s.db.QueryContext(
		ctx,
		`SELECT track_key, bpm, key_camelot, mix_in_ms, mix_out_ms, hot_cues_json, updated_at FROM profile_cues WHERE uid = ? ORDER BY updated_at DESC`,
		cleanUID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []TrackCues{}
	for rows.Next() {
		var tc TrackCues
		var cuesRaw string
		if err := rows.Scan(&tc.TrackKey, &tc.BPM, &tc.KeyCamelot, &tc.MixInMs, &tc.MixOutMs, &cuesRaw, &tc.UpdatedAt); err != nil {
			return nil, err
		}
		tc.HotCues = []HotCue{}
		if cuesRaw != "" {
			_ = json.Unmarshal([]byte(cuesRaw), &tc.HotCues)
		}
		out = append(out, tc)
	}
	return out, rows.Err()
}

func (s *SQLiteStore) GetTrackCues(ctx context.Context, uid, trackKey string) (*TrackCues, error) {
	cleanUID, err := ValidateDocID(uid)
	if err != nil {
		return nil, ErrUnauthorized
	}
	cleanKey, err := ValidateDocID(trackKey)
	if err != nil {
		return nil, err
	}
	var tc TrackCues
	var cuesRaw string
	err = s.db.QueryRowContext(
		ctx,
		`SELECT track_key, bpm, key_camelot, mix_in_ms, mix_out_ms, hot_cues_json, updated_at FROM profile_cues WHERE uid = ? AND track_key = ?`,
		cleanUID, cleanKey,
	).Scan(&tc.TrackKey, &tc.BPM, &tc.KeyCamelot, &tc.MixInMs, &tc.MixOutMs, &cuesRaw, &tc.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	tc.HotCues = []HotCue{}
	if cuesRaw != "" {
		_ = json.Unmarshal([]byte(cuesRaw), &tc.HotCues)
	}
	return &tc, nil
}

func (s *SQLiteStore) PutTrackCues(ctx context.Context, uid string, cues TrackCues) (*TrackCues, error) {
	cleanUID, err := ValidateDocID(uid)
	if err != nil {
		return nil, ErrUnauthorized
	}
	clean, err := ValidateTrackCues(cues)
	if err != nil {
		return nil, err
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	var exists int
	_ = s.db.QueryRowContext(
		ctx,
		`SELECT 1 FROM profile_cues WHERE uid = ? AND track_key = ?`,
		cleanUID, clean.TrackKey,
	).Scan(&exists)
	if exists == 0 {
		if _, err := s.db.ExecContext(
			ctx,
			`INSERT OR IGNORE INTO profiles (uid, created_at, updated_at, last_seen_at) VALUES (?, ?, ?, ?)`,
			cleanUID, nowRFC3339(), nowRFC3339(), nowRFC3339(),
		); err != nil {
			return nil, err
		}
		var count int
		if cerr := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM profile_cues WHERE uid = ?`, cleanUID).Scan(&count); cerr != nil {
			return nil, cerr
		}
		if count >= MaxCuesPerUser {
			return nil, fmt.Errorf("%w: max %d saved track cues per profile", ErrQuotaExceeded, MaxCuesPerUser)
		}
	}

	clean.UpdatedAt = nowRFC3339()
	cuesB, _ := json.Marshal(clean.HotCues)
	if _, err := s.db.ExecContext(
		ctx,
		`INSERT INTO profile_cues (uid, track_key, bpm, key_camelot, mix_in_ms, mix_out_ms, hot_cues_json, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(uid, track_key) DO UPDATE SET bpm = excluded.bpm, key_camelot = excluded.key_camelot, mix_in_ms = excluded.mix_in_ms, mix_out_ms = excluded.mix_out_ms, hot_cues_json = excluded.hot_cues_json, updated_at = excluded.updated_at`,
		cleanUID, clean.TrackKey, clean.BPM, clean.KeyCamelot, clean.MixInMs, clean.MixOutMs, string(cuesB), clean.UpdatedAt,
	); err != nil {
		return nil, err
	}
	return &clean, nil
}

func (s *SQLiteStore) DeleteTrackCues(ctx context.Context, uid, trackKey string) error {
	cleanUID, err := ValidateDocID(uid)
	if err != nil {
		return ErrUnauthorized
	}
	cleanKey, err := ValidateDocID(trackKey)
	if err != nil {
		return err
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	res, err := s.db.ExecContext(ctx, `DELETE FROM profile_cues WHERE uid = ? AND track_key = ?`, cleanUID, cleanKey)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *SQLiteStore) GetSetting(ctx context.Context, uid, key string) (string, error) {
	cleanUID, err := ValidateDocID(uid)
	if err != nil {
		return "", ErrUnauthorized
	}
	cleanKey, err := ValidateDocID(key)
	if err != nil {
		return "", err
	}
	var val string
	err = s.db.QueryRowContext(
		ctx,
		`SELECT value FROM profile_settings WHERE uid = ? AND key = ?`,
		cleanUID, cleanKey,
	).Scan(&val)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return val, err
}

func (s *SQLiteStore) SetSetting(ctx context.Context, uid, key, value string) error {
	cleanUID, err := ValidateDocID(uid)
	if err != nil {
		return ErrUnauthorized
	}
	cleanKey, err := ValidateDocID(key)
	if err != nil {
		return err
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err = s.db.ExecContext(
		ctx,
		`INSERT INTO profile_settings (uid, key, value, updated_at) VALUES (?, ?, ?, ?)
		 ON CONFLICT(uid, key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		cleanUID, cleanKey, value, nowRFC3339(),
	)
	return err
}

func (s *SQLiteStore) IsSessionRevoked(ctx context.Context, uid string, issuedAtNano int64) bool {
	val, err := s.GetSetting(ctx, uid, SettingSessionRevokedAfter)
	if err != nil || val == "" {
		return false
	}
	revokedAfter, perr := strconv.ParseInt(strings.TrimSpace(val), 10, 64)
	if perr != nil || revokedAfter <= 0 {
		return false
	}
	return issuedAtNano <= revokedAfter
}

func (s *SQLiteStore) RevokeSessionsBefore(ctx context.Context, uid string, revokedAtNano int64) error {
	return s.SetSetting(ctx, uid, SettingSessionRevokedAfter, strconv.FormatInt(revokedAtNano, 10))
}
