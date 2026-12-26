package security

import (
	"container/list"
	"net"
	"net/http"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

const (
	defaultRateMaxEntries = 10000
	defaultRateTTL        = 10 * time.Minute
)

type rateEntry struct {
	ip       string
	limiter  *rate.Limiter
	lastSeen time.Time
	elem     *list.Element
}

// RateLimiter enforces per-IP token-bucket rate limits with bounded memory and TTL eviction.
type RateLimiter struct {
	rps            rate.Limit
	burst          int
	maxEntries     int
	ttl            time.Duration
	trustedProxies []*net.IPNet
	now            func() time.Time

	mu      sync.Mutex
	entries map[string]*rateEntry
	lru     *list.List
}

// NewRateLimiter constructs a bounded per-IP token-bucket rate limiter.
func NewRateLimiter(rps float64, burst int, maxEntries int, ttl time.Duration, trustedProxies []*net.IPNet) *RateLimiter {
	if rps <= 0 {
		rps = 30
	}
	if burst <= 0 {
		burst = 60
	}
	if maxEntries <= 0 {
		maxEntries = defaultRateMaxEntries
	}
	if ttl <= 0 {
		ttl = defaultRateTTL
	}
	return &RateLimiter{
		rps:            rate.Limit(rps),
		burst:          burst,
		maxEntries:     maxEntries,
		ttl:            ttl,
		trustedProxies: trustedProxies,
		now:            time.Now,
		entries:        make(map[string]*rateEntry),
		lru:            list.New(),
	}
}

// Allow reports whether a request from ip is permitted at the current time.
func (rl *RateLimiter) Allow(ip string) bool {
	if ip == "" {
		ip = "unknown"
	}
	now := rl.now()

	rl.mu.Lock()
	defer rl.mu.Unlock()

	rl.evictExpiredLocked(now)

	if entry, ok := rl.entries[ip]; ok {
		entry.lastSeen = now
		rl.lru.MoveToFront(entry.elem)
		return entry.limiter.AllowN(now, 1)
	}

	for len(rl.entries) >= rl.maxEntries {
		back := rl.lru.Back()
		if back == nil {
			break
		}
		oldest := back.Value.(*rateEntry)
		rl.lru.Remove(back)
		delete(rl.entries, oldest.ip)
	}

	lim := rate.NewLimiter(rl.rps, rl.burst)
	entry := &rateEntry{
		ip:       ip,
		limiter:  lim,
		lastSeen: now,
	}
	entry.elem = rl.lru.PushFront(entry)
	rl.entries[ip] = entry
	return lim.AllowN(now, 1)
}

// Len returns the number of active IP entries currently tracked.
func (rl *RateLimiter) Len() int {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	return len(rl.entries)
}

// Middleware applies the per-IP rate limiter to incoming HTTP requests.
func (rl *RateLimiter) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ip := ClientIP(r, rl.trustedProxies)
		if !rl.Allow(ip) {
			w.Header().Set("Retry-After", "1")
			WriteJSONError(w, http.StatusTooManyRequests, "rate limit exceeded")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (rl *RateLimiter) evictExpiredLocked(now time.Time) {
	cutoff := now.Add(-rl.ttl)
	for {
		back := rl.lru.Back()
		if back == nil {
			return
		}
		entry := back.Value.(*rateEntry)
		if entry.lastSeen.After(cutoff) {
			return
		}
		rl.lru.Remove(back)
		delete(rl.entries, entry.ip)
	}
}
