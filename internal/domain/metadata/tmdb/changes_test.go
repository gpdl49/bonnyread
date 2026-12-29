package tmdb

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/metadata"
)

func TestChangesWindowsAndPagination(t *testing.T) {
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		page, err := strconv.Atoi(q.Get("page"))
		if err != nil || page < 1 || page > 2 {
			t.Error("unexpected changes page")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch r.URL.Path {
		case "/3/movie/changes":
			if q.Get("start_date") != "2040-05-01" || q.Get("end_date") != "2040-05-15" {
				t.Error("expected a UTC date window on every page")
			}
		case "/3/tv/changes":
			if q.Has("start_date") || q.Has("end_date") {
				t.Error("expected no dates for TMDb's default window")
			}
		default:
			t.Error("unexpected changes path")
		}
		_, _ = fmt.Fprintf(w, `{"page":%d,"total_pages":2,"results":[{"id":%d,"adult":null}]}`, page, 40+page)
	})
	client.now = func() time.Time { return time.Date(2040, 5, 15, 12, 0, 0, 0, time.UTC) }
	start := time.Date(2040, 5, 2, 1, 0, 0, 0, time.FixedZone("fixture", 2*3600))
	for _, test := range []struct {
		kind  metadata.EntityKind
		since time.Time
	}{
		{kind: metadata.Movie, since: start},
		{kind: metadata.Series},
	} {
		batch, err := client.Changes(t.Context(), test.kind, test.since)
		if err != nil || len(batch.Changes) != 2 || batch.Changes[0].Ref != ref(test.kind, 41) ||
			batch.Changes[1].Ref != ref(test.kind, 42) || !batch.Changes[0].ChangedAt.IsZero() {
			t.Fatalf("unexpected changes: %v, %v", batch, err)
		}
	}
	if _, err := client.Changes(t.Context(), metadata.Movie, start.AddDate(0, 0, -1)); !errors.Is(err, ErrChangeWindow) {
		t.Fatalf("expected ErrChangeWindow, got %v", err)
	}
	if _, err := client.ChangesBetween(t.Context(), metadata.Movie, client.now(), start); !errors.Is(err, ErrChangeWindow) {
		t.Fatalf("expected ErrChangeWindow for reversed dates, got %v", err)
	}
}

func TestChangeCursorBoundaries(t *testing.T) {
	now := time.Date(2040, 5, 15, 12, 0, 0, 0, time.UTC)
	cutoff := now.Add(-14 * 24 * time.Hour)
	for _, tc := range []struct {
		name   string
		cursor time.Time
		valid  bool
	}{
		{"exactly 14 days", cutoff, true},
		{"older but same UTC date", cutoff.Add(-time.Nanosecond), false},
		{"future but same UTC date", now.Add(time.Nanosecond), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				if !tc.valid {
					t.Errorf("invalid cursor sent a request to %s", r.URL)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				q := r.URL.Query()
				if r.URL.Path != "/3/tv/changes" || q.Get("page") != "1" ||
					q.Get("start_date") != "2040-05-01" || q.Get("end_date") != "2040-05-15" {
					t.Errorf("unexpected request: %s", r.URL)
				}
				io.WriteString(w, `{"page":1,"total_pages":0,"total_results":0,"results":[]}`)
			})
			client.now = func() time.Time { return now }
			batch, err := client.Changes(t.Context(), metadata.Series, tc.cursor)
			if len(batch.Changes) != 0 || (tc.valid && err != nil) || (!tc.valid && !errors.Is(err, ErrChangeWindow)) {
				t.Fatalf("unexpected batch or error: %v, %v", batch, err)
			}
		})
	}
}

func TestChangesFollowPageLimit(t *testing.T) {
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		page, err := strconv.Atoi(r.URL.Query().Get("page"))
		if r.URL.Path != "/3/movie/changes" || err != nil || page < 1 || page > 500 {
			t.Errorf("unexpected request: %s", r.URL)
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, `{"page":%d,"total_pages":500,"results":[{"id":%d}]}`, page, page)
	})
	batch, err := client.Changes(t.Context(), metadata.Movie, time.Time{})
	if err != nil || len(batch.Changes) != 500 || batch.Changes[499].Ref != ref(metadata.Movie, 500) {
		t.Fatalf("expected 500 pages of changes, got %d changes: %v", len(batch.Changes), err)
	}
}

func TestChangesDiscardPartialBatch(t *testing.T) {
	for _, tc := range []struct {
		name   string
		reply  string
		status int
	}{
		{"wrong page", `{"page":1,"total_pages":2,"results":[{"id":42}]}`, http.StatusOK},
		{"missing page count", `{"page":2,"results":[]}`, http.StatusOK},
		{"page count shrank", `{"page":2,"total_pages":1,"results":[]}`, http.StatusOK},
		{"empty final page", `{"page":2,"total_pages":2,"results":[]}`, http.StatusOK},
		{"invalid ID", `{"page":2,"total_pages":2,"results":[{"id":0}]}`, http.StatusOK},
		{"provider unavailable", "", http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Query().Get("page") {
				case "1":
					io.WriteString(w, `{"page":1,"total_pages":2,"results":[{"id":41}]}`)
				case "2":
					w.WriteHeader(tc.status)
					io.WriteString(w, tc.reply)
				default:
					t.Errorf("unexpected page request: %s", r.URL)
					http.NotFound(w, r)
				}
			})
			batch, err := client.Changes(t.Context(), metadata.Movie, time.Time{})
			if err == nil || len(batch.Changes) != 0 {
				t.Fatalf("expected a failed poll without partial changes: %v, %v", batch, err)
			}
		})
	}
}

func TestChangesOverPageLimitRequireFallback(t *testing.T) {
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") != "1" {
			t.Errorf("unexpected request after learning the page count: %s", r.URL)
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, `{"page":1,"total_pages":501,"results":[{"id":41}]}`)
	})
	batch, err := client.Changes(t.Context(), metadata.Movie, time.Time{})
	if !errors.Is(err, ErrChangeWindow) || len(batch.Changes) != 0 {
		t.Fatalf("expected window error without partial changes: %v, %v", batch, err)
	}
}
