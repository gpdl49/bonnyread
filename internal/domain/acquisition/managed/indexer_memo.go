package managed

import (
	"context"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

// Query memo bounds (ACQ-085, OPN-004).
const (
	indexerQueryMemoTTL     = 10 * time.Minute
	indexerQueryMemoEntries = 512
)

// indexerQueryMemo coalesces identical in-flight indexer queries on this node
// and serves a repeated identical query from a 10-minute memo, so neither
// spends budget twice (ACQ-085). RSS polls bypass it.
type indexerQueryMemo struct {
	mu       sync.Mutex
	pages    map[string]memoPage
	inflight map[string]*memoCall
}

type memoPage struct {
	page    acquisition.Page
	expires time.Time
}

type memoCall struct {
	done chan struct{}
	page acquisition.Page
	err  error
}

// indexerQueryKey identifies a canonical query: the indexer's settings
// version, the sorted query parameters and the page window.
func indexerQueryKey(row *ent.Indexer, query url.Values, offset, limit int) string {
	return row.ID + "\x00" + strconv.Itoa(row.Version) + "\x00" + query.Encode() + "\x00" +
		strconv.Itoa(offset) + "\x00" + strconv.Itoa(limit)
}

// do returns the memoized page for key, joins an identical query in flight or
// runs fetch. Only successful pages are memoized.
func (memo *indexerQueryMemo) do(ctx context.Context, key string, now time.Time, fetch func() (acquisition.Page, error)) (acquisition.Page, error) {
	memo.mu.Lock()
	if memo.pages == nil {
		memo.pages, memo.inflight = map[string]memoPage{}, map[string]*memoCall{}
	}
	if hit, ok := memo.pages[key]; ok && now.Before(hit.expires) {
		memo.mu.Unlock()
		return hit.page, nil
	}
	if call, ok := memo.inflight[key]; ok {
		memo.mu.Unlock()
		select {
		case <-call.done:
			return call.page, call.err
		case <-ctx.Done():
			return acquisition.Page{}, ctx.Err()
		}
	}
	call := &memoCall{done: make(chan struct{})}
	memo.inflight[key] = call
	memo.mu.Unlock()

	call.page, call.err = fetch()

	memo.mu.Lock()
	current := memo.inflight[key] == call
	if current {
		delete(memo.inflight, key)
	}
	if current && call.err == nil {
		if len(memo.pages) >= indexerQueryMemoEntries {
			for stale, entry := range memo.pages {
				if !now.Before(entry.expires) {
					delete(memo.pages, stale)
				}
			}
			for stale := range memo.pages {
				if len(memo.pages) < indexerQueryMemoEntries {
					break
				}
				delete(memo.pages, stale)
			}
		}
		memo.pages[key] = memoPage{page: call.page, expires: now.Add(indexerQueryMemoTTL)}
	}
	memo.mu.Unlock()
	close(call.done)
	return call.page, call.err
}

func (memo *indexerQueryMemo) deleteIndexer(id string) {
	memo.mu.Lock()
	defer memo.mu.Unlock()
	prefix := id + "\x00"
	for key := range memo.pages {
		if strings.HasPrefix(key, prefix) {
			delete(memo.pages, key)
		}
	}
	for key := range memo.inflight {
		if strings.HasPrefix(key, prefix) {
			delete(memo.inflight, key)
		}
	}
}
