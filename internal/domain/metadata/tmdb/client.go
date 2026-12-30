// Package tmdb implements the native TMDb v3 metadata source.
package tmdb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/metadata"
	"github.com/gpdl49/bonnyread/internal/platform/httpx"
)

const (
	SourceID         metadata.SourceID = "tmdb"
	defaultOrigin                      = "https://api.themoviedb.org"
	defaultRate                        = 20
	defaultConfigTTL                   = 24 * time.Hour
	hardMaxAge                         = 180 * 24 * time.Hour
)

// CredentialFunc returns a TMDb v4 API Read Access Token.
type CredentialFunc func(ctx context.Context) (string, error)

type Config struct {
	ResolveProxy httpx.ProxyResolver
	// Origin is an optional HTTP(S) origin override, without the /3 prefix.
	Origin      string
	Credentials CredentialFunc
	// RequestsPerSecond defaults to 20. Share one Client across the node.
	RequestsPerSecond int
	// ConfigurationTTL defaults to 24 hours and is capped at the hard max age.
	ConfigurationTTL time.Duration
	// Now supplies the clock for change windows and cached configuration.
	Now func() time.Time
	// Rejected observes an upstream rejection of the credential used by a normal request.
	Rejected func(context.Context, string)
	// Gate, when set, holds requests while TMDb cools down and records the
	// cooldowns its responses ask for (MET-083).
	Gate metadata.Gate
}

type Client struct {
	origin      string
	http        *httpx.EgressClient
	credentials CredentialFunc
	rejected    func(context.Context, string)
	gate        metadata.Gate
	now         func() time.Time

	configTTL  time.Duration
	configGate chan struct{}
	config     ImageConfiguration
	expiresAt  time.Time
}

func New(config Config) (*Client, error) {
	if config.Credentials == nil {
		return nil, errors.New("TMDb requires a credential provider")
	}
	origin, class := config.Origin, httpx.AdminConfigured
	if origin == "" {
		origin, class = defaultOrigin, httpx.Untrusted
	}
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil ||
		(u.Path != "" && u.Path != "/") || u.RawPath != "" || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("TMDb requires an HTTP(S) origin")
	}
	rate := config.RequestsPerSecond
	if rate == 0 {
		rate = defaultRate
	}
	if rate < 0 || rate > int(time.Second) || config.ConfigurationTTL < 0 {
		return nil, errors.New("invalid TMDb rate or configuration TTL")
	}
	ttl := config.ConfigurationTTL
	if ttl == 0 {
		ttl = defaultConfigTTL
	}
	limiter := &requestLimiter{interval: time.Second / time.Duration(rate)}
	client, err := httpx.NewWithEgress(httpx.Policy{
		Purpose:        "tmdb",
		Host:           u.Hostname(),
		Class:          class,
		DisableRetries: true,
		BeforeRequest:  limiter.wait,
	}, config.ResolveProxy)
	if err != nil {
		return nil, err
	}
	if config.Now == nil {
		config.Now = time.Now
	}
	return &Client{
		origin:      u.Scheme + "://" + u.Host,
		http:        client,
		credentials: config.Credentials,
		rejected:    config.Rejected,
		gate:        config.Gate,
		now:         config.Now,
		configTTL:   min(ttl, hardMaxAge),
		configGate:  make(chan struct{}, 1),
	}, nil
}

func (c *Client) CloseIdleConnections() { c.http.CloseIdleConnections() }

func (*Client) ID() metadata.SourceID { return SourceID }

func (*Client) Info() metadata.SourceInfo {
	return metadata.SourceInfo{
		// TMDb requires its logo and this exact notice in an About or
		// credits section (MET-094).
		Attribution: metadata.Attribution{
			Name:      "TMDB",
			URL:       "https://www.themoviedb.org",
			LogoAsset: "tmdb",
			Notice:    "This product uses the TMDB API but is not endorsed or certified by TMDB.",
			Placement: []metadata.Placement{metadata.PlacementAbout, metadata.PlacementProvenance},
		},
		Cache: metadata.CachePolicy{HardMaxAge: hardMaxAge},
	}
}

var (
	_ metadata.Source     = (*Client)(nil)
	_ metadata.Searcher   = (*Client)(nil)
	_ metadata.Fetcher    = (*Client)(nil)
	_ metadata.ChangeFeed = (*Client)(nil)
)

func (c *Client) get(ctx context.Context, path string, query url.Values, validators metadata.Validators, dst any) (metadata.FetchResult, error) {
	token, err := c.credentials(ctx)
	if err != nil || token == "" {
		if err := ctx.Err(); err != nil {
			return metadata.FetchResult{}, err
		}
		return metadata.FetchResult{}, &metadata.AuthError{Credential: metadata.CredentialRef{Source: SourceID}}
	}
	return c.send(ctx, token, path, query, validators, dst)
}

// send performs one authenticated GET with the given token.
func (c *Client) send(ctx context.Context, token, path string, query url.Values, validators metadata.Validators, dst any) (metadata.FetchResult, error) {
	if c.gate != nil {
		if err := c.gate.Admit(ctx); err != nil {
			return metadata.FetchResult{}, err
		}
	}
	target := c.origin + "/3" + path
	if len(query) != 0 {
		target += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return metadata.FetchResult{}, errors.New("could not construct TMDb request")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	if validators.ETag != "" {
		req.Header.Set("If-None-Match", validators.ETag)
	}
	if validators.LastModified != "" {
		req.Header.Set("If-Modified-Since", validators.LastModified)
	}
	res, err := c.http.Do(req)
	if err != nil {
		return metadata.FetchResult{}, err
	}
	defer res.Body.Close()
	throttle(ctx, c.gate, res, c.now())

	result := metadata.FetchResult{Validators: metadata.Validators{
		ETag:         res.Header.Get("ETag"),
		LastModified: res.Header.Get("Last-Modified"),
	}}
	if res.StatusCode == http.StatusNotModified && validators != (metadata.Validators{}) {
		result.NotModified = true
		if result.ETag == "" {
			result.ETag = validators.ETag
		}
		if result.LastModified == "" {
			result.LastModified = validators.LastModified
		}
		return result, nil
	}
	if res.StatusCode == http.StatusMovedPermanently || res.StatusCode == http.StatusPermanentRedirect {
		if replacement := replacementRef(req, res, path); replacement.ID != "" {
			return metadata.FetchResult{}, &metadata.RedirectedError{To: replacement}
		}
	}
	if res.StatusCode != http.StatusOK {
		err := c.statusError(res.StatusCode, res.Header.Get("Retry-After"))
		if _, ok := errors.AsType[*metadata.AuthError](err); ok && path != "/authentication" && c.rejected != nil {
			c.rejected(ctx, token)
		}
		return metadata.FetchResult{}, err
	}
	data, err := io.ReadAll(res.Body)
	if err != nil {
		return metadata.FetchResult{}, err
	}
	// JSON errors can include upstream values.
	if err := json.Unmarshal(data, dst); err != nil {
		return metadata.FetchResult{}, errors.New("invalid TMDb response JSON")
	}
	return result, nil
}

// replacementRef accepts only canonical IDs on the original API origin.
// A redirect is never followed by the HTTP layer or given our credentials.
func replacementRef(req *http.Request, res *http.Response, path string) metadata.Ref {
	loc, err := res.Location()
	if err != nil || loc.User != nil || loc.Scheme != req.URL.Scheme || loc.Host != req.URL.Host {
		return metadata.Ref{}
	}
	for _, route := range []struct {
		path string
		kind metadata.EntityKind
	}{{"/movie/", metadata.Movie}, {"/tv/", metadata.Series}} {
		if _, ok := strings.CutPrefix(path, route.path); !ok {
			continue
		}
		if value, ok := strings.CutPrefix(loc.Path, "/3"+route.path); ok && loc.Path != req.URL.Path {
			id, err := strconv.ParseInt(value, 10, 64)
			if err == nil && id > 0 && value == strconv.FormatInt(id, 10) {
				return ref(route.kind, id)
			}
		}
	}
	return metadata.Ref{}
}

func (c *Client) statusError(status int, retryAfter string) error {
	switch status {
	case http.StatusNotFound:
		return metadata.ErrNotFound
	case http.StatusUnauthorized, http.StatusForbidden:
		return &metadata.AuthError{Credential: metadata.CredentialRef{Source: SourceID}}
	case http.StatusTooManyRequests, http.StatusServiceUnavailable:
		return &metadata.ThrottledError{RetryAfter: retryDelay(retryAfter, c.now())}
	}
	return fmt.Errorf("TMDb returned HTTP %d", status)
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

type requestLimiter struct {
	mu              sync.Mutex
	interval        time.Duration
	next            time.Time
	nextBackground  time.Time
	interactiveWait int
}

func (l *requestLimiter) wait(ctx context.Context) error {
	interactive := metadata.LaneOf(ctx) == metadata.LaneInteractive
	if interactive {
		l.mu.Lock()
		l.interactiveWait++
		l.mu.Unlock()
		defer func() {
			l.mu.Lock()
			l.interactiveWait--
			l.mu.Unlock()
		}()
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		l.mu.Lock()
		delay := l.admit(time.Now(), interactive)
		l.mu.Unlock()
		if delay <= 0 {
			return nil
		}

		timer := time.NewTimer(delay)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		}
	}
}

// admit returns the time before the next attempt, or reserves a slot.
func (l *requestLimiter) admit(now time.Time, interactive bool) time.Duration {
	delay := l.next.Sub(now)
	if !interactive {
		delay = max(delay, l.nextBackground.Sub(now))
		if l.interactiveWait > 0 {
			delay = max(delay, l.interval)
		}
	}
	if delay > 0 {
		return delay
	}
	l.next = now.Add(l.interval)
	if !interactive {
		// All background lanes share at most three quarters of
		// the configured per-IP request rate.
		l.nextBackground = now.Add(l.interval + (l.interval+2)/3)
	}
	return 0
}

// ProbeTarget is available only when this installation can query TMDb.
func (c *Client) ProbeTarget(ctx context.Context) (httpx.ProbeTarget, bool) {
	key, err := c.credentials(ctx)
	if err != nil || key == "" {
		return httpx.ProbeTarget{}, false
	}
	return c.http.ProbeTarget(ctx, c.origin)
}
