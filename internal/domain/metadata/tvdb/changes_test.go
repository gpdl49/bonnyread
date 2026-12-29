package tvdb

import (
	"errors"
	"io"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/metadata"
)

func TestPaginatedChanges(t *testing.T) {
	client, _ := fixtureClient(t, Credentials{APIKey: "invented-key"}, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v4/login" {
			loginReply(w, "invented-token")
			return
		}
		query := r.URL.Query()
		if r.URL.Path != "/v4/updates" || query.Get("type") != "episodes" || query.Get("since") != "1767225600" {
			t.Error("unexpected change feed request")
		}
		switch query.Get("page") {
		case "0":
			io.WriteString(w, `{"data":[{"recordId":501,"seriesId":101,"timeStamp":1767225600,"methodInt":2}],"links":{"next":"http://other.invalid/v4/updates?page=1&since=0&type=movies"}}`)
		case "1":
			io.WriteString(w, `{"data":[{"recordId":502,"seriesId":101,"timeStamp":1767225601,"methodInt":3,"mergeToId":501,"mergeToType":"episodes"}]}`)
		default:
			t.Error("unexpected change feed page")
			http.NotFound(w, r)
		}
	})
	since := time.Unix(1767225600, 500_000_000)
	client.now = func() time.Time { return since.Add(time.Hour) }
	batch, err := client.Changes(t.Context(), metadata.Episode, since)
	if err != nil || len(batch.Changes) != 2 {
		t.Fatalf("expected both pages of changes: %v", err)
	}
	first, second := batch.Changes[0], batch.Changes[1]
	if first.Ref != ref(metadata.Episode, 501) || first.Series == nil || *first.Series != ref(metadata.Series, 101) || !first.ChangedAt.Equal(since.Truncate(time.Second)) || first.Deleted || first.MergedInto != nil {
		t.Fatal("updated record did not decode")
	}
	if second.Ref != ref(metadata.Episode, 502) || second.MergedInto == nil || *second.MergedInto != first.Ref || !second.Deleted {
		t.Fatal("merged record did not decode")
	}
}

func TestUpdateCursorBoundaries(t *testing.T) {
	now := time.Date(2040, 6, 1, 0, 0, 0, 0, time.UTC)
	cutoff := now.Add(-90 * 24 * time.Hour)
	for _, tc := range []struct {
		name   string
		cursor time.Time
		valid  bool
	}{
		{"missing", time.Time{}, false},
		{"older than 90 days", cutoff.Add(-time.Second), false},
		{"exactly 90 days", cutoff, false},
		{"rounds down to cutoff", cutoff.Add(time.Nanosecond), false},
		{"inside retention", cutoff.Add(time.Second), true},
		{"current second", now, true},
		{"future within same second", now.Add(time.Nanosecond), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, _ := fixtureClient(t, Credentials{APIKey: "invented-key"}, func(w http.ResponseWriter, r *http.Request) {
				if !tc.valid {
					t.Errorf("invalid cursor sent a request to %s", r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if r.URL.Path == "/v4/login" {
					loginReply(w, "invented-token")
					return
				}
				q := r.URL.Query()
				if r.URL.Path != "/v4/updates" || q.Get("page") != "0" || q.Get("type") != "seasons" ||
					q.Get("since") != strconv.FormatInt(tc.cursor.Unix(), 10) {
					t.Errorf("unexpected request: %s", r.URL)
				}
				io.WriteString(w, `{"data":[],"links":{"next":null}}`)
			})
			client.now = func() time.Time { return now }
			batch, err := client.Changes(t.Context(), metadata.Season, tc.cursor)
			if len(batch.Changes) != 0 || (tc.valid && err != nil) || (!tc.valid && !errors.Is(err, ErrChangeWindow)) {
				t.Fatalf("unexpected batch or error: %v, %v", batch, err)
			}
		})
	}
}

func TestUpdatesDiscardPartialBatch(t *testing.T) {
	for _, tc := range []struct {
		name   string
		reply  string
		status int
	}{
		{"repeated page", `{"data":[],"links":{"next":"?page=1"}}`, http.StatusOK},
		{"skipped page", `{"data":[],"links":{"next":"?page=3"}}`, http.StatusOK},
		{"missing data", `{"status":"failure"}`, http.StatusOK},
		{"missing timestamp", `{"data":[{"recordId":102,"methodInt":1}]}`, http.StatusOK},
		{"server rejects cursor", "", http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, _ := fixtureClient(t, Credentials{APIKey: "invented-key"}, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v4/login" {
					loginReply(w, "invented-token")
					return
				}
				q := r.URL.Query()
				if r.URL.Path != "/v4/updates" || q.Get("type") != "series" || q.Get("since") != "1767225600" {
					t.Errorf("unexpected request: %s", r.URL)
				}
				switch q.Get("page") {
				case "0":
					io.WriteString(w, `{"data":[{"recordId":101,"timeStamp":1767225600,"methodInt":1}],"links":{"next":"?page=1"}}`)
				case "1":
					w.WriteHeader(tc.status)
					io.WriteString(w, tc.reply)
				default:
					t.Errorf("unexpected page: %s", r.URL)
					http.NotFound(w, r)
				}
			})
			since := time.Unix(1767225600, 0)
			client.now = func() time.Time { return since.Add(time.Hour) }
			batch, err := client.Changes(t.Context(), metadata.Series, since)
			if err == nil || len(batch.Changes) != 0 {
				t.Fatalf("expected a failed poll without partial changes: %v, %v", batch, err)
			}
		})
	}
}
