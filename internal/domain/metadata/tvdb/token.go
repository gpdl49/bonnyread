package tvdb

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/metadata"
)

const tokenLifetime = 25 * 24 * time.Hour

type Credentials struct {
	APIKey string
	PIN    string
}

type CredentialFunc func(ctx context.Context) (Credentials, error)

type TokenStore interface {
	Token(ctx context.Context) (token string, expiresAt time.Time, ok bool, err error)
	SaveToken(ctx context.Context, token string, expiresAt time.Time) error
}

// MemoryTokenStore is a concurrency-safe TokenStore for short-lived clients and tests.
// Its zero value is ready for use.
type MemoryTokenStore struct {
	mu        sync.Mutex
	token     string
	expiresAt time.Time
}

func (s *MemoryTokenStore) Token(_ context.Context) (string, time.Time, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.token, s.expiresAt, s.token != "", nil
}

func (s *MemoryTokenStore) SaveToken(_ context.Context, token string, expiresAt time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.token, s.expiresAt = token, expiresAt
	return nil
}

type session struct {
	token      string
	generation uint64
}

type loginFlight struct {
	done    chan struct{}
	session session
	err     error
	// private flights (Validate) do not hand their result to waiters, which
	// re-read the token store instead.
	private bool
}

// ErrUnreachable wraps a login that did not produce a verdict on the
// credentials: a transport failure, a throttled or failing upstream, or a
// malformed reply. An *metadata.AuthError is a verdict, not this.
var ErrUnreachable = errors.New("TVDB is unreachable")

type unreachableError struct{ cause error }

func (e *unreachableError) Error() string   { return "TVDB is unreachable: " + e.cause.Error() }
func (e *unreachableError) Unwrap() []error { return []error{ErrUnreachable, e.cause} }

func (c *Client) token(ctx context.Context, rejected session) (session, error) {
	for {
		c.mu.Lock()
		if flight := c.login; flight != nil {
			c.mu.Unlock()
			select {
			case <-ctx.Done():
				return session{}, ctx.Err()
			case <-flight.done:
			}
			if flight.private {
				continue
			}
			return flight.session, flight.err
		}
		cached, expiry, ok, err := c.tokens.Token(ctx)
		if err != nil {
			c.mu.Unlock()
			return session{}, credentialFailure(ctx, "could not read TVDB token")
		}
		// The store returns its stored expiry as is: zero (unknown) or past
		// means the token is not used and the client logs in again.
		current := session{token: cached, generation: c.generation}
		if ok && cached != "" && c.now().Before(expiry) && current != rejected {
			c.mu.Unlock()
			return current, nil
		}
		return c.runLogin(ctx, nil)
	}
}

// Validate forces a fresh login with credentials, bypassing any cached
// token, and reports the verdict: nil when TheTVDB accepted them, an
// *metadata.AuthError when it rejected them, or an error matching
// ErrUnreachable when there was no verdict. When credentials are still the
// active ones, the new token replaces the cached token, so requests holding
// the previous token move to the new one on their next 401.
func (c *Client) Validate(ctx context.Context, credentials Credentials) error {
	for {
		c.mu.Lock()
		flight := c.login
		if flight == nil {
			_, err := c.runLogin(ctx, &credentials)
			return err
		}
		c.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-flight.done:
		}
	}
}

// runLogin starts a login flight. c.mu must be held; runLogin releases it.
func (c *Client) runLogin(ctx context.Context, explicit *Credentials) (session, error) {
	flight := &loginFlight{done: make(chan struct{}), private: explicit != nil}
	c.login = flight
	c.mu.Unlock()

	token, err := c.authenticate(ctx, explicit)

	c.mu.Lock()
	defer c.mu.Unlock()
	if err == nil {
		// A refresh can return the same bearer string, so distinguish logins
		// by generation when concurrent requests report a stale 401.
		c.generation++
		flight.session = session{token: token, generation: c.generation}
	}
	flight.err = err
	c.login = nil
	close(flight.done)
	return flight.session, flight.err
}

// authenticate logs in and caches the token. The credentials can change
// while the login is in flight (an Admin replaces the key or PIN, which
// drops cached tokens); a token issued for the previous credentials is then
// neither saved nor used, and the login is repeated once with the new ones.
func (c *Client) authenticate(ctx context.Context, explicit *Credentials) (string, error) {
	for attempt := 0; ; attempt++ {
		credentials := Credentials{}
		if explicit != nil {
			credentials = *explicit
		} else {
			var err error
			if credentials, err = c.loadCredentials(ctx); err != nil {
				return "", err
			}
		}
		token, err := c.loginRequest(ctx, credentials, explicit == nil)
		if err != nil {
			return "", err
		}
		current, err := c.loadCredentials(ctx)
		if err != nil && explicit == nil {
			return "", err
		}
		if err != nil || current != credentials {
			if explicit != nil {
				// The verdict stands for the credentials tested, but the
				// token belongs to credentials no longer in use.
				return token, nil
			}
			if attempt == 0 {
				continue
			}
			return "", errors.New("TVDB credentials changed during login")
		}
		if err := c.tokens.SaveToken(ctx, token, c.now().Add(tokenLifetime)); err != nil {
			return "", credentialFailure(ctx, "could not save TVDB token")
		}
		return token, nil
	}
}

func (c *Client) loadCredentials(ctx context.Context) (Credentials, error) {
	credentials, err := c.credentials(ctx)
	if err != nil {
		return Credentials{}, credentialFailure(ctx, "could not load TVDB credentials")
	}
	return credentials, nil
}

func (c *Client) loginRequest(ctx context.Context, credentials Credentials, active bool) (string, error) {
	if credentials.APIKey == "" {
		return "", authError()
	}
	body, err := json.Marshal(struct {
		APIKey string `json:"apikey"`
		PIN    string `json:"pin,omitempty"`
	}{APIKey: credentials.APIKey, PIN: credentials.PIN})
	if err != nil {
		return "", errors.New("could not encode TVDB credentials")
	}
	var result response[struct {
		Token string `json:"token"`
	}]
	if status, err := c.request(ctx, http.MethodPost, "/login", nil, body, "", &result); err != nil {
		if active && c.rejected != nil && (status == http.StatusUnauthorized || status == http.StatusForbidden) {
			c.rejected(ctx, credentials)
		}
		if _, ok := errors.AsType[*metadata.AuthError](err); ok || ctx.Err() != nil {
			return "", err
		}
		return "", &unreachableError{cause: err}
	}
	if result.Data == nil || result.Data.Token == "" {
		return "", &unreachableError{cause: errors.New("TVDB login returned no token")}
	}
	return result.Data.Token, nil
}

func credentialFailure(ctx context.Context, message string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return errors.New(message)
}
