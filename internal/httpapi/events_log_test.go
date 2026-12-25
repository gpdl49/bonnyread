package httpapi

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// cursorBackend serves opaque change-log cursors through EventLog
// (PLT-068) and wakes streams through EventsChanged (PLT-069).
type cursorBackend struct {
	*fakeBackend
	mu      sync.Mutex
	log     []Event
	changed chan struct{}
	starts  []string
}

// Authenticate returns a principal limited to library:read.
func (b *cursorBackend) Authenticate(ctx context.Context, kind CredentialKind, token string) (Principal, error) {
	principal, err := b.fakeBackend.Authenticate(ctx, kind, token)
	if principal.Authenticated() {
		principal.Role, principal.Grants = "viewer", []string{"library:read"}
	}
	return principal, err
}

func (b *cursorBackend) EventStart(_ context.Context, last string) (string, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.starts = append(b.starts, last)
	if last == "" {
		return b.log[len(b.log)-1].Cursor, false, nil
	}
	for _, event := range b.log {
		if event.Cursor == last {
			return last, false, nil
		}
	}
	return b.log[len(b.log)-1].Cursor, true, nil
}

func (b *cursorBackend) EventsAfterCursor(_ context.Context, cursor string, limit int) ([]Event, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var batch []Event
	seen := false
	for _, event := range b.log {
		if seen && len(batch) < limit {
			batch = append(batch, event)
		}
		seen = seen || event.Cursor == cursor
	}
	return batch, nil
}

func (b *cursorBackend) EventsChanged() <-chan struct{} {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.changed
}

func (b *cursorBackend) append(event Event) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.log = append(b.log, event)
	close(b.changed)
	b.changed = make(chan struct{})
}

func TestEventStreamUsesOpaqueCursorsAndWakes(t *testing.T) {
	const first, second = "7500000000000000000042", "7510000000000000000040"
	b := &cursorBackend{fakeBackend: &fakeBackend{}, changed: make(chan struct{}), log: []Event{
		{Cursor: "0", Topic: "jobs", Type: "job", Data: []byte(`{}`)},
		{Cursor: first, Topic: "jobs", Type: "job", Data: []byte(`{"n":1}`)},
	}}
	// A long poll interval shows that delivery follows EventsChanged.
	h, err := newHandler(b, testOrigin, time.Hour, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(h)
	defer ts.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r, _ := http.NewRequestWithContext(ctx, "GET", ts.URL+"/api/v1/events", nil)
	r.AddCookie(&http.Cookie{Name: sessionCookie, Value: "session-token"})
	r.Header.Set("Last-Event-ID", "0")
	resp, err := ts.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	reader := bufio.NewReader(resp.Body)
	frame := func() string {
		t.Helper()
		var result strings.Builder
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				t.Fatal(err)
			}
			if line == "\n" {
				return result.String()
			}
			result.WriteString(line)
		}
	}
	if got := frame(); got != "retry: 3000\n" {
		t.Fatalf("initial frame %q", got)
	}
	if got := frame(); got != "id: "+first+"\nevent: job\ndata: {\"n\":1}\n" {
		t.Fatalf("replay %q", got)
	}
	// A change whose audience permission the principal lacks is skipped.
	b.append(Event{Cursor: "7505000000000000000041", Topic: "jobs", Type: "job", Data: []byte(`{"n":2}`), Permission: "activity:read"})
	time.Sleep(50 * time.Millisecond)
	b.append(Event{Cursor: second, Topic: "jobs", Type: "job", Data: []byte(`{"n":3}`), Permission: "library:read"})
	if got := frame(); got != "id: "+second+"\nevent: job\ndata: {\"n\":3}\n" {
		t.Fatalf("woken frame %q", got)
	}
}

func TestEventStreamRejectsMalformedCursor(t *testing.T) {
	h := handlerFor(t, &fakeBackend{})
	for _, id := range []string{"9223372036854775808", "00000000000000000000000000001", "1x", "99999999999999999999" + "0000000000000000001"} {
		r := request("GET", "/api/v1/events", "")
		r.Header.Set("Last-Event-ID", id)
		if w := serve(h, r); w.Code != 400 {
			t.Fatalf("Last-Event-ID %q: status %d", id, w.Code)
		}
	}
}
