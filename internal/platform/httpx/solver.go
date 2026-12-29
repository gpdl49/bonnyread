package httpx

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

var ErrSolve = errors.New("outbound challenge could not be solved")

type Clearance struct {
	Cookie    *http.Cookie
	UserAgent string
	ExpiresAt time.Time
	Revision  string
}

type ClearanceKey struct {
	Origin string
	Egress string
}

// ClearanceStore persists clearance and owns the claim and solver capacity.
type ClearanceStore interface {
	Get(context.Context, ClearanceKey) (Clearance, error)
	Solve(context.Context, ClearanceKey, string, string, int, time.Duration, func(context.Context) (Clearance, error)) (Clearance, error)
}

type SolverConfig struct {
	ID          string
	URL         string
	MaxSessions int
	Timeout     time.Duration
}

func (c SolverConfig) Validate() error {
	u, err := url.Parse(c.URL)
	if err != nil || !validTarget(u) || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		strings.ContainsAny(c.URL, "\r\n\t") {
		return errors.New("invalid outbound solver URL")
	}
	if c.Timeout < time.Second || c.Timeout > 120*time.Second || c.MaxSessions < 1 || c.MaxSessions > 16 {
		return errors.New("invalid outbound solver timeout or session limit")
	}
	return nil
}

type Solver struct {
	config SolverConfig
	http   *Client
	proxy  *Proxy
	egress string
	store  ClearanceStore
}

func NewSolver(config SolverConfig, proxy *Proxy, egress string, store ClearanceStore) (*Solver, error) {
	if err := config.Validate(); err != nil {
		return nil, err
	}
	if store == nil {
		return nil, ErrSolve
	}
	u, _ := url.Parse(config.URL)
	if u.Path == "" || u.Path == "/" {
		config.URL = u.JoinPath("v1").String()
	}
	client, err := New(Policy{Purpose: "solver", Host: u.Hostname(), Class: AdminConfigured,
		Timeout: config.Timeout, MaxResponseBytes: 4 << 20, DisableRetries: true, Proxy: proxy})
	if err != nil {
		return nil, err
	}
	return &Solver{config: config, http: client, proxy: proxy, egress: egress, store: store}, nil
}

func (s *Solver) CloseIdleConnections() { s.http.CloseIdleConnections() }

// Do uses a saved clearance only for the exact origin and egress that obtained
// it, and replays at most once after the caller confirms a challenge. It returns
// the clearance used on the response so callers can scrub reflected cookies.
func (s *Solver) Do(client *Client, req *http.Request, challenge func(*http.Response) bool, beforeReplay func(context.Context) error) (*http.Response, string, error) {
	if req.Method != http.MethodGet || req.Body != nil || !validTarget(req.URL) {
		return nil, "", ErrSolve
	}
	origin := (&url.URL{Scheme: req.URL.Scheme, Host: strings.ToLower(req.URL.Host)}).String()
	key := ClearanceKey{Origin: origin, Egress: s.egress}
	ctx := req.Context()
	current, err := s.store.Get(ctx, key)
	if err != nil {
		return nil, "", ErrSolve
	}
	resp, err := client.Do(withClearance(req, current))
	if err != nil || !challenge(resp) {
		return resp, clearanceValue(current), err
	}
	_ = resp.Body.Close()
	clearance, err := s.store.Solve(ctx, key, current.Revision, s.config.ID, s.config.MaxSessions,
		s.config.Timeout+5*time.Second, func(ctx context.Context) (Clearance, error) {
			// The upstream API key and request data belong only to the indexer.
			return s.solve(ctx, origin)
		})
	if err != nil {
		return nil, "", ErrSolve
	}
	if beforeReplay != nil {
		if err := beforeReplay(ctx); err != nil {
			return nil, "", err
		}
	}
	resp, err = client.Do(withClearance(req, clearance))
	if err == nil && challenge(resp) {
		_ = resp.Body.Close()
		return nil, "", ErrSolve
	}
	return resp, clearanceValue(clearance), err
}

func clearanceValue(c Clearance) string {
	if c.Cookie == nil {
		return ""
	}
	return c.Cookie.Value
}

func withClearance(req *http.Request, c Clearance) *http.Request {
	if c.Cookie == nil {
		return req
	}
	replay := req.Clone(req.Context())
	replay.AddCookie(c.Cookie)
	replay.Header.Set("User-Agent", c.UserAgent)
	return replay
}

type solverProxy struct {
	URL      string `json:"url"`
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"`
}

func (s *Solver) solve(ctx context.Context, origin string) (Clearance, error) {
	input := struct {
		Command    string       `json:"cmd"`
		URL        string       `json:"url"`
		MaxTimeout int64        `json:"maxTimeout"`
		Proxy      *solverProxy `json:"proxy,omitempty"`
	}{Command: "request.get", URL: origin, MaxTimeout: s.config.Timeout.Milliseconds()}
	if s.proxy != nil {
		input.Proxy = &solverProxy{URL: s.proxy.URL, Username: s.proxy.Username, Password: s.proxy.Password}
	}
	payload, err := json.Marshal(input)
	if err != nil {
		return Clearance{}, ErrSolve
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.config.URL, bytes.NewReader(payload))
	if err != nil {
		return Clearance{}, ErrSolve
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.http.Do(req)
	if err != nil {
		return Clearance{}, ErrSolve
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Clearance{}, ErrSolve
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return Clearance{}, ErrSolve
	}
	var result struct {
		Status   string `json:"status"`
		Solution struct {
			URL       string `json:"url"`
			UserAgent string `json:"userAgent"`
			Cookies   []struct {
				Name    string   `json:"name"`
				Value   string   `json:"value"`
				Expires *float64 `json:"expires"`
			} `json:"cookies"`
		} `json:"solution"`
	}
	if json.Unmarshal(data, &result) != nil || result.Status != "ok" || result.Solution.UserAgent == "" ||
		len(result.Solution.UserAgent) > 1024 || strings.ContainsAny(result.Solution.UserAgent, "\r\n\x00") {
		return Clearance{}, ErrSolve
	}
	finalURL, err := url.Parse(result.Solution.URL)
	target, _ := url.Parse(origin)
	if err != nil || !validTarget(finalURL) || !sameOrigin(finalURL, target) {
		return Clearance{}, ErrSolve
	}
	now := time.Now()
	for _, cookie := range result.Solution.Cookies {
		c := &http.Cookie{Name: cookie.Name, Value: cookie.Value}
		if c.Name != "cf_clearance" || c.Value == "" || c.Valid() != nil || len(c.Value) > 4096 {
			continue
		}
		expires := now.Add(30 * 24 * time.Hour)
		if cookie.Expires != nil && *cookie.Expires >= 0 {
			expires = time.Unix(int64(*cookie.Expires), 0)
		}
		if expires.After(now) {
			return Clearance{Cookie: c, UserAgent: result.Solution.UserAgent, ExpiresAt: expires}, nil
		}
	}
	return Clearance{}, ErrSolve
}
