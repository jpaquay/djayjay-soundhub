package profile

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"cloud.google.com/go/firestore"
	"golang.org/x/sync/singleflight"
	"google.golang.org/api/iterator"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/jpaquay/djayjay-soundhub/internal/auth"
)

const (
	userCacheTTL               = 60 * time.Second
	revokedCacheTTL            = 2 * time.Second
	defaultMaxUserCacheEntries = 512
	defaultCollectionName      = "djayjay_users"
	healthCollectionName       = "djayjay_health"
)

type fsUserSnapshot struct {
	profile   *Profile
	crates    []SavedCrate
	cues      []TrackCues
	fetchedAt time.Time
}

type revokedCacheEntry struct {
	revokedAfter int64
	fetchedAt    time.Time
}

// FirestoreStore implements Store on Cloud Firestore with Shelfbox-style tenant
// namespaces, bounded 60s/512-entry caching, singleflight coalescing, and write
// epoch invalidation.
type FirestoreStore struct {
	client     *firestore.Client
	collection string

	cacheMu         sync.RWMutex
	cache           map[string]*fsUserSnapshot
	cacheGen        map[string]uint64
	revokedCache    map[string]revokedCacheEntry
	maxCacheEntries int
	sfGroup         singleflight.Group
	revokedSf       singleflight.Group
	now             func() time.Time

	// Optional test hooks for deterministic unit tests without live GCP credentials.
	snapshotLoader func(ctx context.Context, uid string) (*fsUserSnapshot, error)
	revokedLoader  func(ctx context.Context, uid string) (int64, error)
}

// OpenFirestore connects to Cloud Firestore with explicit project, database, and isolated root collection.
func OpenFirestore(ctx context.Context, projectID, databaseID, collectionName string) (*FirestoreStore, error) {
	projectID = strings.TrimSpace(projectID)
	if projectID == "" {
		return nil, fmt.Errorf("%w: FIRESTORE_PROJECT_ID is required", ErrInvalid)
	}
	databaseID = strings.TrimSpace(databaseID)
	if databaseID == "" {
		databaseID = "(default)"
	}
	collectionName = strings.TrimSpace(collectionName)
	if collectionName == "" {
		collectionName = defaultCollectionName
	}

	client, err := firestore.NewClientWithDatabase(ctx, projectID, databaseID)
	if err != nil {
		return nil, fmt.Errorf("open firestore: %w", err)
	}

	return &FirestoreStore{
		client:          client,
		collection:      collectionName,
		cache:           make(map[string]*fsUserSnapshot),
		cacheGen:        make(map[string]uint64),
		revokedCache:    make(map[string]revokedCacheEntry),
		maxCacheEntries: defaultMaxUserCacheEntries,
		now:             time.Now,
	}, nil
}

func (s *FirestoreStore) Backend() string { return "firestore" }

func (s *FirestoreStore) Close() error {
	if s == nil || s.client == nil {
		return nil
	}
	return s.client.Close()
}

// Ping verifies Firestore connectivity without requiring an authenticated user.
func (s *FirestoreStore) Ping(ctx context.Context) error {
	if s.client == nil {
		return errors.New("firestore client nil")
	}
	_, err := s.client.Collection(healthCollectionName).Doc("ping").Get(ctx)
	if err != nil && status.Code(err) != codes.NotFound {
		return err
	}
	return nil
}

func (s *FirestoreStore) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

func (s *FirestoreStore) maxEntries() int {
	if s.maxCacheEntries > 0 {
		return s.maxCacheEntries
	}
	return defaultMaxUserCacheEntries
}

func (s *FirestoreStore) invalidateUser(uid string) {
	s.cacheMu.Lock()
	if s.cacheGen == nil {
		s.cacheGen = make(map[string]uint64)
	}
	s.cacheGen[uid]++
	delete(s.cache, uid)
	s.cacheMu.Unlock()
}

func (s *FirestoreStore) getOrLoadSnapshot(ctx context.Context, uid string) (*fsUserSnapshot, error) {
	cleanUID, err := ValidateDocID(uid)
	if err != nil {
		return nil, ErrUnauthorized
	}

	now := s.clock()
	s.cacheMu.RLock()
	snap := s.cache[cleanUID]
	fresh := snap != nil && now.Sub(snap.fetchedAt) < userCacheTTL
	s.cacheMu.RUnlock()
	if fresh {
		return snap, nil
	}

	val, err, _ := s.sfGroup.Do(cleanUID, func() (any, error) {
		s.cacheMu.RLock()
		startGen := s.cacheGen[cleanUID]
		cur := s.cache[cleanUID]
		if cur != nil && s.clock().Sub(cur.fetchedAt) < userCacheTTL {
			s.cacheMu.RUnlock()
			return cur, nil
		}
		s.cacheMu.RUnlock()

		loaded, lerr := s.loadUserSnapshot(ctx, cleanUID)
		if lerr != nil {
			return nil, lerr
		}

		s.cacheMu.Lock()
		if s.cacheGen[cleanUID] == startGen {
			if len(s.cache) >= s.maxEntries() {
				s.evictOldestLocked()
			}
			s.cache[cleanUID] = loaded
		}
		s.cacheMu.Unlock()
		return loaded, nil
	})
	if err != nil {
		return nil, err
	}
	return val.(*fsUserSnapshot), nil
}

func (s *FirestoreStore) evictOldestLocked() {
	var oldestUID string
	var oldestAt time.Time
	for k, v := range s.cache {
		if oldestUID == "" || v.fetchedAt.Before(oldestAt) {
			oldestUID = k
			oldestAt = v.fetchedAt
		}
	}
	if oldestUID != "" {
		delete(s.cache, oldestUID)
	}
}

func (s *FirestoreStore) loadUserSnapshot(ctx context.Context, uid string) (*fsUserSnapshot, error) {
	if s.snapshotLoader != nil {
		return s.snapshotLoader(ctx, uid)
	}
	if s.client == nil {
		return nil, ErrNotFound
	}

	docRef := s.client.Collection(s.collection).Doc(uid)
	docSnap, err := docRef.Get(ctx)
	if err != nil {
		if status.Code(err) == codes.NotFound {
			return nil, ErrNotFound
		}
		return nil, err
	}
	var prof Profile
	if derr := docSnap.DataTo(&prof); derr != nil {
		return nil, derr
	}
	if prof.UID == "" {
		prof.UID = uid
	}
	if prof.MIDIMappings == nil {
		prof.MIDIMappings = map[string]string{}
	}

	crates := make([]SavedCrate, 0)
	crateIter := docRef.Collection("crates").Documents(ctx)
	for {
		ds, ierr := crateIter.Next()
		if ierr == iterator.Done {
			break
		}
		if ierr != nil {
			return nil, ierr
		}
		var c SavedCrate
		if derr := ds.DataTo(&c); derr == nil {
			if c.ID == "" {
				c.ID = ds.Ref.ID
			}
			if c.Tracks == nil {
				c.Tracks = []SavedCrateTrack{}
			}
			crates = append(crates, c)
		}
	}
	sort.Slice(crates, func(i, j int) bool {
		if crates[i].UpdatedAt != crates[j].UpdatedAt {
			return crates[i].UpdatedAt > crates[j].UpdatedAt
		}
		return crates[i].ID < crates[j].ID
	})

	cues := make([]TrackCues, 0)
	cuesIter := docRef.Collection("cues").Documents(ctx)
	for {
		ds, ierr := cuesIter.Next()
		if ierr == iterator.Done {
			break
		}
		if ierr != nil {
			return nil, ierr
		}
		var tc TrackCues
		if derr := ds.DataTo(&tc); derr == nil {
			if tc.TrackKey == "" {
				tc.TrackKey = ds.Ref.ID
			}
			if tc.HotCues == nil {
				tc.HotCues = []HotCue{}
			}
			cues = append(cues, tc)
		}
	}
	sort.Slice(cues, func(i, j int) bool {
		if cues[i].UpdatedAt != cues[j].UpdatedAt {
			return cues[i].UpdatedAt > cues[j].UpdatedAt
		}
		return cues[i].TrackKey < cues[j].TrackKey
	})

	prof.CratesCount = len(crates)
	prof.CuesCount = len(cues)
	return &fsUserSnapshot{
		profile:   cloneProfile(&prof),
		crates:    crates,
		cues:      cues,
		fetchedAt: s.clock(),
	}, nil
}

func cloneProfile(src *Profile) *Profile {
	if src == nil {
		return nil
	}
	cp := *src
	cp.MIDIMappings = make(map[string]string, len(src.MIDIMappings))
	for k, v := range src.MIDIMappings {
		cp.MIDIMappings[k] = v
	}
	return &cp
}

func (s *FirestoreStore) EnsureProfile(ctx context.Context, uid string, p *auth.Principal) (*Profile, error) {
	cleanUID, err := ValidateDocID(uid)
	if err != nil {
		return nil, ErrUnauthorized
	}

	now := nowRFC3339()
	email := ""
	method := ""
	if p != nil {
		email = strings.ToLower(sanitizeText(p.Email, 160))
		method = sanitizeText(p.AuthMethod, 32)
	}

	docRef := s.client.Collection(s.collection).Doc(cleanUID)
	snap, err := docRef.Get(ctx)
	if err != nil && status.Code(err) != codes.NotFound {
		return nil, err
	}

	if status.Code(err) == codes.NotFound {
		prof := Profile{
			UID:          cleanUID,
			Email:        email,
			DisplayName:  defaultDisplayName(p),
			AuthMethod:   method,
			Preferences:  DefaultPreferences(),
			MIDIMappings: map[string]string{},
			CreatedAt:    now,
			UpdatedAt:    now,
			LastSeenAt:   now,
		}
		if _, serr := docRef.Set(ctx, prof); serr != nil {
			return nil, serr
		}
		s.invalidateUser(cleanUID)
		return cloneProfile(&prof), nil
	}

	var cur Profile
	if derr := snap.DataTo(&cur); derr != nil {
		return nil, derr
	}
	updates := []firestore.Update{{Path: "last_seen_at", Value: now}}
	if email != "" && email != cur.Email {
		updates = append(updates, firestore.Update{Path: "email", Value: email})
	}
	if method != "" && method != cur.AuthMethod {
		updates = append(updates, firestore.Update{Path: "auth_method", Value: method})
	}
	if _, uerr := docRef.Update(ctx, updates); uerr != nil {
		return nil, uerr
	}
	s.invalidateUser(cleanUID)
	return s.GetProfile(ctx, cleanUID)
}

func (s *FirestoreStore) GetProfile(ctx context.Context, uid string) (*Profile, error) {
	snap, err := s.getOrLoadSnapshot(ctx, uid)
	if err != nil {
		return nil, err
	}
	if snap.profile == nil {
		return nil, ErrNotFound
	}
	out := cloneProfile(snap.profile)
	out.CratesCount = len(snap.crates)
	out.CuesCount = len(snap.cues)
	return out, nil
}

func (s *FirestoreStore) UpdateProfile(ctx context.Context, uid string, displayName *string, prefs *Preferences, midi map[string]string) (*Profile, error) {
	cleanUID, err := ValidateDocID(uid)
	if err != nil {
		return nil, ErrUnauthorized
	}

	cur, err := s.GetProfile(ctx, cleanUID)
	if err != nil {
		return nil, err
	}

	updates := []firestore.Update{}
	if displayName != nil {
		clean := SanitizeDisplayName(*displayName)
		if clean == "" {
			return nil, fmt.Errorf("%w: display_name cannot be empty", ErrInvalid)
		}
		cur.DisplayName = clean
		updates = append(updates, firestore.Update{Path: "display_name", Value: clean})
	}
	if prefs != nil {
		validated, verr := ValidatePreferences(*prefs)
		if verr != nil {
			return nil, verr
		}
		cur.Preferences = validated
		updates = append(updates, firestore.Update{Path: "preferences", Value: validated})
	}
	if midi != nil {
		validated, merr := ValidateMIDIMappings(midi)
		if merr != nil {
			return nil, merr
		}
		cur.MIDIMappings = validated
		updates = append(updates, firestore.Update{Path: "midi_mappings", Value: validated})
	}

	now := nowRFC3339()
	cur.UpdatedAt = now
	cur.LastSeenAt = now
	updates = append(updates,
		firestore.Update{Path: "updated_at", Value: now},
		firestore.Update{Path: "last_seen_at", Value: now},
	)

	if _, uerr := s.client.Collection(s.collection).Doc(cleanUID).Update(ctx, updates); uerr != nil {
		return nil, uerr
	}
	s.invalidateUser(cleanUID)
	return cloneProfile(cur), nil
}

func (s *FirestoreStore) DeleteProfile(ctx context.Context, uid string) error {
	cleanUID, err := ValidateDocID(uid)
	if err != nil {
		return ErrUnauthorized
	}
	docRef := s.client.Collection(s.collection).Doc(cleanUID)
	// Preserve settings/session_revoked_after across profile resets so revoked session
	// cookies remain invalidated even if a user deletes and re-initializes their profile.
	for _, subName := range []string{"crates", "cues"} {
		iter := docRef.Collection(subName).Documents(ctx)
		for {
			ds, ierr := iter.Next()
			if ierr == iterator.Done {
				break
			}
			if ierr != nil {
				return ierr
			}
			if _, derr := ds.Ref.Delete(ctx); derr != nil && status.Code(derr) != codes.NotFound {
				return derr
			}
		}
	}
	if _, err := docRef.Delete(ctx); err != nil && status.Code(err) != codes.NotFound {
		return err
	}
	s.invalidateUser(cleanUID)
	return nil
}

func (s *FirestoreStore) ListCrates(ctx context.Context, uid string) ([]SavedCrate, error) {
	snap, err := s.getOrLoadSnapshot(ctx, uid)
	if err != nil {
		return nil, err
	}
	out := make([]SavedCrate, len(snap.crates))
	copy(out, snap.crates)
	return out, nil
}

func (s *FirestoreStore) SaveCrate(ctx context.Context, uid string, crate SavedCrate) (*SavedCrate, error) {
	cleanUID, err := ValidateDocID(uid)
	if err != nil {
		return nil, ErrUnauthorized
	}
	clean, err := ValidateCrate(crate)
	if err != nil {
		return nil, err
	}
	if clean.ID == "" {
		clean.ID = newID("crate_")
	}

	docRef := s.client.Collection(s.collection).Doc(cleanUID).Collection("crates").Doc(clean.ID)
	existing, gerr := docRef.Get(ctx)
	if gerr != nil && status.Code(gerr) != codes.NotFound {
		return nil, gerr
	}

	now := nowRFC3339()
	if status.Code(gerr) == codes.NotFound {
		curCrates, lerr := s.ListCrates(ctx, cleanUID)
		if lerr != nil && !errorsIsNotFound(lerr) {
			return nil, lerr
		}
		if len(curCrates) >= MaxCratesPerUser {
			return nil, fmt.Errorf("%w: max %d crates per profile", ErrQuotaExceeded, MaxCratesPerUser)
		}
		clean.CreatedAt = now
	} else {
		var prev SavedCrate
		if derr := existing.DataTo(&prev); derr == nil && prev.CreatedAt != "" {
			clean.CreatedAt = prev.CreatedAt
		} else {
			clean.CreatedAt = now
		}
	}
	clean.UpdatedAt = now

	if _, err := docRef.Set(ctx, clean); err != nil {
		return nil, err
	}
	s.invalidateUser(cleanUID)
	return &clean, nil
}

func (s *FirestoreStore) DeleteCrate(ctx context.Context, uid, crateID string) error {
	cleanUID, err := ValidateDocID(uid)
	if err != nil {
		return ErrUnauthorized
	}
	cleanID, err := ValidateDocID(crateID)
	if err != nil {
		return err
	}
	docRef := s.client.Collection(s.collection).Doc(cleanUID).Collection("crates").Doc(cleanID)
	snap, gerr := docRef.Get(ctx)
	if gerr != nil {
		if status.Code(gerr) == codes.NotFound {
			return ErrNotFound
		}
		return gerr
	}
	if !snap.Exists() {
		return ErrNotFound
	}
	if _, err := docRef.Delete(ctx); err != nil {
		return err
	}
	s.invalidateUser(cleanUID)
	return nil
}

func (s *FirestoreStore) ListTrackCues(ctx context.Context, uid string) ([]TrackCues, error) {
	snap, err := s.getOrLoadSnapshot(ctx, uid)
	if err != nil {
		return nil, err
	}
	out := make([]TrackCues, len(snap.cues))
	copy(out, snap.cues)
	return out, nil
}

func (s *FirestoreStore) GetTrackCues(ctx context.Context, uid, trackKey string) (*TrackCues, error) {
	cleanKey, err := ValidateDocID(trackKey)
	if err != nil {
		return nil, err
	}
	snap, err := s.getOrLoadSnapshot(ctx, uid)
	if err != nil {
		return nil, err
	}
	for _, tc := range snap.cues {
		if tc.TrackKey == cleanKey {
			cp := tc
			return &cp, nil
		}
	}
	return nil, ErrNotFound
}

func (s *FirestoreStore) PutTrackCues(ctx context.Context, uid string, cues TrackCues) (*TrackCues, error) {
	cleanUID, err := ValidateDocID(uid)
	if err != nil {
		return nil, ErrUnauthorized
	}
	clean, err := ValidateTrackCues(cues)
	if err != nil {
		return nil, err
	}

	docRef := s.client.Collection(s.collection).Doc(cleanUID).Collection("cues").Doc(clean.TrackKey)
	_, gerr := docRef.Get(ctx)
	if gerr != nil && status.Code(gerr) != codes.NotFound {
		return nil, gerr
	}
	if status.Code(gerr) == codes.NotFound {
		curCues, lerr := s.ListTrackCues(ctx, cleanUID)
		if lerr != nil && !errorsIsNotFound(lerr) {
			return nil, lerr
		}
		if len(curCues) >= MaxCuesPerUser {
			return nil, fmt.Errorf("%w: max %d saved track cues per profile", ErrQuotaExceeded, MaxCuesPerUser)
		}
	}

	clean.UpdatedAt = nowRFC3339()
	if _, err := docRef.Set(ctx, clean); err != nil {
		return nil, err
	}
	s.invalidateUser(cleanUID)
	return &clean, nil
}

func (s *FirestoreStore) DeleteTrackCues(ctx context.Context, uid, trackKey string) error {
	cleanUID, err := ValidateDocID(uid)
	if err != nil {
		return ErrUnauthorized
	}
	cleanKey, err := ValidateDocID(trackKey)
	if err != nil {
		return err
	}
	docRef := s.client.Collection(s.collection).Doc(cleanUID).Collection("cues").Doc(cleanKey)
	snap, gerr := docRef.Get(ctx)
	if gerr != nil {
		if status.Code(gerr) == codes.NotFound {
			return ErrNotFound
		}
		return gerr
	}
	if !snap.Exists() {
		return ErrNotFound
	}
	if _, err := docRef.Delete(ctx); err != nil {
		return err
	}
	s.invalidateUser(cleanUID)
	return nil
}

func (s *FirestoreStore) GetSetting(ctx context.Context, uid, key string) (string, error) {
	cleanUID, err := ValidateDocID(uid)
	if err != nil {
		return "", ErrUnauthorized
	}
	cleanKey, err := ValidateDocID(key)
	if err != nil {
		return "", err
	}
	if s.client == nil {
		return "", nil
	}
	snap, err := s.client.Collection(s.collection).Doc(cleanUID).Collection("settings").Doc(cleanKey).Get(ctx)
	if err != nil {
		if status.Code(err) == codes.NotFound {
			return "", nil
		}
		return "", err
	}
	var doc struct {
		Value string `firestore:"value"`
	}
	if err := snap.DataTo(&doc); err != nil {
		return "", err
	}
	return doc.Value, nil
}

func (s *FirestoreStore) SetSetting(ctx context.Context, uid, key, value string) error {
	cleanUID, err := ValidateDocID(uid)
	if err != nil {
		return ErrUnauthorized
	}
	cleanKey, err := ValidateDocID(key)
	if err != nil {
		return err
	}
	if s.client != nil {
		_, err = s.client.Collection(s.collection).Doc(cleanUID).Collection("settings").Doc(cleanKey).Set(ctx, map[string]any{
			"value":      value,
			"updated_at": nowRFC3339(),
		})
		if err != nil {
			return err
		}
	}
	if cleanKey == SettingSessionRevokedAfter {
		if parsed, perr := strconv.ParseInt(strings.TrimSpace(value), 10, 64); perr == nil {
			s.cacheMu.Lock()
			if s.revokedCache == nil {
				s.revokedCache = make(map[string]revokedCacheEntry)
			}
			s.revokedCache[cleanUID] = revokedCacheEntry{
				revokedAfter: parsed,
				fetchedAt:    s.clock(),
			}
			s.cacheMu.Unlock()
		}
	}
	return nil
}

func (s *FirestoreStore) IsSessionRevoked(ctx context.Context, uid string, issuedAtNano int64) bool {
	cleanUID, err := ValidateDocID(uid)
	if err != nil {
		return false
	}
	now := s.clock()
	s.cacheMu.RLock()
	entry, ok := s.revokedCache[cleanUID]
	fresh := ok && now.Sub(entry.fetchedAt) < revokedCacheTTL
	s.cacheMu.RUnlock()

	var revokedAfter int64
	if fresh {
		revokedAfter = entry.revokedAfter
	} else {
		val, serr, _ := s.revokedSf.Do(cleanUID, func() (any, error) {
			var ts int64
			if s.revokedLoader != nil {
				var lerr error
				ts, lerr = s.revokedLoader(ctx, cleanUID)
				if lerr != nil {
					return int64(0), lerr
				}
			} else {
				raw, gerr := s.GetSetting(ctx, cleanUID, SettingSessionRevokedAfter)
				if gerr != nil {
					return int64(0), gerr
				}
				if raw != "" {
					if p, perr := strconv.ParseInt(strings.TrimSpace(raw), 10, 64); perr == nil {
						ts = p
					}
				}
			}
			s.cacheMu.Lock()
			if s.revokedCache == nil {
				s.revokedCache = make(map[string]revokedCacheEntry)
			}
			s.revokedCache[cleanUID] = revokedCacheEntry{
				revokedAfter: ts,
				fetchedAt:    s.clock(),
			}
			s.cacheMu.Unlock()
			return ts, nil
		})
		if serr != nil {
			return false
		}
		revokedAfter = val.(int64)
	}
	return revokedAfter > 0 && issuedAtNano <= revokedAfter
}

func (s *FirestoreStore) RevokeSessionsBefore(ctx context.Context, uid string, revokedAtNano int64) error {
	return s.SetSetting(ctx, uid, SettingSessionRevokedAfter, strconv.FormatInt(revokedAtNano, 10))
}

func errorsIsNotFound(err error) bool {
	return err != nil && strings.Contains(err.Error(), ErrNotFound.Error())
}
