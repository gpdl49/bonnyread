// Package tvdb implements the native TheTVDB v4 metadata source.
package tvdb

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/metadata"
	"github.com/gpdl49/bonnyread/internal/platform/httpx"
)

const (
	SourceID      metadata.SourceID = "tvdb"
	defaultOrigin                   = "https://api4.thetvdb.com"
)

type Config struct {
	ResolveProxy httpx.ProxyResolver
	// Origin defaults to TheTVDB's production origin.
	Origin      string
	Credentials CredentialFunc
	// Tokens must be scoped to the active credentials. When replacing the
	// credentials, the caller should bind a new client to their token store.
	Tokens TokenStore
	// Gate, when set, holds requests while TheTVDB cools down and records
	// the cooldowns its responses ask for (MET-083).
	Gate metadata.Gate
	// Rejected observes an upstream rejection of the active login credential.
	Rejected func(context.Context, Credentials)
}

type Client struct {
	origin      string
	http        *httpx.EgressClient
	credentials CredentialFunc
	rejected    func(context.Context, Credentials)
	tokens      TokenStore
	gate        metadata.Gate
	now         func() time.Time

	mu         sync.Mutex
	login      *loginFlight
	generation uint64
}

func New(config Config) (*Client, error) {
	if config.Credentials == nil || config.Tokens == nil {
		return nil, errors.New("TVDB requires a credential provider and token store")
	}
	// TheTVDB is a fixed public host, so the production client refuses private
	// addresses. Only an explicit origin (tests, a local mirror) may be private.
	origin, class := config.Origin, httpx.AdminConfigured
	if origin == "" {
		origin, class = defaultOrigin, httpx.Untrusted
	}
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil ||
		(u.Path != "" && u.Path != "/") || u.RawPath != "" || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("TVDB requires an HTTP(S) origin")
	}
	client, err := httpx.NewWithEgress(httpx.Policy{
		Purpose:        "tvdb",
		Host:           u.Hostname(),
		Class:          class,
		DisableRetries: true,
	}, config.ResolveProxy)
	if err != nil {
		return nil, err
	}
	return &Client{
		origin:      u.Scheme + "://" + u.Host,
		http:        client,
		credentials: config.Credentials,
		rejected:    config.Rejected,
		tokens:      config.Tokens,
		gate:        config.Gate,
		now:         time.Now,
	}, nil
}

func (c *Client) CloseIdleConnections() { c.http.CloseIdleConnections() }

func (*Client) ID() metadata.SourceID { return SourceID }

func (*Client) Info() metadata.SourceInfo {
	// TVDB's terms require a direct link to TheTVDB.com wherever users
	// view its metadata.
	return metadata.SourceInfo{Attribution: metadata.Attribution{
		Name:      "TheTVDB",
		URL:       "https://thetvdb.com",
		Notice:    "Metadata provided by TheTVDB. Please consider adding missing information or subscribing.",
		Placement: []metadata.Placement{metadata.PlacementAbout, metadata.PlacementProvenance},
	}}
}

var (
	_ metadata.Source     = (*Client)(nil)
	_ metadata.Searcher   = (*Client)(nil)
	_ metadata.Fetcher    = (*Client)(nil)
	_ metadata.ChangeFeed = (*Client)(nil)
)

type response[T any] struct {
	Data  *T `json:"data"`
	Links struct {
		Next string `json:"next"`
	} `json:"links"`
}

func get[T any](ctx context.Context, c *Client, path string, query url.Values) (T, string, error) {
	var zero T
	token, err := c.token(ctx, session{})
	if err != nil {
		return zero, "", err
	}
	var result response[T]
	status, err := c.request(ctx, http.MethodGet, path, query, nil, token.token, &result)
	if status == http.StatusUnauthorized {
		token, err = c.token(ctx, token)
		if err != nil {
			return zero, "", err
		}
		_, err = c.request(ctx, http.MethodGet, path, query, nil, token.token, &result)
	}
	if err != nil {
		return zero, "", err
	}
	if result.Data == nil {
		return zero, result.Links.Next, nil
	}
	return *result.Data, result.Links.Next, nil
}

func (c *Client) request(ctx context.Context, method, path string, query url.Values, body []byte, token string, dst any) (int, error) {
	if c.gate != nil {
		if err := c.gate.Admit(ctx); err != nil {
			return 0, err
		}
	}
	target := c.origin + "/v4" + path
	if len(query) != 0 {
		target += "?" + query.Encode()
	}
	var requestBody io.Reader
	if body != nil {
		requestBody = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, requestBody)
	if err != nil {
		return 0, errors.New("could not construct TVDB request")
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := c.http.Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	throttle(ctx, c.gate, res, c.now())

	if res.StatusCode != http.StatusOK {
		return res.StatusCode, c.statusError(res.StatusCode, res.Header.Get("Retry-After"))
	}
	data, err := io.ReadAll(res.Body)
	if err != nil {
		return res.StatusCode, err
	}
	// JSON errors can include upstream values, including login response fields.
	if err := json.Unmarshal(data, dst); err != nil {
		return res.StatusCode, errors.New("invalid TVDB response JSON")
	}
	return res.StatusCode, nil
}

func (c *Client) statusError(status int, retryAfter string) error {
	switch status {
	case http.StatusNotFound:
		return metadata.ErrNotFound
	case http.StatusUnauthorized, http.StatusForbidden:
		return authError()
	case http.StatusTooManyRequests, http.StatusServiceUnavailable:
		return &metadata.ThrottledError{RetryAfter: retryDelay(retryAfter, c.now())}
	}
	return fmt.Errorf("TVDB returned HTTP %d", status)
}

// throttle records the cooldown a 429 or 503, or any Retry-After, asks for
// (MET-083).
func throttle(ctx context.Context, gate metadata.Gate, res *http.Response, now time.Time) {
	if gate == nil {
		return
	}
	wait := retryDelay(res.Header.Get("Retry-After"), now)
	switch {
	case res.StatusCode == http.StatusTooManyRequests:
		gate.Throttled(ctx, wait, "HTTP 429")
	case res.StatusCode == http.StatusServiceUnavailable:
		gate.Throttled(ctx, wait, "HTTP 503")
	case wait > 0:
		gate.Throttled(ctx, wait, "Retry-After")
	}
}

func retryDelay(value string, now time.Time) time.Duration {
	if seconds, err := strconv.ParseUint(value, 10, 64); err == nil && seconds <= uint64(time.Duration(1<<63-1)/time.Second) {
		return time.Duration(seconds) * time.Second
	}
	if date, err := http.ParseTime(value); err == nil {
		return max(0, date.Sub(now))
	}
	return 0
}

func authError() *metadata.AuthError {
	return &metadata.AuthError{Credential: metadata.CredentialRef{Source: SourceID}}
}

// ProbeTarget is available only when this installation can query TVDB.
func (c *Client) ProbeTarget(ctx context.Context) (httpx.ProbeTarget, bool) {
	key, err := c.credentials(ctx)
	if err != nil || key.APIKey == "" {
		return httpx.ProbeTarget{}, false
	}
	return c.http.ProbeTarget(ctx, c.origin)
}
