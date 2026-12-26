package stream

import (
	"container/list"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

const (
	KindTrack = "track"
	KindLive  = "live"
)

var (
	ErrTokenInvalid = errors.New("stream: invalid or mismatched token")
	ErrTokenExpired = errors.New("stream: expired or revoked token")
)

// TokenConfig configures TTLs and capacity for TokenStore.
type TokenConfig struct {
	MaxTokens  int
	IdleTTL    time.Duration
	TrackTTL   time.Duration
	LiveMaxTTL time.Duration
	Now        func() time.Time
}

// DefaultTokenConfig returns the production defaults (24h track, 8h live, 30m idle).
func DefaultTokenConfig() TokenConfig {
	return TokenConfig{
		MaxTokens:  256,
		IdleTTL:    30 * time.Minute,
		TrackTTL:   24 * time.Hour,
		LiveMaxTTL: 8 * time.Hour,
		Now:        time.Now,
	}
}

// MintedToken is returned once by Mint; TokenStore retains only its SHA-256 hash.
type MintedToken struct {
	Token      string    `json:"token"`
	TargetID   string    `json:"target_id"`
	Kind       string    `json:"kind"`
	ResourceID string    `json:"resource_id"`
	Ext        string    `json:"ext"`
	ExpiresAt  time.Time `json:"expires_at"`
}

type tokenEntry struct {
	hash       [32]byte
	targetID   string
	kind       string
	resourceID string
	ext        string
	createdAt  time.Time
	lastUsed   time.Time
	expiresAt  time.Time
}

type retiredEntry struct {
	hash       [32]byte
	kind       string
	resourceID string
	ext        string
}

// TokenStore stores CSPRNG 32-byte stream tokens strictly as SHA-256 hashes,
// bound to (targetID, kind, resourceID, ext) with sliding idle + max TTLs.
type TokenStore struct {
	mu         sync.Mutex
	cfg        TokenConfig
	ll         *list.List
	active     map[[32]byte]*list.Element
	retiredLL  *list.List
	retired    map[[32]byte]*list.Element
	maxRetired int
}

// NewTokenStore creates a bounded LRU TokenStore.
func NewTokenStore(cfg TokenConfig) *TokenStore {
	if cfg.MaxTokens <= 0 {
		cfg.MaxTokens = 256
	}
	if cfg.IdleTTL <= 0 {
		cfg.IdleTTL = 30 * time.Minute
	}
	if cfg.TrackTTL <= 0 {
		cfg.TrackTTL = 24 * time.Hour
	}
	if cfg.LiveMaxTTL <= 0 {
		cfg.LiveMaxTTL = 8 * time.Hour
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	maxRetired := cfg.MaxTokens * 8
	if maxRetired < 256 {
		maxRetired = 256
	}
	return &TokenStore{
		cfg:        cfg,
		ll:         list.New(),
		active:     make(map[[32]byte]*list.Element),
		retiredLL:  list.New(),
		retired:    make(map[[32]byte]*list.Element),
		maxRetired: maxRetired,
	}
}

// RedactToken returns a log-safe prefix for a stream token.
func RedactToken(token string) string {
	if len(token) < 4 {
		return "<none>"
	}
	return token[:4] + "..."
}

func hashToken(token string) [32]byte {
	return sha256.Sum256([]byte(token))
}

func normExt(ext string) string {
	return strings.TrimPrefix(strings.ToLower(strings.TrimSpace(ext)), ".")
}

func matchesBinding(boundKind, boundRes, boundExt, kind, res, ext string) bool {
	if boundKind != kind {
		return false
	}
	if kind == KindLive {
		if boundRes != res && boundRes != "*" && res != "*" {
			return false
		}
	} else if boundRes != res {
		return false
	}
	if ext != "" && boundExt != normExt(ext) {
		return false
	}
	return true
}

func (s *TokenStore) isExpiredLocked(e *tokenEntry, now time.Time) bool {
	if !now.Before(e.expiresAt) {
		return true
	}
	if s.cfg.IdleTTL > 0 && !now.Before(e.lastUsed.Add(s.cfg.IdleTTL)) {
		return true
	}
	return false
}

func (s *TokenStore) retireLocked(elem *list.Element) {
	e := elem.Value.(*tokenEntry)
	s.ll.Remove(elem)
	delete(s.active, e.hash)

	if prev, ok := s.retired[e.hash]; ok {
		s.retiredLL.MoveToFront(prev)
		return
	}
	re := &retiredEntry{
		hash:       e.hash,
		kind:       e.kind,
		resourceID: e.resourceID,
		ext:        e.ext,
	}
	s.retired[e.hash] = s.retiredLL.PushFront(re)
	for s.retiredLL.Len() > s.maxRetired {
		back := s.retiredLL.Back()
		if back == nil {
			break
		}
		old := back.Value.(*retiredEntry)
		s.retiredLL.Remove(back)
		delete(s.retired, old.hash)
	}
}

func (s *TokenStore) pruneExpiredLocked(now time.Time) {
	for elem := s.ll.Back(); elem != nil; {
		prev := elem.Prev()
		e := elem.Value.(*tokenEntry)
		if s.isExpiredLocked(e, now) {
			s.retireLocked(elem)
		}
		elem = prev
	}
}

// Mint generates a 32-byte CSPRNG stream token bound to (targetID, kind, resourceID, ext).
func (s *TokenStore) Mint(targetID, kind, resourceID, ext string) (MintedToken, error) {
	if kind != KindTrack && kind != KindLive {
		return MintedToken{}, fmt.Errorf("stream: unsupported token kind %q", kind)
	}
	cleanExt := normExt(ext)
	if cleanExt == "" {
		return MintedToken{}, errors.New("stream: ext must be non-empty")
	}
	if strings.TrimSpace(resourceID) == "" {
		return MintedToken{}, errors.New("stream: resourceID must be non-empty")
	}

	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return MintedToken{}, fmt.Errorf("stream: csprng error: %w", err)
	}
	token := hex.EncodeToString(raw[:])
	digest := hashToken(token)

	now := s.cfg.Now()
	maxTTL := s.cfg.TrackTTL
	if kind == KindLive {
		maxTTL = s.cfg.LiveMaxTTL
	}
	expiresAt := now.Add(maxTTL)

	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneExpiredLocked(now)
	for len(s.active) >= s.cfg.MaxTokens {
		back := s.ll.Back()
		if back == nil {
			break
		}
		s.retireLocked(back)
	}

	entry := &tokenEntry{
		hash:       digest,
		targetID:   targetID,
		kind:       kind,
		resourceID: resourceID,
		ext:        cleanExt,
		createdAt:  now,
		lastUsed:   now,
		expiresAt:  expiresAt,
	}
	s.active[digest] = s.ll.PushFront(entry)

	return MintedToken{
		Token:      token,
		TargetID:   targetID,
		Kind:       kind,
		ResourceID: resourceID,
		Ext:        cleanExt,
		ExpiresAt:  expiresAt,
	}, nil
}

// Validate checks token hash, binding, and expiry, returning HTTP status 200, 403, or 410.
func (s *TokenStore) Validate(token, kind, resourceID, ext string) (int, error) {
	if token == "" || (kind != KindTrack && kind != KindLive) {
		return 403, ErrTokenInvalid
	}
	digest := hashToken(token)
	now := s.cfg.Now()

	s.mu.Lock()
	defer s.mu.Unlock()

	if elem, ok := s.active[digest]; ok {
		entry := elem.Value.(*tokenEntry)
		if subtle.ConstantTimeCompare(entry.hash[:], digest[:]) != 1 {
			return 403, ErrTokenInvalid
		}
		if !matchesBinding(entry.kind, entry.resourceID, entry.ext, kind, resourceID, ext) {
			return 403, ErrTokenInvalid
		}
		if s.isExpiredLocked(entry, now) {
			s.retireLocked(elem)
			return 410, ErrTokenExpired
		}
		return 200, nil
	}

	if relm, ok := s.retired[digest]; ok {
		re := relm.Value.(*retiredEntry)
		if subtle.ConstantTimeCompare(re.hash[:], digest[:]) == 1 &&
			matchesBinding(re.kind, re.resourceID, re.ext, kind, resourceID, ext) {
			return 410, ErrTokenExpired
		}
	}
	return 403, ErrTokenInvalid
}

// Touch refreshes lastUsed and LRU position for an active token.
func (s *TokenStore) Touch(token string) bool {
	if token == "" {
		return false
	}
	digest := hashToken(token)
	now := s.cfg.Now()

	s.mu.Lock()
	defer s.mu.Unlock()
	elem, ok := s.active[digest]
	if !ok {
		return false
	}
	entry := elem.Value.(*tokenEntry)
	if s.isExpiredLocked(entry, now) {
		s.retireLocked(elem)
		return false
	}
	entry.lastUsed = now
	s.ll.MoveToFront(elem)
	return true
}

// Revoke retires an active token so subsequent validations return 410.
func (s *TokenStore) Revoke(token string) bool {
	if token == "" {
		return false
	}
	digest := hashToken(token)

	s.mu.Lock()
	defer s.mu.Unlock()
	elem, ok := s.active[digest]
	if !ok {
		return false
	}
	s.retireLocked(elem)
	return true
}

// RevokeTarget retires all active tokens associated with targetID.
func (s *TokenStore) RevokeTarget(targetID string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	count := 0
	for elem := s.ll.Back(); elem != nil; {
		prev := elem.Prev()
		entry := elem.Value.(*tokenEntry)
		if entry.targetID == targetID {
			s.retireLocked(elem)
			count++
		}
		elem = prev
	}
	return count
}

// RevokeAll retires every active token.
func (s *TokenStore) RevokeAll() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	count := 0
	for elem := s.ll.Back(); elem != nil; {
		prev := elem.Prev()
		s.retireLocked(elem)
		count++
		elem = prev
	}
	return count
}

// ActiveCount prunes expired tokens and returns the current active count.
func (s *TokenStore) ActiveCount() int {
	now := s.cfg.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneExpiredLocked(now)
	return len(s.active)
}
