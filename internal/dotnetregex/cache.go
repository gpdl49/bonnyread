package dotnetregex

import (
	"container/list"
	"sync"

	"github.com/dlclark/regexp2"
)

// DefaultCacheSize is the node-local bound of PRF-100.
const DefaultCacheSize = 8192

// Cache is a node-local LRU of compiled patterns, addressed by the content
// of the normalised pattern and the options. Entries are immutable, so an
// edited pattern gets a new key and needs no invalidation. Compile errors are
// not cached. A Cache is safe for concurrent use.
type Cache struct {
	mu    sync.Mutex
	limit int
	order *list.List
	items map[Key]*list.Element
}

// NewCache returns a cache holding at most limit patterns.
func NewCache(limit int) *Cache {
	if limit < 1 {
		limit = 1
	}
	return &Cache{limit: limit, order: list.New(), items: make(map[Key]*list.Element)}
}

var shared = NewCache(DefaultCacheSize)

// Compile normalises and compiles pattern through the shared node cache.
func Compile(pattern string) (*Regex, error) { return shared.Compile(pattern) }

// CompileCaseSensitive compiles through the shared cache with .NET's default
// case sensitivity. Inline pattern options still apply.
func CompileCaseSensitive(pattern string) (*Regex, error) {
	return shared.compile(pattern, regexp2.None)
}

// SharedLen reports the number of patterns in the shared cache
// (bonnyread_regex_cache_entries, PRF-109).
func SharedLen() int { return shared.Len() }

// Compile returns the cached pattern for the normalised text, compiling it
// on a miss.
func (c *Cache) Compile(pattern string) (*Regex, error) {
	return c.compile(pattern, regexp2.IgnoreCase)
}

func (c *Cache) compile(pattern string, options regexp2.RegexOptions) (*Regex, error) {
	normalized, err := Normalize(pattern)
	if err != nil {
		return nil, &CompileError{Err: err}
	}
	key := keyOf(normalized, options)
	c.mu.Lock()
	if element, ok := c.items[key]; ok {
		c.order.MoveToFront(element)
		c.mu.Unlock()
		return element.Value.(*Regex), nil
	}
	c.mu.Unlock()

	// Compile outside the lock. A concurrent miss on the same key compiles
	// twice and keeps the first entry stored.
	compiled, err := compileNormalized(normalized, options)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if element, ok := c.items[key]; ok {
		c.order.MoveToFront(element)
		return element.Value.(*Regex), nil
	}
	c.items[key] = c.order.PushFront(compiled)
	for c.order.Len() > c.limit {
		oldest := c.order.Back()
		c.order.Remove(oldest)
		delete(c.items, oldest.Value.(*Regex).key)
		noteCacheEvict()
	}
	return compiled, nil
}

// Len reports the number of cached patterns.
func (c *Cache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.order.Len()
}
