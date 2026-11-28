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

type programCache struct {
	mu    sync.Mutex
	lru   *list.List // front: most recently used; values are *Program
	at    map[string]*list.Element
	bytes int // total length of the cached sources
}

var cache = &programCache{lru: list.New(), at: map[string]*list.Element{}}

func (c *programCache) get(src string) (*Program, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.at[src]
	if !ok {
		return nil, false
	}
	c.lru.MoveToFront(el)
	return el.Value.(*Program), true
}

func (c *programCache) put(p *Program) {
	if len(p.Src) > CacheMaxSource {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.at[p.Src]; ok {
		c.lru.MoveToFront(el)
		return
	}
	c.at[p.Src] = c.lru.PushFront(p)
	c.bytes += len(p.Src)
	for c.lru.Len() > CacheSize || c.bytes > CacheBytes {
		old := c.lru.Back()
		c.lru.Remove(old)
		src := old.Value.(*Program).Src
		delete(c.at, src)
		c.bytes -= len(src)
	}
}

// cacheLen and cached are for tests.
func cacheLen() (programs, bytes int) {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	return cache.lru.Len(), cache.bytes
}

func cached(src string) bool {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	_, ok := cache.at[src]
	return ok
}
