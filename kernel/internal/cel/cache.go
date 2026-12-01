package cel

import (
	"container/list"
	"sync"
)

// Compile keeps at most CacheSize programs whose sources total at most CacheBytes, least recently used evicted
// first, and never one longer than CacheMaxSource: client filters are caller-written, so an unbounded cache would
// grow with every distinct filter (contract 0088). A parsed tree takes at most about 45 bytes per source byte, so
// the cache holds at most about 45 MB. The longest expression in rangka-apps is under 4 kB; all of their sources
// together are far under CacheBytes.
const (
	CacheSize      = 4096
	CacheBytes     = 1 << 20
	CacheMaxSource = 8192
)

// lru is a string-keyed cache of at most size entries whose keys total at most bytes, least recently used evicted
// first. It is safe for concurrent use.
type lru[V any] struct {
	mu          sync.Mutex
	size, limit int
	l           *list.List // front: most recently used; values are *entry[V]
	at          map[string]*list.Element
	bytes       int // total length of the keys
}

type entry[V any] struct {
	key string
	v   V
}

func newLRU[V any](size, bytes int) *lru[V] {
	return &lru[V]{size: size, limit: bytes, l: list.New(), at: map[string]*list.Element{}}
}

func (c *lru[V]) get(key string) (V, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.at[key]
	if !ok {
		var zero V
		return zero, false
	}
	c.l.MoveToFront(el)
	return el.Value.(*entry[V]).v, true
}

func (c *lru[V]) put(key string, v V) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.at[key]; ok {
		c.l.MoveToFront(el)
		return
	}
	c.at[key] = c.l.PushFront(&entry[V]{key, v})
	c.bytes += len(key)
	for c.l.Len() > c.size || c.bytes > c.limit {
		old := c.l.Back()
		c.l.Remove(old)
		k := old.Value.(*entry[V]).key
		delete(c.at, k)
		c.bytes -= len(k)
	}
}

func (c *lru[V]) stats() (entries, bytes int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.l.Len(), c.bytes
}

func (c *lru[V]) has(key string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.at[key]
	return ok
}

var cache = newLRU[*Program](CacheSize, CacheBytes)

func cachedProgram(src string) (*Program, bool) { return cache.get(src) }

func cacheProgram(p *Program) {
	if len(p.Src) <= CacheMaxSource {
		cache.put(p.Src, p)
	}
}

// cacheLen and cached are for tests.
func cacheLen() (programs, bytes int) { return cache.stats() }
func cached(src string) bool          { return cache.has(src) }
