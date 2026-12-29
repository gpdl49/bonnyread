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

// fixedExpiryStore returns a stored token with whatever expiry it holds,
// as the catalog-backed store does: zero when unknown, or in the past.
type fixedExpiryStore struct {
	mu      sync.Mutex
	token   string
	expiry  time.Time
	saved   []string
	readErr error
}

func (s *fixedExpiryStore) Token(context.Context) (string, time.Time, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.token, s.expiry, s.token != "", s.readErr
}

func (s *fixedExpiryStore) SaveToken(_ context.Context, token string, expiresAt time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.token, s.expiry = token, expiresAt
	s.saved = append(s.saved, token)
	return nil
}

// drop removes the cached token, as credentials.SetUser does.
func (s *fixedExpiryStore) drop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.token, s.expiry = "", time.Time{}
}

// switchable is a credential provider an Admin can change mid-test.
type switchable struct {
	mu    sync.Mutex
	value Credentials
}

func (s *switchable) get(context.Context) (Credentials, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.value, nil
}

func (s *switchable) set(value Credentials) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.value = value
}

// loginFixture serves /v4/login, issuing "invented-token-for-<apikey>-<n>",
// and /v4/series/101/extended, which accepts only the newest token issued.
type loginFixture struct {
	t        *testing.T
	mu       sync.Mutex
	logins   []Credentials
	issued   string
	used     []string
	onLogin  func(n int)
	loginErr int
}

func (f *loginFixture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/v4/login":
		var payload struct {
			APIKey string `json:"apikey"`
			PIN    string `json:"pin"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			f.t.Error("invalid login body")
		}
		f.mu.Lock()
		f.logins = append(f.logins, Credentials{APIKey: payload.APIKey, PIN: payload.PIN})
		n := len(f.logins)
		status := f.loginErr
		hook := f.onLogin
		f.mu.Unlock()
		if hook != nil {
			hook(n)
		}
		if status != 0 {
			w.WriteHeader(status)
			return
		}
		token := fmt.Sprintf("invented-token-for-%s-%d", payload.APIKey, n)
		f.mu.Lock()
		f.issued = token
		f.mu.Unlock()
		loginReply(w, token)
	case "/v4/series/101/extended":
		bearer := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		f.mu.Lock()
		f.used = append(f.used, bearer)
		valid := bearer == f.issued
		f.mu.Unlock()
		if !valid {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		io.WriteString(w, seriesJSON)
	default:
		http.NotFound(w, r)
	}
}

func (f *loginFixture) snapshot() ([]Credentials, []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Credentials(nil), f.logins...), append([]string(nil), f.used...)
}

func newClient(t *testing.T, handler http.Handler, credentials CredentialFunc, tokens TokenStore) *Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	client, err := New(Config{Origin: server.URL, Credentials: credentials, Tokens: tokens})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.CloseIdleConnections)
	return client
}

// The catalog-backed store returns the stored expiry unfiltered; a zero or
// past expiry must make the client log in again rather than use the token.
func TestStoredExpiryContract(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name   string
		expiry time.Time
		login  bool
	}{
		{name: "zero expiry", expiry: time.Time{}, login: true},
		{name: "past expiry", expiry: now.Add(-time.Minute), login: true},
		{name: "expiry now", expiry: now, login: true},
		{name: "future expiry", expiry: now.Add(time.Minute), login: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := &loginFixture{t: t, issued: "invented-stored-token"}
			store := &fixedExpiryStore{token: "invented-stored-token", expiry: tc.expiry}
			credentials := &switchable{value: Credentials{APIKey: "invented-key"}}
			client := newClient(t, fixture, credentials.get, store)
			client.now = func() time.Time { return now }
			if _, err := client.SeriesExtended(t.Context(), 101); err != nil {
				t.Fatal(err)
			}
			logins, used := fixture.snapshot()
			if got := len(logins) == 1; got != tc.login {
				t.Fatalf("login = %t, want %t", got, tc.login)
			}
			want := "invented-stored-token"
			if tc.login {
				want = "invented-token-for-invented-key-1"
				if store.token != want || !store.expiry.Equal(now.Add(tokenLifetime)) {
					t.Fatal("fresh token was not saved with its lifetime")
				}
			}
			if len(used) != 1 || used[0] != want {
				t.Fatalf("request used %q, want %q", used, want)
			}
		})
	}
}

// Changing the key or PIN drops the stored token. The client keeps no token
// in memory, so its next request logs in with the new credentials and never
// sends the old bearer again.
func TestCredentialChangeDropsToken(t *testing.T) {
	fixture := &loginFixture{t: t}
	store := &fixedExpiryStore{}
	credentials := &switchable{value: Credentials{APIKey: "invented-key-a"}}
	client := newClient(t, fixture, credentials.get, store)
	if _, err := client.SeriesExtended(t.Context(), 101); err != nil {
		t.Fatal(err)
	}
	credentials.set(Credentials{APIKey: "invented-key-a", PIN: "invented-pin"})
	store.drop()
	if _, err := client.SeriesExtended(t.Context(), 101); err != nil {
		t.Fatal(err)
	}
	logins, used := fixture.snapshot()
	if len(logins) != 2 || logins[1] != (Credentials{APIKey: "invented-key-a", PIN: "invented-pin"}) {
		t.Fatalf("logins = %d, want a second login with the PIN", len(logins))
	}
	if len(used) != 2 || used[1] != "invented-token-for-invented-key-a-2" {
		t.Fatal("request after the change did not use the new token")
	}
}

// A login that completes after the credentials changed returns a token for
// the old credentials. It is neither saved nor used; the client logs in
// again with the new credentials.
func TestCredentialChangeDuringLogin(t *testing.T) {
	credentials := &switchable{value: Credentials{APIKey: "invented-old"}}
	fixture := &loginFixture{t: t}
	store := &fixedExpiryStore{}
	fixture.onLogin = func(n int) {
		if n == 1 {
			credentials.set(Credentials{APIKey: "invented-new"})
			store.drop()
		}
	}
	client := newClient(t, fixture, credentials.get, store)
	if _, err := client.SeriesExtended(t.Context(), 101); err != nil {
		t.Fatal(err)
	}
	logins, used := fixture.snapshot()
	if len(logins) != 2 || logins[0].APIKey != "invented-old" || logins[1].APIKey != "invented-new" {
		t.Fatalf("logins = %+v", len(logins))
	}
	if len(store.saved) != 1 || store.saved[0] != "invented-token-for-invented-new-2" {
		t.Fatal("token for the old credentials was saved")
	}
	if len(used) != 1 || used[0] != "invented-token-for-invented-new-2" {
		t.Fatal("request used a token for the old credentials")
	}
}

func TestValidate(t *testing.T) {
	t.Run("accepted", func(t *testing.T) {
		fixture := &loginFixture{t: t}
		store := &fixedExpiryStore{}
		active := Credentials{APIKey: "invented-key", PIN: "invented-pin"}
		credentials := &switchable{value: active}
		client := newClient(t, fixture, credentials.get, store)
		// A valid cached token does not stop Validate from logging in.
		if _, err := client.SeriesExtended(t.Context(), 101); err != nil {
			t.Fatal(err)
		}
		if err := client.Validate(t.Context(), active); err != nil {
			t.Fatal(err)
		}
		if _, err := client.SeriesExtended(t.Context(), 101); err != nil {
			t.Fatal(err)
		}
		logins, used := fixture.snapshot()
		if len(logins) != 2 || logins[1] != active {
			t.Fatalf("logins = %d, want a forced second login", len(logins))
		}
		if store.token != "invented-token-for-invented-key-2" || used[len(used)-1] != store.token {
			t.Fatal("validated token did not replace the cached one")
		}
	})
	t.Run("credentials no longer active", func(t *testing.T) {
		fixture := &loginFixture{t: t}
		store := &fixedExpiryStore{}
		credentials := &switchable{value: Credentials{APIKey: "invented-current"}}
		client := newClient(t, fixture, credentials.get, store)
		if err := client.Validate(t.Context(), Credentials{APIKey: "invented-other"}); err != nil {
			t.Fatal(err)
		}
		if len(store.saved) != 0 {
			t.Fatal("token for inactive credentials was saved")
		}
	})
	t.Run("no credentials", func(t *testing.T) {
		client := newClient(t, &loginFixture{t: t}, (&switchable{}).get, &fixedExpiryStore{})
		if _, ok := errors.AsType[*metadata.AuthError](client.Validate(t.Context(), Credentials{})); !ok {
			t.Fatal("empty API key is not an auth error")
		}
	})
	for _, tc := range []struct {
		status int
		auth   bool
	}{
		{status: http.StatusUnauthorized, auth: true},
		{status: http.StatusForbidden, auth: true},
		{status: http.StatusTooManyRequests},
		{status: http.StatusServiceUnavailable},
		{status: http.StatusInternalServerError},
	} {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			fixture := &loginFixture{t: t, loginErr: tc.status}
			store := &fixedExpiryStore{token: "invented-kept-token", expiry: time.Now().Add(time.Hour)}
			active := Credentials{APIKey: "invented-key"}
			client := newClient(t, fixture, (&switchable{value: active}).get, store)
			err := client.Validate(t.Context(), active)
			_, auth := errors.AsType[*metadata.AuthError](err)
			if auth != tc.auth || errors.Is(err, ErrUnreachable) == tc.auth {
				t.Fatalf("status %d: auth %t, unreachable %t", tc.status, auth, errors.Is(err, ErrUnreachable))
			}
			if strings.Contains(err.Error(), "invented-key") {
				t.Fatal("error contains the API key")
			}
			if store.token != "invented-kept-token" || len(store.saved) != 0 {
				t.Fatal("failed validation changed the cached token")
			}
		})
	}
	t.Run("malformed reply", func(t *testing.T) {
		client := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			io.WriteString(w, `{"data":{"token":""}}`)
		}), (&switchable{value: Credentials{APIKey: "invented-key"}}).get, &fixedExpiryStore{})
		if err := client.Validate(t.Context(), Credentials{APIKey: "invented-key"}); !errors.Is(err, ErrUnreachable) {
			t.Fatalf("got %v, want unreachable", err)
		}
	})
	t.Run("connection refused", func(t *testing.T) {
		server := httptest.NewServer(http.NotFoundHandler())
		origin := server.URL
		server.Close()
		client, err := New(Config{Origin: origin, Credentials: (&switchable{}).get, Tokens: &fixedExpiryStore{}})
		if err != nil {
			t.Fatal(err)
		}
		if err := client.Validate(t.Context(), Credentials{APIKey: "invented-key"}); !errors.Is(err, ErrUnreachable) {
			t.Fatalf("got %v, want unreachable", err)
		}
	})
}

// Validate waits for a login already in flight and then logs in itself;
// requests waiting on Validate's login read the store afterwards.
func TestValidateDuringLogin(t *testing.T) {
	release := make(chan struct{})
	var first sync.Once
	var logins atomic.Int32
	fixture := &loginFixture{t: t}
	fixture.onLogin = func(int) {
		logins.Add(1)
		first.Do(func() { <-release })
	}
	active := Credentials{APIKey: "invented-key"}
	client := newClient(t, fixture, (&switchable{value: active}).get, &fixedExpiryStore{})
	done := make(chan error, 1)
	go func() {
		_, err := client.SeriesExtended(t.Context(), 101)
		done <- err
	}()
	for logins.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	validated := make(chan error, 1)
	go func() { validated <- client.Validate(t.Context(), active) }()
	time.Sleep(10 * time.Millisecond)
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := <-validated; err != nil {
		t.Fatal(err)
	}
	if logins.Load() != 2 {
		t.Fatalf("logins = %d, want 2", logins.Load())
	}
}
