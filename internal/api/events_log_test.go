package api

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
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
func (b *cursorBackend) Authenticate(ctx context.Context, kind access.CredentialKind, token string) (access.Principal, error) {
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
	h, err := newHandler(b, testOrigin, time.Hour, time.Hour, nil)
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

// ephemeralBackend adds an EphemeralSource to cursorBackend (PLT-071).
type ephemeralBackend struct {
	*cursorBackend
	events     chan Event
	subscribed chan struct{}
	stopped    chan struct{}
}

func (b *ephemeralBackend) SubscribeEphemeral() (<-chan Event, func()) {
	close(b.subscribed)
	return b.events, func() { close(b.stopped) }
}

func TestEventStreamDeliversEphemeralChangesWithoutIDs(t *testing.T) {
	const first = "7500000000000000000042"
	b := &ephemeralBackend{
		cursorBackend: &cursorBackend{fakeBackend: &fakeBackend{}, changed: make(chan struct{}), log: []Event{
			{Cursor: first, Topic: "jobs", Type: "job", Data: []byte(`{}`)},
		}},
		events: make(chan Event, 8), subscribed: make(chan struct{}), stopped: make(chan struct{}),
	}
	h, err := newHandler(b, testOrigin, time.Hour, time.Hour, nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(h)
	defer ts.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r, _ := http.NewRequestWithContext(ctx, "GET", ts.URL+"/api/v1/events", nil)
	r.AddCookie(&http.Cookie{Name: sessionCookie, Value: "session-token"})
	resp, err := ts.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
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
	<-b.subscribed
	// Skipped: a permission the viewer lacks, and a type streams do not carry.
	b.events <- Event{Type: "download.progress", Topic: "activity", Data: []byte(`{"id":"hidden"}`), Permission: "activity:read"}
	b.events <- Event{Type: "debug.noise", Topic: "activity", Data: []byte(`{}`)}
	b.events <- Event{Type: "download.progress", Topic: "activity", Data: []byte(`{ "id": "d1", "progress": 0.5 }`), Permission: "library:read"}
	if got := frame(); got != "event: download.progress\ndata: {\"id\":\"d1\",\"progress\":0.5}\n" {
		t.Fatalf("ephemeral frame %q", got)
	}
	b.events <- Event{Type: "resync", Topic: "activity", Data: []byte(`{"type":"resync","topic":"activity"}`)}
	if got := frame(); got != "event: resync\ndata: {\"type\":\"resync\",\"topic\":\"activity\"}\n" {
		t.Fatalf("resync frame %q", got)
	}
	// Logged changes keep their cursors alongside ephemeral ones.
	b.append(Event{Cursor: "7510000000000000000040", Topic: "jobs", Type: "job", Data: []byte(`{"n":1}`)})
	if got := frame(); got != "id: 7510000000000000000040\nevent: job\ndata: {\"n\":1}\n" {
		t.Fatalf("logged frame %q", got)
	}
	_ = resp.Body.Close()
	cancel()
	select {
	case <-b.stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("stream did not end its ephemeral subscription")
	}
}
