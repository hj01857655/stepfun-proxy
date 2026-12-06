package main

import (
	"crypto/sha256"
	"sync"
	"time"
)

const defaultCacheTTL = 5 * time.Minute

type cacheEntry struct {
	status  int
	header  map[string][]string
	body    []byte
	expires time.Time
}

type responseCache struct {
	mu         sync.Mutex
	ttl        time.Duration
	maxEntries int
	maxBytes   int
	entries    map[string]*cacheEntry
	order      []string
	hits       uint64
	misses     uint64
}

func newResponseCache(ttl time.Duration, maxEntries, maxBytes int) *responseCache {
	if ttl <= 0 || maxEntries <= 0 || maxBytes <= 0 {
		return nil
	}
	return &responseCache{ttl: ttl, maxEntries: maxEntries, maxBytes: maxBytes, entries: make(map[string]*cacheEntry)}
}

func cacheKey(method, path string, body []byte) string {
	sum := sha256.Sum256(append(append([]byte(method+"\n"+path+"\n"), body...), 0))
	return string(sum[:])
}

func (c *responseCache) get(key string, now time.Time) (cacheEntry, bool) {
	if c == nil {
		return cacheEntry{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if !ok {
		c.misses++
		return cacheEntry{}, false
	}
	if !now.Before(entry.expires) {
		delete(c.entries, key)
		c.misses++
		return cacheEntry{}, false
	}
	c.hits++
	for i, item := range c.order {
		if item == key {
			c.order = append(c.order[:i], c.order[i+1:]...)
			break
		}
	}
	c.order = append(c.order, key)
	result := cacheEntry{status: entry.status, header: entry.header, body: entry.body, expires: entry.expires}
	return result, true
}

func (c *responseCache) put(key string, entry cacheEntry, now time.Time) {
	if c == nil {
		return
	}
	entry.expires = now.Add(c.ttl)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries[key] = &entry
	c.order = append(c.order, key)
	for len(c.order) > c.maxEntries {
		delete(c.entries, c.order[0])
		c.order = c.order[1:]
	}
}

func (c *responseCache) snapshot() map[string]any {
	if c == nil {
		return map[string]any{"enabled": false}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return map[string]any{"enabled": true, "entries": len(c.entries), "hits": c.hits, "misses": c.misses, "ttlSeconds": int(c.ttl.Seconds())}
}
