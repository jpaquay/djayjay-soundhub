package media

import (
	"container/list"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// CacheStats captures current LRUCache occupancy and activity counters.
type CacheStats struct {
	Entries   int    `json:"entries"`
	Bytes     int64  `json:"bytes"`
	MaxBytes  int64  `json:"max_bytes"`
	Pinned    int    `json:"pinned"`
	Hits      uint64 `json:"hits"`
	Misses    uint64 `json:"misses"`
	Evictions uint64 `json:"evictions"`
}

type cacheEntry struct {
	key     string
	size    int64
	modTime time.Time
}

// LRUCache is a thread-safe O(1) disk-backed LRU cache with active-track pinning
// and atomic temp-file + os.Rename writes.
type LRUCache struct {
	mu           sync.Mutex
	dir          string
	root         *os.Root
	maxBytes     int64
	minFreeBytes int64
	totalBytes   int64
	ll           *list.List
	items        map[string]*list.Element
	pins         map[string]int
	hits         uint64
	misses       uint64
	evictions    uint64
}

// NewLRUCache initializes an LRUCache rooted at dir, bounded by maxBytes.
// Leftover temporary files are cleaned up and existing files are indexed once at startup.
func NewLRUCache(dir string, maxBytes int64) (*LRUCache, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("media: cache dir must be non-empty")
	}
	if maxBytes <= 0 {
		return nil, errors.New("media: cache maxBytes must be > 0")
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("media: resolve cache dir: %w", err)
	}
	if err := os.MkdirAll(absDir, 0o750); err != nil {
		return nil, fmt.Errorf("media: create cache dir: %w", err)
	}
	root, err := os.OpenRoot(absDir)
	if err != nil {
		return nil, fmt.Errorf("media: open cache root: %w", err)
	}

	c := &LRUCache{
		dir:      absDir,
		root:     root,
		maxBytes: maxBytes,
		ll:       list.New(),
		items:    make(map[string]*list.Element),
		pins:     make(map[string]int),
	}

	entries, err := os.ReadDir(absDir)
	if err != nil {
		_ = root.Close()
		return nil, fmt.Errorf("media: read cache dir: %w", err)
	}
	for _, de := range entries {
		name := de.Name()
		if strings.HasPrefix(name, ".tmp-") || strings.HasSuffix(name, ".part") {
			_ = root.Remove(name)
			continue
		}
		if de.IsDir() {
			continue
		}
		if validateCacheKey(name) != nil {
			continue
		}
		info, err := root.Stat(name)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		elem := c.ll.PushBack(&cacheEntry{
			key:     name,
			size:    info.Size(),
			modTime: info.ModTime(),
		})
		c.items[name] = elem
		c.totalBytes += info.Size()
	}
	c.evictLocked()
	return c, nil
}

// SetMinFreeBytes configures the minimum free filesystem space required before writes.
func (c *LRUCache) SetMinFreeBytes(minFreeBytes int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if minFreeBytes < 0 {
		minFreeBytes = 0
	}
	c.minFreeBytes = minFreeBytes
}

// Close closes the underlying os.Root handle.
func (c *LRUCache) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.root != nil {
		err := c.root.Close()
		c.root = nil
		return err
	}
	return nil
}

// validateCacheKey prevents path traversal or hidden temp-file collisions inside the cache root.
func validateCacheKey(key string) error {
	if key == "" || len(key) > 255 {
		return errors.New("media: invalid cache key length")
	}
	if key == "." || key == ".." || strings.HasPrefix(key, ".") || strings.HasPrefix(key, "-") {
		return errors.New("media: invalid cache key prefix")
	}
	for i := 0; i < len(key); i++ {
		b := key[i]
		if b < 0x20 || b == 0x7F || b == '/' || b == '\\' {
			return errors.New("media: invalid character in cache key")
		}
	}
	if strings.Contains(key, "..") {
		return errors.New("media: '..' not allowed in cache key")
	}
	return nil
}

// Pin increments the active pin reference count for key so it will not be evicted.
func (c *LRUCache) Pin(key string) {
	if validateCacheKey(key) != nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pins[key]++
}

// Unpin decrements the active pin reference count for key and triggers eviction if over budget.
func (c *LRUCache) Unpin(key string) {
	if validateCacheKey(key) != nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if cnt, ok := c.pins[key]; ok {
		if cnt <= 1 {
			delete(c.pins, key)
		} else {
			c.pins[key] = cnt - 1
		}
	}
	c.evictLocked()
}

// IsPinned reports whether key currently holds at least one active pin.
func (c *LRUCache) IsPinned(key string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.pins[key] > 0
}

// Get checks if key is cached, promotes it to MRU in O(1), and returns its path and metadata.
func (c *LRUCache) Get(key string) (path string, size int64, modTime time.Time, ok bool) {
	if validateCacheKey(key) != nil {
		return "", 0, time.Time{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.root == nil {
		c.misses++
		return "", 0, time.Time{}, false
	}
	elem, exists := c.items[key]
	if !exists {
		c.misses++
		return "", 0, time.Time{}, false
	}
	entry := elem.Value.(*cacheEntry)
	info, err := c.root.Stat(key)
	if err != nil || !info.Mode().IsRegular() {
		c.ll.Remove(elem)
		delete(c.items, key)
		c.totalBytes -= entry.size
		if c.totalBytes < 0 {
			c.totalBytes = 0
		}
		c.misses++
		return "", 0, time.Time{}, false
	}
	entry.size = info.Size()
	entry.modTime = info.ModTime()
	c.ll.MoveToFront(elem)
	c.hits++
	return filepath.Join(c.dir, key), entry.size, entry.modTime, true
}

// Open promotes key to MRU and returns an os.Root-confined io.ReadSeekCloser and FileInfo.
func (c *LRUCache) Open(key string) (io.ReadSeekCloser, os.FileInfo, error) {
	if validateCacheKey(key) != nil {
		return nil, nil, ErrNotFound
	}
	c.mu.Lock()
	if c.root == nil {
		c.mu.Unlock()
		return nil, nil, ErrNotFound
	}
	elem, exists := c.items[key]
	if !exists {
		c.misses++
		c.mu.Unlock()
		return nil, nil, ErrNotFound
	}
	c.ll.MoveToFront(elem)
	c.hits++
	root := c.root
	c.mu.Unlock()

	f, err := root.Open(key)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			c.mu.Lock()
			if cur, ok := c.items[key]; ok {
				ce := cur.Value.(*cacheEntry)
				c.ll.Remove(cur)
				delete(c.items, key)
				c.totalBytes -= ce.size
			}
			c.mu.Unlock()
			return nil, nil, ErrNotFound
		}
		return nil, nil, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	return f, info, nil
}

// Put writes the contents of r atomically via temp file + os.Rename and updates LRU state.
func (c *LRUCache) Put(key string, r io.Reader) (string, int64, error) {
	return c.PutFromWriter(key, func(w io.Writer) error {
		_, err := io.Copy(w, r)
		return err
	})
}

// PutBytes atomically stores data under key.
func (c *LRUCache) PutBytes(key string, data []byte) (string, error) {
	path, _, err := c.PutFromWriter(key, func(w io.Writer) error {
		_, err := w.Write(data)
		return err
	})
	return path, err
}

// PutFromWriter creates a temporary file inside the cache directory, invokes writeFn,
// syncs, and atomically renames it into place before enforcing the LRU byte budget.
func (c *LRUCache) PutFromWriter(key string, writeFn func(w io.Writer) error) (string, int64, error) {
	if err := validateCacheKey(key); err != nil {
		return "", 0, err
	}
	if err := c.ensureDiskSpace(); err != nil {
		return "", 0, err
	}

	tmp, err := os.CreateTemp(c.dir, ".tmp-*.part")
	if err != nil {
		return "", 0, fmt.Errorf("media: create temp file: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()

	if err := writeFn(tmp); err != nil {
		_ = tmp.Close()
		return "", 0, err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return "", 0, err
	}
	info, err := tmp.Stat()
	if err != nil {
		_ = tmp.Close()
		return "", 0, err
	}
	if err := tmp.Close(); err != nil {
		return "", 0, err
	}

	dstPath := filepath.Join(c.dir, key)
	if err := os.Rename(tmpName, dstPath); err != nil {
		return "", 0, fmt.Errorf("media: atomic rename: %w", err)
	}
	cleanup = false

	c.mu.Lock()
	defer c.mu.Unlock()
	if existing, ok := c.items[key]; ok {
		oldEntry := existing.Value.(*cacheEntry)
		c.totalBytes -= oldEntry.size
		c.ll.Remove(existing)
		delete(c.items, key)
	}
	entry := &cacheEntry{
		key:     key,
		size:    info.Size(),
		modTime: info.ModTime(),
	}
	c.items[key] = c.ll.PushFront(entry)
	c.totalBytes += entry.size
	c.evictLocked()

	return dstPath, entry.size, nil
}

// Remove deletes key from the cache (unless currently pinned; returns false if absent or pinned).
func (c *LRUCache) Remove(key string) bool {
	if validateCacheKey(key) != nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pins[key] > 0 {
		return false
	}
	elem, ok := c.items[key]
	if !ok {
		return false
	}
	entry := elem.Value.(*cacheEntry)
	c.ll.Remove(elem)
	delete(c.items, key)
	c.totalBytes -= entry.size
	if c.totalBytes < 0 {
		c.totalBytes = 0
	}
	if c.root != nil {
		_ = c.root.Remove(key)
	}
	return true
}

// Stats returns a snapshot of cache occupancy and hit/eviction counters.
func (c *LRUCache) Stats() CacheStats {
	c.mu.Lock()
	defer c.mu.Unlock()
	return CacheStats{
		Entries:   len(c.items),
		Bytes:     c.totalBytes,
		MaxBytes:  c.maxBytes,
		Pinned:    len(c.pins),
		Hits:      c.hits,
		Misses:    c.misses,
		Evictions: c.evictions,
	}
}

func (c *LRUCache) evictLocked() {
	if c.root == nil {
		return
	}
	elem := c.ll.Back()
	for c.totalBytes > c.maxBytes && elem != nil {
		prev := elem.Prev()
		entry := elem.Value.(*cacheEntry)
		if c.pins[entry.key] > 0 {
			elem = prev
			continue
		}
		c.ll.Remove(elem)
		delete(c.items, entry.key)
		c.totalBytes -= entry.size
		if c.totalBytes < 0 {
			c.totalBytes = 0
		}
		_ = c.root.Remove(entry.key)
		c.evictions++
		elem = prev
	}
}

func (c *LRUCache) ensureDiskSpace() error {
	c.mu.Lock()
	minFree := c.minFreeBytes
	c.mu.Unlock()
	if minFree <= 0 {
		return nil
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(c.dir, &st); err != nil {
		return nil
	}
	free := int64(st.Bavail) * int64(st.Bsize)
	if free >= minFree {
		return nil
	}
	c.mu.Lock()
	c.evictLocked()
	c.mu.Unlock()
	if err := syscall.Statfs(c.dir, &st); err == nil {
		free = int64(st.Bavail) * int64(st.Bsize)
		if free < minFree {
			return fmt.Errorf("%w: free=%d min=%d", ErrDiskFull, free, minFree)
		}
	}
	return nil
}
