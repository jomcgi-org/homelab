package github

import (
	"sort"
	"sync"
)

// DefaultETagEntries bounds an ETagCache whose Max is 0.
const DefaultETagEntries = 1024

// ETagCache keeps REST GET responses with their ETags. A client with one
// sends If-None-Match on every repeated read, and GitHub answers an
// unchanged resource with 304 Not Modified, which costs no rate limit. The
// least recently used entry goes first once Max entries are held.
type ETagCache struct {
	// Max bounds the entries kept, DefaultETagEntries when 0.
	Max int
	// MaxBody, when above 0, bounds the body size kept. A larger response
	// is not cached, and its next read is unconditional.
	MaxBody int
	// Observe, when set, is told whether each conditional read was answered
	// 304 (true) or with a changed body (false).
	Observe func(notModified bool)

	mu        sync.Mutex
	entries   map[string]*etagEntry
	clock     uint64
	evictions uint64
}

type etagEntry struct {
	etag string
	body []byte
	used uint64
}

func (c *ETagCache) get(key string) (string, []byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok {
		return "", nil, false
	}
	c.clock++
	e.used = c.clock
	return e.etag, e.body, true
}

func (c *ETagCache) put(key, etag string, body []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.MaxBody > 0 && len(body) > c.MaxBody {
		delete(c.entries, key) // an older, smaller body is stale now
		return
	}
	if c.entries == nil {
		c.entries = map[string]*etagEntry{}
	}
	limit := c.Max
	if limit <= 0 {
		limit = DefaultETagEntries
	}
	if _, ok := c.entries[key]; !ok && len(c.entries) >= limit {
		var oldest string
		var at uint64
		for k, e := range c.entries {
			if oldest == "" || e.used < at {
				oldest, at = k, e.used
			}
		}
		delete(c.entries, oldest)
		c.evictions++
	}
	c.clock++
	c.entries[key] = &etagEntry{etag: etag, body: body, used: c.clock}
}

func (c *ETagCache) observe(notModified bool) {
	if c.Observe != nil {
		c.Observe(notModified)
	}
}

// Len is the number of cached responses.
func (c *ETagCache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}

// Evictions is the number of entries dropped to stay within Max. A later
// read of an evicted path is unconditional, as after a restart.
func (c *ETagCache) Evictions() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.evictions
}

// ETagEntry is one cached response, kept so a new process can send
// conditional reads at once instead of reading every path cold.
type ETagEntry struct {
	Path string
	ETag string
	Body []byte
}

// Entries lists the cached responses, least recently used first.
func (c *ETagCache) Entries() []ETagEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	type used struct {
		e    ETagEntry
		used uint64
	}
	all := make([]used, 0, len(c.entries))
	for path, e := range c.entries {
		all = append(all, used{ETagEntry{Path: path, ETag: e.etag, Body: e.body}, e.used})
	}
	sort.Slice(all, func(i, j int) bool { return all[i].used < all[j].used })
	out := make([]ETagEntry, len(all))
	for i, u := range all {
		out[i] = u.e
	}
	return out
}

// Restore adds entries in order, least recently used first, within Max and
// MaxBody. A path the cache already holds keeps its newer entry. A restored
// entry only makes a read conditional: GitHub answers 304 only while the
// resource still matches the ETag, so an old entry never serves stale data.
func (c *ETagCache) Restore(entries []ETagEntry) int {
	n := 0
	for _, e := range entries {
		if e.Path == "" || e.ETag == "" {
			continue
		}
		c.mu.Lock()
		_, held := c.entries[e.Path]
		c.mu.Unlock()
		if held {
			continue
		}
		c.put(e.Path, e.ETag, e.Body)
		n++
	}
	return n
}
