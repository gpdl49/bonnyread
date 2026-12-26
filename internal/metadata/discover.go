package metadata

import (
	"container/list"
	"context"
	"fmt"
	"strings"
	"sync"
	"time"
)

// DiscoverList names a curated list of a discovery source (MET-100).
type DiscoverList string

const (
	ListTrending DiscoverList = "trending"
	ListPopular  DiscoverList = "popular"
	// ListUpcoming is upcoming movies, or series airing in the next week.
	ListUpcoming DiscoverList = "upcoming"
)

// Relation names titles related to one title.
type Relation string

const (
	Recommendations Relation = "recommendations"
	Similar         Relation = "similar"
)

// DiscoverFilter narrows a discover query. Zero values omit a filter.
type DiscoverFilter struct {
	Genres    []int64
	Keywords  []int64
	Companies []int64
	Networks  []int64 // TV only
	Year      int
	// SortBy is a source sort key such as "popularity.desc".
	SortBy string
	Page   int
}

// DiscoverItem is one title in a discovery page. It carries the source ID so
// callers can join it against ExternalID (MET-102).
type DiscoverItem struct {
	Ref      Ref
	Title    string
	Year     int
	Overview string
}

// DiscoverPage is one page of discovery results.
type DiscoverPage struct {
	Page, TotalPages int
	Items            []DiscoverItem
}

// Person is a person page: a name and the titles they are known for.
type Person struct {
	Ref     Ref
	Name    string
	Credits []DiscoverItem
}

// Collection is a movie collection and its parts.
type Collection struct {
	Ref   Ref
	Name  string
	Parts []DiscoverItem
}

// Named is a keyword, company or network.
type Named struct {
	ID   int64
	Name string
}

// Discoverer browses a source for titles to request (MET-100). Results are
// never persisted (MET-101).
type Discoverer interface {
	List(ctx context.Context, kind EntityKind, list DiscoverList, page int) (DiscoverPage, error)
	Discover(ctx context.Context, kind EntityKind, filter DiscoverFilter) (DiscoverPage, error)
	Related(ctx context.Context, ref Ref, relation Relation, page int) (DiscoverPage, error)
	Person(ctx context.Context, id int64) (Person, error)
	Collection(ctx context.Context, id int64) (Collection, error)
	SearchKeywords(ctx context.Context, query string) ([]Named, error)
	SearchCompanies(ctx context.Context, query string) ([]Named, error)
	Network(ctx context.Context, id int64) (Named, error)
}

// Discovery cache lifetimes (MET-101).
const (
	DiscoverListTTL   = 15 * time.Minute
	DiscoverDetailTTL = 6 * time.Hour
)

// CachedDiscoverer caches a Discoverer per node in memory: lists for 15
// minutes, person, collection and network pages for 6 hours (MET-101). It
// stores nothing on disk. Concurrent misses for the same key share one call.
// Errors are not cached.
type CachedDiscoverer struct {
	source Discoverer
	now    func() time.Time

	mu       sync.Mutex
	capacity int
	entries  map[string]*list.Element
	order    *list.List // front is most recently used
	inflight map[string]*call
}

type cacheEntry struct {
	key     string
	value   any
	expires time.Time
}

type call struct {
	done  chan struct{}
	value any
	err   error
}

// NewCachedDiscoverer wraps source with an LRU of at most capacity entries.
func NewCachedDiscoverer(source Discoverer, capacity int) *CachedDiscoverer {
	if capacity <= 0 {
		capacity = 512
	}
	return &CachedDiscoverer{source: source, now: time.Now, capacity: capacity,
		entries: map[string]*list.Element{}, order: list.New(), inflight: map[string]*call{}}
}

var _ Discoverer = (*CachedDiscoverer)(nil)

func cached[T any](ctx context.Context, c *CachedDiscoverer, key string, ttl time.Duration, load func() (T, error)) (T, error) {
	var zero T
	c.mu.Lock()
	if element, ok := c.entries[key]; ok {
		entry := element.Value.(*cacheEntry)
		if c.now().Before(entry.expires) {
			c.order.MoveToFront(element)
			c.mu.Unlock()
			return entry.value.(T), nil
		}
		c.order.Remove(element)
		delete(c.entries, key)
	}
	if pending, ok := c.inflight[key]; ok {
		c.mu.Unlock()
		select {
		case <-pending.done:
		case <-ctx.Done():
			return zero, ctx.Err()
		}
		if pending.err != nil {
			return zero, pending.err
		}
		return pending.value.(T), nil
	}
	pending := &call{done: make(chan struct{})}
	c.inflight[key] = pending
	c.mu.Unlock()

	value, err := load()
	pending.value, pending.err = value, err

	c.mu.Lock()
	delete(c.inflight, key)
	if err == nil {
		c.entries[key] = c.order.PushFront(&cacheEntry{key: key, value: value, expires: c.now().Add(ttl)})
		for c.order.Len() > c.capacity {
			oldest := c.order.Back()
			c.order.Remove(oldest)
			delete(c.entries, oldest.Value.(*cacheEntry).key)
		}
	}
	c.mu.Unlock()
	close(pending.done)
	return value, err
}

func ints(values []int64) string {
	parts := make([]string, len(values))
	for i, value := range values {
		parts[i] = fmt.Sprint(value)
	}
	return strings.Join(parts, ",")
}

func (c *CachedDiscoverer) List(ctx context.Context, kind EntityKind, name DiscoverList, page int) (DiscoverPage, error) {
	key := fmt.Sprintf("list|%s|%s|%d", kind, name, page)
	return cached(ctx, c, key, DiscoverListTTL, func() (DiscoverPage, error) { return c.source.List(ctx, kind, name, page) })
}

func (c *CachedDiscoverer) Discover(ctx context.Context, kind EntityKind, filter DiscoverFilter) (DiscoverPage, error) {
	key := fmt.Sprintf("discover|%s|g=%s|k=%s|c=%s|n=%s|y=%d|s=%s|p=%d", kind, ints(filter.Genres), ints(filter.Keywords),
		ints(filter.Companies), ints(filter.Networks), filter.Year, filter.SortBy, filter.Page)
	return cached(ctx, c, key, DiscoverListTTL, func() (DiscoverPage, error) { return c.source.Discover(ctx, kind, filter) })
}

func (c *CachedDiscoverer) Related(ctx context.Context, ref Ref, relation Relation, page int) (DiscoverPage, error) {
	key := fmt.Sprintf("related|%s|%s|%s|%s|%d", ref.Source, ref.Kind, ref.ID, relation, page)
	return cached(ctx, c, key, DiscoverListTTL, func() (DiscoverPage, error) { return c.source.Related(ctx, ref, relation, page) })
}

func (c *CachedDiscoverer) Person(ctx context.Context, id int64) (Person, error) {
	return cached(ctx, c, fmt.Sprintf("person|%d", id), DiscoverDetailTTL, func() (Person, error) { return c.source.Person(ctx, id) })
}

func (c *CachedDiscoverer) Collection(ctx context.Context, id int64) (Collection, error) {
	return cached(ctx, c, fmt.Sprintf("collection|%d", id), DiscoverDetailTTL,
		func() (Collection, error) { return c.source.Collection(ctx, id) })
}

func (c *CachedDiscoverer) SearchKeywords(ctx context.Context, query string) ([]Named, error) {
	return cached(ctx, c, "keywords|"+query, DiscoverListTTL, func() ([]Named, error) { return c.source.SearchKeywords(ctx, query) })
}

func (c *CachedDiscoverer) SearchCompanies(ctx context.Context, query string) ([]Named, error) {
	return cached(ctx, c, "companies|"+query, DiscoverListTTL, func() ([]Named, error) { return c.source.SearchCompanies(ctx, query) })
}

func (c *CachedDiscoverer) Network(ctx context.Context, id int64) (Named, error) {
	return cached(ctx, c, fmt.Sprintf("network|%d", id), DiscoverDetailTTL, func() (Named, error) { return c.source.Network(ctx, id) })
}
