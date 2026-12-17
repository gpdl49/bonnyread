package tvdb

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"time"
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
}

func (c *Client) token(ctx context.Context, rejected session) (session, error) {
	c.mu.Lock()
	if flight := c.login; flight != nil {
		c.mu.Unlock()
		select {
		case <-ctx.Done():
			return session{}, ctx.Err()
		case <-flight.done:
			return flight.session, flight.err
		}
	}
	cached, expiry, ok, err := c.tokens.Token(ctx)
	if err != nil {
		c.mu.Unlock()
		return session{}, credentialFailure(ctx, "could not read TVDB token")
	}
	current := session{token: cached, generation: c.generation}
	if ok && cached != "" && c.now().Before(expiry) && current != rejected {
		c.mu.Unlock()
		return current, nil
	}

	flight := &loginFlight{done: make(chan struct{})}
	c.login = flight
	c.mu.Unlock()

	token, err := c.authenticate(ctx)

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

func (c *Client) authenticate(ctx context.Context) (string, error) {
	credentials, err := c.credentials(ctx)
	if err != nil {
		return "", credentialFailure(ctx, "could not load TVDB credentials")
	}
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
	if _, err := c.request(ctx, http.MethodPost, "/login", nil, body, "", &result); err != nil {
		return "", err
	}
	if result.Data == nil || result.Data.Token == "" {
		return "", errors.New("TVDB login returned no token")
	}
	token := result.Data.Token
	if err := c.tokens.SaveToken(ctx, token, c.now().Add(tokenLifetime)); err != nil {
		return "", credentialFailure(ctx, "could not save TVDB token")
	}
	return token, nil
}

func credentialFailure(ctx context.Context, message string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return errors.New(message)
}
