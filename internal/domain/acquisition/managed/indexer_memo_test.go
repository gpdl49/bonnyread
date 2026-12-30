package managed

import (
	"context"
	"errors"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

// TestIndexerQueryMemo checks ACQ-085: identical queries in flight run once,
// a repeat within 10 minutes is served from the memo, failures and other
// versions of the indexer are not, and the memo expires.
func TestIndexerQueryMemo(t *testing.T) {
	var memo indexerQueryMemo
	row := &ent.Indexer{ID: "idx", Version: 1}
	key := indexerQueryKey(row, url.Values{"q": {"Lanterns"}, "t": {"movie"}}, 0, 100)
	if key != indexerQueryKey(row, url.Values{"t": {"movie"}, "q": {"Lanterns"}}, 0, 100) {
		t.Fatal("parameter order changed the key")
	}
	var calls atomic.Int32
	release := make(chan struct{})
	fetch := func() (acquisition.Page, error) {
		calls.Add(1)
		<-release
		return acquisition.Page{Count: 7}, nil
	}
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			page, err := memo.do(context.Background(), key, now, fetch)
			if err != nil || page.Count != 7 {
				t.Errorf("coalesced page %+v, %v", page, err)
			}
		}()
	}
	for {
		memo.mu.Lock()
		running := len(memo.inflight) == 1
		memo.mu.Unlock()
		if running {
			break
		}
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	close(release)
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatalf("%d upstream calls for identical in-flight queries", calls.Load())
	}
	immediate := func() (acquisition.Page, error) { calls.Add(1); return acquisition.Page{Count: 9}, nil }
	if page, _ := memo.do(context.Background(), key, now.Add(9*time.Minute), immediate); page.Count != 7 || calls.Load() != 1 {
		t.Fatalf("repeat within the memo went upstream: %+v", page)
	}
	if page, _ := memo.do(context.Background(), key, now.Add(10*time.Minute), immediate); page.Count != 9 || calls.Load() != 2 {
		t.Fatalf("expired memo served %+v", page)
	}
	other := indexerQueryKey(&ent.Indexer{ID: "idx", Version: 2}, url.Values{"q": {"Lanterns"}, "t": {"movie"}}, 0, 100)
	failing := func() (acquisition.Page, error) { calls.Add(1); return acquisition.Page{}, errors.New("upstream down") }
	for range 2 {
		if _, err := memo.do(context.Background(), other, now, failing); err == nil {
			t.Fatal("failure was memoized")
		}
	}
	if calls.Load() != 4 {
		t.Fatalf("calls %d: an edited indexer or a failure was served from the memo", calls.Load())
	}
}

func TestIndexerQueryMemoDeletionWhileFetching(t *testing.T) {
	var memo indexerQueryMemo
	now := time.Now()
	key := indexerQueryKey(&ent.Indexer{ID: "deleted"}, nil, 0, 1)
	other := indexerQueryKey(&ent.Indexer{ID: "another-tracker"}, nil, 0, 1)
	fetch := func() (acquisition.Page, error) { return acquisition.Page{Count: 1}, nil }
	if _, err := memo.do(t.Context(), other, now, fetch); err != nil {
		t.Fatal(err)
	}
	started, resume, returned := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(returned)
		_, _ = memo.do(t.Context(), key, now, func() (acquisition.Page, error) {
			close(started)
			<-resume
			return fetch()
		})
	}()
	<-started
	memo.deleteIndexer("deleted")
	close(resume)
	<-returned
	if _, ok := memo.pages[key]; ok {
		t.Fatal("a request in flight repopulated the deleted indexer's memo")
	}
	if _, ok := memo.pages[other]; !ok {
		t.Fatal("deletion cleared an unrelated indexer's memo")
	}
}
