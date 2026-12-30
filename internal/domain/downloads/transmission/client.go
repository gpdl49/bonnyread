// Package transmission implements the legacy RPC v17 transport documented in
// https://github.com/transmission/transmission/blob/4.0.6/docs/rpc-spec.md.
package transmission

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
	"sync"

	"github.com/gpdl49/bonnyread/internal/platform/httpx"
)

const (
	RPCVersion    = 17
	sessionHeader = "X-Transmission-Session-Id"
)

// Config accepts the complete RPC URL. An origin by itself uses /transmission/rpc.
// Supply both User and Secret to enable HTTP Basic authentication.
type Config struct {
	URL    string `json:"url"`
	User   string `json:"username,omitempty"`
	Secret string `json:"secret,omitempty"`
}

var (
	ErrConfig   = errors.New("invalid Transmission connection settings or request")
	ErrAuth     = errors.New("Transmission authentication failed")
	ErrVersion  = errors.New("Transmission RPC v17 is required")
	ErrSession  = errors.New("Transmission session negotiation failed")
	ErrRejected = errors.New("Transmission rejected the request")
	ErrResponse = errors.New("invalid Transmission response")
	ErrNotFound = errors.New("Transmission torrent not found")
)

var hashPattern = regexp.MustCompile(`^[a-fA-F0-9]{40}$`)

type Client struct {
	endpoint string
	user     string
	secret   string
	http     *httpx.Client

	mu      sync.Mutex
	session string
}

func New(config Config) (*Client, error) {
	raw := strings.TrimSpace(config.URL)
	target, err := url.Parse(raw)
	if err != nil || target.Hostname() == "" || target.User != nil || target.RawQuery != "" || target.ForceQuery ||
		strings.Contains(raw, "#") || target.RawPath != "" || target.Opaque != "" ||
		(target.Scheme != "http" && target.Scheme != "https") ||
		(target.Path != "" && path.Clean(target.Path) != target.Path) {
		return nil, ErrConfig
	}
	if (config.User == "") != (config.Secret == "") || strings.ContainsAny(config.User, ":\r\n\x00") ||
		strings.ContainsAny(config.Secret, "\r\n\x00") {
		return nil, ErrConfig
	}
	if target.Path == "" || target.Path == "/" {
		target.Path = "/transmission/rpc"
	}
	httpClient, err := httpx.New(httpx.Policy{
		Purpose: "torrent-client", Host: target.Hostname(), Class: httpx.AdminConfigured, DisableRetries: true,
	})
	if err != nil {
		return nil, err
	}
	return &Client{endpoint: target.String(), user: config.User, secret: config.Secret, http: httpClient}, nil
}

func (c *Client) CloseIdleConnections() { c.http.CloseIdleConnections() }

func (c *Client) call(ctx context.Context, method string, args map[string]any, output any) error {
	payload, err := json.Marshal(struct {
		Method string         `json:"method"`
		Args   map[string]any `json:"arguments,omitempty"`
	}{Method: method, Args: args})
	if err != nil {
		return ErrConfig
	}

	c.mu.Lock()
	session := c.session
	c.mu.Unlock()

	res, err := c.post(ctx, payload, session)
	if err != nil {
		return err
	}
	if res.StatusCode == http.StatusConflict {
		headers := res.Header.Values(sessionHeader)
		res.Body.Close()
		if len(headers) != 1 || headers[0] == "" || headers[0] == session || strings.ContainsAny(headers[0], " \t,") {
			return ErrSession
		}
		c.mu.Lock()
		// A concurrent caller may already have refreshed the cached value.
		if c.session == session {
			c.session = headers[0]
		}
		c.mu.Unlock()
		res, err = c.post(ctx, payload, headers[0])
		if err != nil {
			return err
		}
	}
	defer res.Body.Close()

	switch res.StatusCode {
	case http.StatusOK:
	case http.StatusConflict:
		return ErrSession
	case http.StatusUnauthorized, http.StatusForbidden:
		return ErrAuth
	default:
		// An arbitrary HTTP response cannot establish whether an RPC write ran.
		return ErrResponse
	}

	body, err := io.ReadAll(res.Body)
	if err != nil {
		return err
	}
	var reply struct {
		Result string          `json:"result"`
		Args   json.RawMessage `json:"arguments"`
	}
	if json.Unmarshal(body, &reply) != nil || reply.Result == "" {
		return ErrResponse
	}
	if reply.Result != "success" {
		if method == "torrent-add" && reply.Result != "invalid or corrupt torrent file" {
			// Transmission 4.0.6 rpcimpl.cc also returns configuration
			// errors (for example an unusable download directory) here.
			// Only the daemon's invalid-metainfo verdict implicates the release.
			return ErrResponse
		}
		// The server's result can contain credentials, tracker URLs or paths.
		return ErrRejected
	}
	if output != nil && (len(reply.Args) == 0 || reply.Args[0] != '{' || json.Unmarshal(reply.Args, output) != nil) {
		return ErrResponse
	}
	return nil
}

func (c *Client) post(ctx context.Context, payload []byte, session string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, ErrConfig
	}
	req.Header.Set("Content-Type", "application/json")
	if c.user != "" {
		req.SetBasicAuth(c.user, c.secret)
	}
	if session != "" {
		req.Header.Set(sessionHeader, session)
	}
	return c.http.Do(req)
}

type sessionInfo struct {
	RPCVersion int    `json:"rpc-version"`
	Version    string `json:"version"`
}

func (c *Client) Version(ctx context.Context) (string, error) {
	var info sessionInfo
	err := c.call(ctx, "session-get", map[string]any{"fields": []string{"rpc-version", "version"}}, &info)
	if err != nil {
		return "", err
	}
	if info.RPCVersion == 0 || strings.TrimSpace(info.Version) == "" {
		return "", ErrResponse
	}
	if info.RPCVersion != RPCVersion {
		return "", ErrVersion
	}
	return info.Version, nil
}

// Health verifies connectivity, authentication and RPC compatibility.
func (c *Client) Health(ctx context.Context) error {
	_, err := c.Version(ctx)
	return err
}
