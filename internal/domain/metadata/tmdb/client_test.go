package tmdb

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/metadata"
)

const fixtureToken = "invented-test-token"

func testClient(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	client, err := New(Config{
		Origin:            server.URL,
		RequestsPerSecond: 1000,
		Credentials:       func(context.Context) (string, error) { return fixtureToken, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.CloseIdleConnections)
	return client
}

func TestStatusErrors(t *testing.T) {
	now := time.Date(2040, 5, 1, 1, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		name   string
		status int
		header string
		delay  time.Duration
	}{
		{name: "unauthorized", status: http.StatusUnauthorized},
		{name: "not found", status: http.StatusNotFound},
		{name: "rate limited with seconds", status: http.StatusTooManyRequests, header: "15", delay: 15 * time.Second},
		{name: "rate limited without header", status: http.StatusTooManyRequests},
		{name: "unavailable with HTTP date", status: http.StatusServiceUnavailable, header: now.Add(time.Minute).Format(http.TimeFormat), delay: time.Minute},
		{name: "unexpected status", status: http.StatusBadGateway},
	} {
		t.Run(test.name, func(t *testing.T) {
			var calls atomic.Int32
			client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Header.Get("Authorization") != "Bearer "+fixtureToken || r.URL.Query().Has("api_key") {
					t.Error("expected bearer authentication in the request header only")
				}
				w.Header().Set("Retry-After", test.header)
				w.WriteHeader(test.status)
				_, _ = fmt.Fprint(w, "invented sensitive response")
			})
			client.now = func() time.Time { return now }
			_, err := client.Fetch(t.Context(), ref(metadata.Movie, 42), metadata.FetchOpts{})
			switch test.status {
			case http.StatusUnauthorized:
				auth, ok := errors.AsType[*metadata.AuthError](err)
				if !ok || auth.Credential.Source != SourceID {
					t.Fatalf("expected TMDb AuthError, got %v", err)
				}
			case http.StatusNotFound:
				if !errors.Is(err, metadata.ErrNotFound) {
					t.Fatalf("expected ErrNotFound, got %v", err)
				}
			case http.StatusTooManyRequests, http.StatusServiceUnavailable:
				throttled, ok := errors.AsType[*metadata.ThrottledError](err)
				if !ok || throttled.RetryAfter != test.delay {
					t.Fatalf("expected ThrottledError with delay %s, got %v", test.delay, err)
				}
			default:
				if err == nil || err.Error() != "TMDb returned HTTP 502" {
					t.Fatal("expected sanitized HTTP status error")
				}
			}
			if calls.Load() != 1 {
				t.Fatal("expected one request")
			}
		})
	}
}

func TestCredentialFailure(t *testing.T) {
	client := testClient(t, func(http.ResponseWriter, *http.Request) {
		t.Error("credential resolution failure must stop the request")
	})
	client.credentials = func(context.Context) (string, error) {
		return "", errors.New("invented sensitive resolver error")
	}
	_, err := client.Configuration(t.Context())
	auth, ok := errors.AsType[*metadata.AuthError](err)
	if !ok || auth.Credential.Source != SourceID || auth.Error() != "upstream authentication failed" {
		t.Fatal("expected sanitized TMDb auth error")
	}
}

func TestMalformedResponse(t *testing.T) {
	client := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, `{"id":42,"runtime":"invented sensitive response"}`)
	})
	_, err := client.Fetch(t.Context(), ref(metadata.Movie, 42), metadata.FetchOpts{})
	if err == nil || err.Error() != "invalid TMDb response JSON" {
		t.Fatal("expected sanitized decoding error")
	}
}

func TestRedirectIsNotFollowed(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("request reached redirect target")
	}))
	t.Cleanup(target.Close)
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	})
	_, err := client.Configuration(t.Context())
	if err == nil || err.Error() != "TMDb returned HTTP 302" {
		t.Fatal("expected redirect to be returned as a status error")
	}
}

func TestConfigurationCaching(t *testing.T) {
	var calls atomic.Int32
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/3/configuration" {
			t.Error("expected configuration endpoint")
		}
		if calls.Add(1) == 2 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = fmt.Fprint(w, `{"images":{"base_url":"http://images.example.test/",
			"secure_base_url":"https://images.example.test/","poster_sizes":["w200","original"]}}`)
	})
	now := time.Date(2040, 5, 1, 0, 0, 0, 0, time.UTC)
	client.now = func() time.Time { return now }
	client.configTTL = time.Hour

	var group sync.WaitGroup
	for range 8 {
		group.Go(func() {
			config, err := client.Configuration(t.Context())
			if err != nil || config.SecureBaseURL != "https://images.example.test/" ||
				len(config.PosterSizes) != 2 || config.PosterSizes[0] != "w200" {
				t.Error("expected configured secure image base URL and sizes")
				return
			}
			config.PosterSizes[0] = "changed by caller"
		})
	}
	group.Wait()
	if calls.Load() != 1 {
		t.Fatal("concurrent callers should use a single successful fetch")
	}

	now = now.Add(time.Hour)
	if _, err := client.Configuration(t.Context()); err == nil {
		t.Fatal("expected error refreshing expired configuration")
	}
	if _, err := client.Configuration(t.Context()); err != nil || calls.Load() != 3 {
		t.Fatal("expected successful retry after failed refresh")
	}
}

func TestRateLimiterHonorsContext(t *testing.T) {
	limiter := requestLimiter{interval: time.Hour}
	if err := limiter.wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if err := limiter.wait(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected cancellation waiting for a request slot, got %v", err)
	}
}

func TestSourceInfo(t *testing.T) {
	info := (&Client{}).Info()
	if info.Attribution.Notice != "This product uses the TMDB API but is not endorsed or certified by TMDB." ||
		info.Attribution.URL != "https://www.themoviedb.org" || info.Cache.HardMaxAge != 180*24*time.Hour {
		t.Fatal("unexpected TMDb source information")
	}
}

func TestMovieReplacementIsReportedWithoutFollowing(t *testing.T) {
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/3/movie/42" {
			t.Errorf("redirect followed: %q", r.URL.Path)
		}
		w.Header().Set("Location", "/3/movie/43")
		w.WriteHeader(http.StatusMovedPermanently)
	})
	_, err := client.Fetch(t.Context(), ref(metadata.Movie, 42), metadata.FetchOpts{})
	if got, ok := errors.AsType[*metadata.RedirectedError](err); !ok || got.To != ref(metadata.Movie, 43) {
		t.Fatalf("replacement: %v", err)
	}
}
