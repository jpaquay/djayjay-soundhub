package profile

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jpaquay/djayjay-soundhub/internal/auth"
)

func TestTenantIDDerivationAndIsolation(t *testing.T) {
	// Same Google user authenticating via OAuth vs Cloud IAP must map to the identical tenant UID.
	oauthP := &auth.Principal{Subject: "112233445566", Email: "dj@example.com", AuthMethod: "google-oauth"}
	iapP := &auth.Principal{Subject: "accounts.google.com:112233445566", Email: "dj@example.com", AuthMethod: "iap"}

	uid1, err := TenantID(oauthP)
	if err != nil {
		t.Fatalf("TenantID(oauth) = %v", err)
	}
	uid2, err := TenantID(iapP)
	if err != nil {
		t.Fatalf("TenantID(iap) = %v", err)
	}
	if uid1 != "g_112233445566" || uid1 != uid2 {
		t.Fatalf("expected identical Google UID g_112233445566, got oauth=%q iap=%q", uid1, uid2)
	}

	// Local loopback none maps cleanly to "local".
	localUID, err := TenantID(&auth.Principal{Subject: "local", AuthMethod: "none", IsAdmin: true})
	if err != nil || localUID != "local" {
		t.Fatalf("TenantID(local) = %q, err=%v", localUID, err)
	}

	// Other verified non-numeric auth methods get hashed tenant IDs.
	tsUID, err := TenantID(&auth.Principal{Subject: "alice@example.net", AuthMethod: "tailscale"})
	if err != nil || len(tsUID) < 10 || tsUID[:2] != "u_" {
		t.Fatalf("TenantID(tailscale) = %q, err=%v", tsUID, err)
	}

	// Demo, LAN, nil, and empty subjects must fail closed with ErrUnauthorized.
	for _, bad := range []*auth.Principal{
		nil,
		{Subject: "demo", AuthMethod: "demo"},
		{Subject: "lan-booth", AuthMethod: "lan"},
		{Subject: "", AuthMethod: "google-oauth"},
		{Subject: "other", AuthMethod: "none"},
	} {
		if _, err := TenantID(bad); !errors.Is(err, ErrUnauthorized) {
			t.Fatalf("TenantID(%+v) = %v, want ErrUnauthorized", bad, err)
		}
	}
}

func TestValidationAndQuotas(t *testing.T) {
	if _, err := ValidateDocID("../etc/passwd"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected path traversal doc ID to fail, got %v", err)
	}
	if _, err := ValidatePreferences(Preferences{Theme: "neon-invalid"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected invalid theme error, got %v", err)
	}
	if _, err := ValidatePreferences(Preferences{WaveZoomSec: 99}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected invalid wave zoom error, got %v", err)
	}
	if got, err := ValidatePreferences(Preferences{Density: "automix"}); err != nil || got.Density != "party" {
		t.Fatalf("expected legacy automix density to coerce to party, got %+v err=%v", got, err)
	}
	if got, err := ValidatePreferences(Preferences{Density: "beatbox"}); err != nil || got.Density != "beatbox" {
		t.Fatalf("expected beatbox density to validate, got %+v err=%v", got, err)
	}
	if _, err := ValidateTrackCues(TrackCues{TrackKey: "demo-1", BPM: 999}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected invalid BPM error, got %v", err)
	}
	if _, err := ValidateCrate(SavedCrate{Name: "Empty"}); err != nil {
		t.Fatalf("valid crate rejected: %v", err)
	}

	tooManyTracks := make([]SavedCrateTrack, MaxTracksPerCrate+1)
	if _, err := ValidateCrate(SavedCrate{Name: "Huge", Tracks: tooManyTracks}); !errors.Is(err, ErrQuotaExceeded) {
		t.Fatalf("expected crate track quota error, got %v", err)
	}
}

func TestSQLiteProfileCRUDIsolationAndRevocation(t *testing.T) {
	ctx := context.Background()
	st, err := OpenSQLite(":memory:")
	if err != nil {
		t.Fatalf("OpenSQLite(:memory:) = %v", err)
	}
	defer st.Close()

	if err := st.Ping(ctx); err != nil {
		t.Fatalf("Ping = %v", err)
	}

	pA := &auth.Principal{Subject: "1001", Email: "alice@example.com", Name: "Alice", AuthMethod: "google-oauth"}
	pB := &auth.Principal{Subject: "1002", Email: "bob@example.com", Name: "Bob", AuthMethod: "google-oauth"}
	uidA, _ := TenantID(pA)
	uidB, _ := TenantID(pB)

	profA, err := st.EnsureProfile(ctx, uidA, pA)
	if err != nil || profA.DisplayName != "Alice" || profA.Preferences.Theme != "glass" {
		t.Fatalf("EnsureProfile A = %+v, err=%v", profA, err)
	}
	if _, err := st.EnsureProfile(ctx, uidB, pB); err != nil {
		t.Fatalf("EnsureProfile B = %v", err)
	}

	// Update A's preferences & MIDI mappings.
	newName := "DJ Alice"
	newPrefs := DefaultPreferences()
	newPrefs.Theme = "oled"
	newPrefs.AutoGainTargetLUFS = -9
	updA, err := st.UpdateProfile(ctx, uidA, &newName, &newPrefs, map[string]string{"176:0:8": "crossfader"})
	if err != nil {
		t.Fatalf("UpdateProfile A = %v", err)
	}
	if updA.DisplayName != "DJ Alice" || updA.Preferences.Theme != "oled" || updA.MIDIMappings["176:0:8"] != "crossfader" {
		t.Fatalf("unexpected updated profile A: %+v", updA)
	}

	// EnsureProfile on subsequent login must NOT overwrite user's customized DisplayName or Theme.
	reloginA, err := st.EnsureProfile(ctx, uidA, pA)
	if err != nil || reloginA.DisplayName != "DJ Alice" || reloginA.Preferences.Theme != "oled" {
		t.Fatalf("EnsureProfile overwrote customized profile: %+v, err=%v", reloginA, err)
	}

	// Save Crate & TrackCues for A, ensure B cannot see or delete them.
	savedCrate, err := st.SaveCrate(ctx, uidA, SavedCrate{
		Name:   "Peak Hour Set",
		Tracks: []SavedCrateTrack{{ID: "1", Source: "demo", Title: "Acid Sunrise", BPM: 128}},
	})
	if err != nil || savedCrate.ID == "" {
		t.Fatalf("SaveCrate A = %+v, err=%v", savedCrate, err)
	}
	if err := st.DeleteCrate(ctx, uidB, savedCrate.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-tenant DeleteCrate B->A = %v, want ErrNotFound", err)
	}
	cratesB, _ := st.ListCrates(ctx, uidB)
	if len(cratesB) != 0 {
		t.Fatalf("expected 0 crates for B, got %d", len(cratesB))
	}

	cuesA, err := st.PutTrackCues(ctx, uidA, TrackCues{
		TrackKey: "demo-acid-1",
		BPM:      128.5,
		HotCues:  []HotCue{{Index: 0, PosSec: 12.5, Label: "Intro"}},
	})
	if err != nil || cuesA.TrackKey != "demo-acid-1" {
		t.Fatalf("PutTrackCues A = %+v, err=%v", cuesA, err)
	}
	if _, err := st.GetTrackCues(ctx, uidB, "demo-acid-1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-tenant GetTrackCues B->A = %v, want ErrNotFound", err)
	}

	// Session revocation checks.
	if st.IsSessionRevoked(ctx, uidA, 1000) {
		t.Fatal("expected session not revoked before logout")
	}
	if err := st.RevokeSessionsBefore(ctx, uidA, 2000); err != nil {
		t.Fatalf("RevokeSessionsBefore = %v", err)
	}
	if !st.IsSessionRevoked(ctx, uidA, 1999) || !st.IsSessionRevoked(ctx, uidA, 2000) {
		t.Fatal("expected session issued <= 2000 to be revoked")
	}
	if st.IsSessionRevoked(ctx, uidA, 2001) {
		t.Fatal("expected fresh session > 2000 not revoked")
	}
	if st.IsSessionRevoked(ctx, uidB, 1000) {
		t.Fatal("revocation for A must not affect B")
	}

	// Cascade delete removes A's profile cleanly.
	if err := st.DeleteProfile(ctx, uidA); err != nil {
		t.Fatalf("DeleteProfile A = %v", err)
	}
	if _, err := st.GetProfile(ctx, uidA); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetProfile A after delete = %v, want ErrNotFound", err)
	}
}

func TestFirestoreCacheSingleflightAndEpochInvalidation(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1700000000, 0).UTC()
	var (
		mu       sync.Mutex
		loads    atomic.Int32
		revLoads atomic.Int32
	)

	fs := &FirestoreStore{
		collection:      "djayjay_users",
		cache:           make(map[string]*fsUserSnapshot),
		cacheGen:        make(map[string]uint64),
		revokedCache:    make(map[string]revokedCacheEntry),
		maxCacheEntries: 2,
		now: func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return now
		},
		snapshotLoader: func(_ context.Context, uid string) (*fsUserSnapshot, error) {
			loads.Add(1)
			time.Sleep(25 * time.Millisecond)
			return &fsUserSnapshot{
				profile: &Profile{
					UID:         uid,
					DisplayName: "Cached DJ",
					Preferences: DefaultPreferences(),
				},
				crates:    []SavedCrate{{ID: "c1", Name: "Warmup"}},
				fetchedAt: now,
			}, nil
		},
		revokedLoader: func(_ context.Context, uid string) (int64, error) {
			revLoads.Add(1)
			return 500, nil
		},
	}

	// 1. Concurrent reads coalesce via singleflight into 1 backend load.
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p, err := fs.GetProfile(ctx, "g_42")
			if err != nil || p.UID != "g_42" || p.CratesCount != 1 {
				t.Errorf("concurrent GetProfile error: %+v err=%v", p, err)
			}
		}()
	}
	wg.Wait()
	if got := loads.Load(); got != 1 {
		t.Fatalf("expected singleflight to coalesce 6 concurrent loads into 1, got %d", got)
	}

	// 2. Subsequent hit within 60s TTL serves from cache without extra backend load.
	if _, err := fs.ListCrates(ctx, "g_42"); err != nil {
		t.Fatal(err)
	}
	if loads.Load() != 1 {
		t.Fatalf("expected cache hit within TTL, got %d loads", loads.Load())
	}

	// 3. Write invalidation increments epoch & drops cached snapshot.
	fs.invalidateUser("g_42")
	if _, err := fs.GetProfile(ctx, "g_42"); err != nil {
		t.Fatal(err)
	}
	if loads.Load() != 2 {
		t.Fatalf("expected reload after invalidation, got %d loads", loads.Load())
	}

	// 4. Advance clock past 60s TTL triggers refresh; maxCacheEntries=2 evicts oldest cleanly.
	mu.Lock()
	now = now.Add(65 * time.Second)
	mu.Unlock()
	_, _ = fs.GetProfile(ctx, "g_43")
	_, _ = fs.GetProfile(ctx, "g_44")
	fs.cacheMu.RLock()
	cacheSize := len(fs.cache)
	fs.cacheMu.RUnlock()
	if cacheSize > 2 {
		t.Fatalf("expected cache size <= 2, got %d", cacheSize)
	}

	// 5. Revocation check uses short TTL cache + SetSetting immediate update.
	if !fs.IsSessionRevoked(ctx, "g_42", 400) || fs.IsSessionRevoked(ctx, "g_42", 600) {
		t.Fatal("unexpected Firestore revocation result")
	}
	if revLoads.Load() != 1 {
		t.Fatalf("expected 1 revocation load (cached on second check), got %d", revLoads.Load())
	}
	if err := fs.RevokeSessionsBefore(ctx, "g_42", 900); err != nil {
		t.Fatal(err)
	}
	if !fs.IsSessionRevoked(ctx, "g_42", 850) {
		t.Fatal(fmt.Sprintf("expected immediate revocation cache update after RevokeSessionsBefore"))
	}
}
