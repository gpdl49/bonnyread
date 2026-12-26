package metadata

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type countingDiscoverer struct {
	Discoverer
	calls atomic.Int32
	fail  bool
	gate  chan struct{}
}

func (d *countingDiscoverer) List(_ context.Context, kind EntityKind, list DiscoverList, page int) (DiscoverPage, error) {
	d.calls.Add(1)
	if d.gate != nil {
		<-d.gate
	}
	if d.fail {
		return DiscoverPage{}, errors.New("unavailable")
	}
	return DiscoverPage{Page: page, Items: []DiscoverItem{{Title: string(kind) + string(list)}}}, nil
}

func (d *countingDiscoverer) Person(_ context.Context, id int64) (Person, error) {
	d.calls.Add(1)
	return Person{Name: "Invented"}, nil
}

func TestCachedDiscovererLifetimes(t *testing.T) {
	source := &countingDiscoverer{}
	cache := NewCachedDiscoverer(source, 2)
	now := time.Date(2031, 1, 1, 0, 0, 0, 0, time.UTC)
	cache.now = func() time.Time { return now }
	ctx := t.Context()

	for range 2 {
		if page, err := cache.List(ctx, Movie, ListPopular, 1); err != nil || page.Items[0].Title != "moviepopular" {
			t.Fatal(page, err)
		}
	}
	if source.calls.Load() != 1 {
		t.Fatalf("calls = %d, want a cache hit", source.calls.Load())
	}
	now = now.Add(DiscoverListTTL + time.Second)
	_, _ = cache.List(ctx, Movie, ListPopular, 1)
	if source.calls.Load() != 2 {
		t.Fatal("a list older than 15 minutes was served from cache")
	}

	_, _ = cache.Person(ctx, 1)
	now = now.Add(DiscoverListTTL + time.Second)
	_, _ = cache.Person(ctx, 1)
	if source.calls.Load() != 3 {
		t.Fatal("a person page was not kept for 6 hours")
	}
	now = now.Add(DiscoverDetailTTL)
	_, _ = cache.Person(ctx, 1)
	if source.calls.Load() != 4 {
		t.Fatal("a person page older than 6 hours was served from cache")
	}

	// Capacity 2: the least recently used entry is evicted.
	_, _ = cache.List(ctx, Series, ListPopular, 1)
	_, _ = cache.List(ctx, Series, ListTrending, 1)
	before := source.calls.Load()
	_, _ = cache.Person(ctx, 1)
	if source.calls.Load() != before+1 {
		t.Fatal("the least recently used entry was not evicted")
	}

	source.fail = true
	if _, err := cache.List(ctx, Movie, ListUpcoming, 1); err == nil {
		t.Fatal("expected the source error")
	}
	source.fail = false
	if _, err := cache.List(ctx, Movie, ListUpcoming, 1); err != nil {
		t.Fatal("an error was cached")
	}
}

func TestCachedDiscovererSharesConcurrentMisses(t *testing.T) {
	source := &countingDiscoverer{gate: make(chan struct{})}
	cache := NewCachedDiscoverer(source, 8)
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			if _, err := cache.List(t.Context(), Movie, ListTrending, 3); err != nil {
				t.Error(err)
			}
		})
	}
	for source.calls.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(10 * time.Millisecond)
	close(source.gate)
	wg.Wait()
	if source.calls.Load() != 1 {
		t.Fatalf("calls = %d, want one shared call", source.calls.Load())
	}
}
