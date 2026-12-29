package tvdb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/metadata"
)

const seriesJSON = `{"status":"success","data":{"id":101,"name":"The Lantern Cartographers","airsTime":"21:45","originalCountry":"gbr","defaultSeasonType":4,"seasons":[{"id":201,"number":0,"type":{"id":4,"type":"official"}}],"aliases":[{"language":"eng","name":"Lantern Maps"}],"translations":{"nameTranslations":[{"language":"fra","name":"Cartes de lanternes"}]}}}`

func fixtureClient(t *testing.T, credentials Credentials, handler http.HandlerFunc) (*Client, *MemoryTokenStore) {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	store := &MemoryTokenStore{}
	client, err := New(Config{
		Origin:      server.URL,
		Credentials: func(context.Context) (Credentials, error) { return credentials, nil },
		Tokens:      store,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.CloseIdleConnections)
	return client, store
}

func loginReply(w http.ResponseWriter, token string) {
	fmt.Fprintf(w, `{"status":"success","data":{"token":%q}}`, token)
}

func TestLoginReuseAndExpiry(t *testing.T) {
	for _, pin := range []bool{false, true} {
		name := "project key"
		credentials := Credentials{APIKey: "invented-key"}
		if pin {
			name = "subscriber PIN"
			credentials.PIN = "invented-pin"
		}
		t.Run(name, func(t *testing.T) {
			var logins atomic.Int32
			client, store := fixtureClient(t, credentials, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v4/login":
					var payload map[string]string
					if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" || r.Header.Get("Authorization") != "" || json.NewDecoder(r.Body).Decode(&payload) != nil {
						t.Error("invalid login request")
					}
					value, present := payload["pin"]
					if payload["apikey"] != credentials.APIKey || present != pin || value != credentials.PIN {
						t.Error("incorrect credentials in login request")
					}
					loginReply(w, fmt.Sprintf("fixture-session-%d", logins.Add(1)))
				case "/v4/series/101/extended":
					if r.Method != http.MethodGet || r.Header.Get("Authorization") != fmt.Sprintf("Bearer fixture-session-%d", logins.Load()) || r.URL.RawQuery != "meta=translations&short=true" {
						t.Error("invalid series request")
					}
					io.WriteString(w, seriesJSON)
				default:
					t.Error("unexpected endpoint")
					http.NotFound(w, r)
				}
			})
			now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			client.now = func() time.Time { return now }
			for i := 0; i < 2; i++ {
				doc, err := client.Fetch(t.Context(), ref(metadata.Series, 101), metadata.FetchOpts{})
				if err != nil {
					t.Fatal(err)
				}
				series, ok := doc.(Series)
				if !ok || series.AirsTime != "21:45" || series.OriginalCountry != "gbr" || len(series.Seasons) != 1 || series.Seasons[0].Type.Type != "official" || len(series.Aliases) != 1 || len(series.Translations.NameTranslations) != 1 {
					t.Fatal("extended series did not decode")
				}
			}
			if logins.Load() != 1 {
				t.Fatal("expected one login for repeated requests")
			}
			_, expiry, ok, err := store.Token(t.Context())
			if err != nil || !ok || expiry.Sub(now) != 25*24*time.Hour {
				t.Fatal("token was not cached with the expected expiry")
			}
			now = expiry
			if _, err := client.SeriesExtended(t.Context(), 101); err != nil || logins.Load() != 2 {
				t.Fatalf("expected a fresh login at expiry: %v", err)
			}
		})
	}
}

func TestRefreshAfterUnauthorized(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusUnauthorized, http.StatusForbidden} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var logins, requests atomic.Int32
			client, store := fixtureClient(t, Credentials{APIKey: "invented-key"}, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v4/login" {
					logins.Add(1)
					loginReply(w, "invented-fresh-token")
					return
				}
				if requests.Add(1) == 1 {
					if r.Header.Get("Authorization") != "Bearer invented-stale-token" {
						t.Error("first request did not use the stored token")
					}
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				if r.Header.Get("Authorization") != "Bearer invented-fresh-token" {
					t.Error("retry did not use the refreshed token")
				}
				w.WriteHeader(status)
				io.WriteString(w, seriesJSON)
			})
			if err := store.SaveToken(t.Context(), "invented-stale-token", time.Now().Add(time.Hour)); err != nil {
				t.Fatal(err)
			}
			_, err := client.SeriesExtended(t.Context(), 101)
			if status == http.StatusOK {
				if err != nil {
					t.Fatal(err)
				}
			} else if auth, ok := errors.AsType[*metadata.AuthError](err); !ok || auth.Credential.Source != SourceID {
				t.Fatalf("expected TVDB auth error, got %v", err)
			}
			if logins.Load() != 1 || requests.Load() != 2 {
				t.Fatal("expected one refresh and one retry")
			}
		})
	}
}

func TestConcurrentLoginAndRefresh(t *testing.T) {
	const callers = 12
	for _, refresh := range []bool{false, true} {
		name := "cold login"
		if refresh {
			name = "refresh same token across concurrent 401s"
		}
		t.Run(name, func(t *testing.T) {
			var logins, requests atomic.Int32
			allStale := make(chan struct{})
			client, store := fixtureClient(t, Credentials{APIKey: "invented-key"}, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v4/login" {
					logins.Add(1)
					loginReply(w, "invented-shared-token")
					return
				}
				if r.Header.Get("Authorization") != "Bearer invented-shared-token" {
					t.Error("request did not use shared token")
				}
				n := requests.Add(1)
				if refresh && n <= callers {
					if n == callers {
						close(allStale)
					}
					select {
					case <-allStale:
						w.WriteHeader(http.StatusUnauthorized)
					case <-r.Context().Done():
						t.Error("concurrent requests did not reach fixture")
					}
					return
				}
				io.WriteString(w, seriesJSON)
			})
			if refresh {
				if err := store.SaveToken(t.Context(), "invented-shared-token", time.Now().Add(time.Hour)); err != nil {
					t.Fatal(err)
				}
			}
			var group sync.WaitGroup
			start := make(chan struct{})
			for range callers {
				group.Go(func() {
					<-start
					if _, err := client.SeriesExtended(t.Context(), 101); err != nil {
						t.Error(err)
					}
				})
			}
			close(start)
			group.Wait()
			if logins.Load() != 1 {
				t.Errorf("got %d logins, want 1", logins.Load())
			}
		})
	}
}

func TestClientErrorMapping(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name       string
		status     int
		retryAfter string
		want       error
		wait       time.Duration
	}{
		{name: "not found", status: 404, want: metadata.ErrNotFound},
		{name: "forbidden", status: 403, want: &metadata.AuthError{}},
		{name: "rate limit", status: 429, retryAfter: "12", want: &metadata.ThrottledError{}, wait: 12 * time.Second},
		{name: "unavailable", status: 503, retryAfter: now.Add(time.Minute).Format(http.TimeFormat), want: &metadata.ThrottledError{}, wait: time.Minute},
		{name: "no retry header", status: 429, want: &metadata.ThrottledError{}},
		{name: "malformed response", status: 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			client, store := fixtureClient(t, Credentials{APIKey: "invented-key"}, func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				w.Header().Set("Retry-After", tc.retryAfter)
				w.WriteHeader(tc.status)
				io.WriteString(w, `{"data":{"id":{"invented-sensitive-value":true}}}`)
			})
			client.now = func() time.Time { return now }
			if err := store.SaveToken(t.Context(), "invented-token", now.Add(time.Hour)); err != nil {
				t.Fatal(err)
			}
			_, err := client.SeriesExtended(t.Context(), 101)
			if err == nil || strings.Contains(err.Error(), "invented-sensitive-value") {
				t.Fatal("expected a sanitized error")
			}
			switch tc.want.(type) {
			case *metadata.AuthError:
				if _, ok := errors.AsType[*metadata.AuthError](err); !ok {
					t.Fatalf("expected auth error, got %v", err)
				}
			case *metadata.ThrottledError:
				if throttled, ok := errors.AsType[*metadata.ThrottledError](err); !ok || throttled.RetryAfter != tc.wait {
					t.Fatalf("expected throttled error with delay %s, got %v", tc.wait, err)
				}
			case nil:
				if err.Error() != "invalid TVDB response JSON" {
					t.Fatalf("expected JSON error, got %v", err)
				}
			default:
				if !errors.Is(err, tc.want) {
					t.Fatalf("expected %v, got %v", tc.want, err)
				}
			}
			if requests.Load() != 1 {
				t.Fatal("HTTP response was unexpectedly retried")
			}
		})
	}
}
