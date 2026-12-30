// Package qbittorrent implements the WebAPI v2 subset shared by qBittorrent
// and the Qui client proxy.
package qbittorrent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/gpdl49/bonnyread/internal/platform/httpx"
)

const Category = "bonnyread-movies"

type AuthMode string

const (
	Cookie AuthMode = "cookie"
	Bearer AuthMode = "bearer"
	Qui    AuthMode = "qui"
)

type Config struct {
	URL    string   `json:"url"`
	Mode   AuthMode `json:"mode"`
	User   string   `json:"username,omitempty"`
	Secret string   `json:"secret"`
}

var (
	ErrConfig   = errors.New("invalid qBittorrent connection settings")
	ErrUnknown  = errors.New("qBittorrent write outcome unknown")
	ErrAuth     = errors.New("qBittorrent authentication failed")
	ErrVersion  = errors.New("qBittorrent WebAPI v2 is required")
	ErrRejected = errors.New("qBittorrent rejected the request")
	ErrResponse = errors.New("invalid qBittorrent response")
)

var keyPattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
var versionPattern = regexp.MustCompile(`^2\.[0-9]+(?:\.[0-9]+)?$`)

type Client struct {
	base   *url.URL
	config Config
	http   *httpx.Client
	mu     sync.Mutex
	cookie *http.Cookie
}

func New(config Config) (*Client, error) {
	config.URL = strings.TrimRight(strings.TrimSpace(config.URL), "/")
	base, err := url.Parse(config.URL)
	if err != nil || base.Hostname() == "" || base.User != nil || base.RawQuery != "" || base.ForceQuery ||
		base.Fragment != "" || base.RawPath != "" || (base.Scheme != "http" && base.Scheme != "https") ||
		(base.Path != "" && (path.Clean(base.Path) != base.Path || strings.Contains(base.Path, "/proxy/") || strings.HasSuffix(base.Path, "/proxy"))) {
		return nil, ErrConfig
	}
	if config.Secret == "" || (config.Mode == Cookie && config.User == "") ||
		(config.Mode != Cookie && (config.User != "" || !keyPattern.MatchString(config.Secret))) {
		return nil, ErrConfig
	}
	switch config.Mode {
	case Qui:
		base = base.JoinPath("proxy", config.Secret)
	case Cookie, Bearer:
	default:
		return nil, ErrConfig
	}
	httpClient, err := httpx.New(httpx.Policy{Purpose: "torrent-client", Host: base.Hostname(), Class: httpx.AdminConfigured})
	if err != nil {
		return nil, err
	}
	return &Client{base: base, config: config, http: httpClient}, nil
}

func (c *Client) CloseIdleConnections() { c.http.CloseIdleConnections() }

type reply struct {
	status  int
	data    []byte
	cookies []*http.Cookie
}

func (c *Client) request(ctx context.Context, method, endpoint string, query url.Values, data []byte, contentType string, cookie *http.Cookie) (reply, error) {
	target := c.base.JoinPath("api", "v2", endpoint)
	target.RawQuery = query.Encode()
	var body io.Reader
	if data != nil {
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, target.String(), body)
	if err != nil {
		return reply{}, ErrResponse
	}
	req.Header.Set("Origin", c.base.Scheme+"://"+c.base.Host)
	req.Header.Set("Content-Type", contentType)
	if c.config.Mode == Bearer {
		req.Header.Set("Authorization", "Bearer "+c.config.Secret)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	res, err := c.http.Do(req)
	if err != nil {
		return reply{}, err
	}
	defer res.Body.Close()
	// A proxy or downloader may echo an upstream secret in its error body.
	if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusAccepted {
		return reply{status: res.StatusCode, cookies: res.Cookies()}, nil
	}
	response, err := io.ReadAll(res.Body)
	if err != nil {
		return reply{}, err
	}
	return reply{status: res.StatusCode, data: response, cookies: res.Cookies()}, nil
}

func (c *Client) session(ctx context.Context, stale *http.Cookie) (*http.Cookie, error) {
	if c.config.Mode != Cookie {
		return nil, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cookie != nil && c.cookie != stale {
		return c.cookie, nil
	}
	form := url.Values{"username": {c.config.User}, "password": {c.config.Secret}}
	res, err := c.request(ctx, http.MethodPost, "auth/login", nil, []byte(form.Encode()), "application/x-www-form-urlencoded", nil)
	if err != nil {
		return nil, err
	}
	if res.status == http.StatusNoContent || (res.status == http.StatusOK && strings.TrimSpace(string(res.data)) == "Ok.") {
		for _, cookie := range res.cookies {
			if cookie.Value != "" && (cookie.Name == "SID" || strings.HasPrefix(cookie.Name, "QBT_SID_")) {
				c.cookie = cookie
				return cookie, nil
			}
		}
	}
	return nil, ErrAuth
}

func (c *Client) call(ctx context.Context, method, endpoint string, query url.Values, data []byte, contentType string) ([]byte, error) {
	cookie, err := c.session(ctx, nil)
	if err != nil {
		return nil, err
	}
	res, err := c.request(ctx, method, endpoint, query, data, contentType, cookie)
	if err != nil {
		return nil, err
	}
	if unauthorized(res.status) && !safeAuthReplay(method, endpoint) {
		// A proxy can replace the reply after the daemon applied the write.
		// Invalidate only this request's cookie so a later read can reconcile.
		if cookie != nil {
			c.mu.Lock()
			if c.cookie == cookie {
				c.cookie = nil
			}
			c.mu.Unlock()
		}
		return nil, ErrUnknown
	}
	if cookie != nil && unauthorized(res.status) {
		cookie, err = c.session(ctx, cookie)
		if err != nil {
			return nil, err
		}
		res, err = c.request(ctx, method, endpoint, query, data, contentType, cookie)
		if err != nil {
			return nil, err
		}
	}
	switch {
	case res.status == http.StatusOK || res.status == http.StatusAccepted:
		return res.data, nil
	case unauthorized(res.status):
		return nil, ErrAuth
	case endpoint == "torrents/add" && res.status != http.StatusUnsupportedMediaType:
		// The add API specifies 415 for invalid metainfo. A gateway or a
		// misconfigured API route can return other 4xx responses; neither
		// proves that the release was rejected or that the add did not run.
		return nil, ErrResponse
	case res.status >= 400 && res.status < 500 && res.status != 408 && res.status != 429:
		return nil, ErrRejected
	default:
		return nil, ErrResponse
	}
}

// Replay only reads and writes that set a repeatable state. Add, deletion
// (which can affect a replacement with the same hash), and explicit tracker
// announces have side effects beyond setting that state.
func safeAuthReplay(method, endpoint string) bool {
	if method == http.MethodGet {
		return true
	}
	switch endpoint {
	case "torrents/createCategory", "torrents/stop", "torrents/pause", "torrents/start", "torrents/resume",
		"torrents/addTags", "torrents/removeTags", "torrents/filePrio":
		return true
	default:
		return false
	}
}

func unauthorized(status int) bool {
	return status == http.StatusUnauthorized || status == http.StatusForbidden
}

func (c *Client) Version(ctx context.Context) (string, error) {
	data, err := c.call(ctx, http.MethodGet, "app/webapiVersion", nil, nil, "")
	if err != nil {
		return "", err
	}
	version := strings.TrimSpace(string(data))
	if !versionPattern.MatchString(version) {
		return "", ErrVersion
	}
	return version, nil
}

func (c *Client) EnsureCategory(ctx context.Context, category string) error {
	var categories map[string]json.RawMessage
	data, err := c.call(ctx, http.MethodGet, "torrents/categories", nil, nil, "")
	if err != nil {
		return err
	}
	if json.Unmarshal(data, &categories) != nil || categories == nil {
		return ErrResponse
	}
	if _, exists := categories[category]; exists {
		return nil
	}
	form := url.Values{"category": {category}, "savePath": {""}}
	_, err = c.call(ctx, http.MethodPost, "torrents/createCategory", nil, []byte(form.Encode()), "application/x-www-form-urlencoded")
	return err
}

type AddRequest struct {
	URL      string
	File     []byte
	Category string
	SavePath string
}

func (c *Client) Add(ctx context.Context, input AddRequest) error {
	if (input.URL == "") == (len(input.File) == 0) || input.Category == "" || !path.IsAbs(input.SavePath) {
		return ErrConfig
	}
	if input.URL != "" {
		u, err := url.Parse(input.URL)
		if err != nil || strings.ContainsAny(input.URL, "\r\n") || u.User != nil ||
			(!Magnet(input.URL) && ((u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "")) {
			return ErrConfig
		}
	}
	var buffer bytes.Buffer
	writer := multipart.NewWriter(&buffer)
	for name, value := range map[string]string{
		"category": input.Category, "savepath": input.SavePath, "autoTMM": "false", "contentLayout": "Original",
		"paused": "false", "stopped": "false",
	} {
		if err := writer.WriteField(name, value); err != nil {
			return err
		}
	}
	if input.URL != "" {
		if err := writer.WriteField("urls", input.URL); err != nil {
			return err
		}
	} else {
		file, err := writer.CreateFormFile("torrents", "release.torrent")
		if err != nil {
			return err
		}
		if _, err := file.Write(input.File); err != nil {
			return err
		}
	}
	if err := writer.Close(); err != nil {
		return err
	}
	data, err := c.call(ctx, http.MethodPost, "torrents/add", nil, buffer.Bytes(), writer.FormDataContentType())
	if err != nil {
		return err
	}
	switch strings.TrimSpace(string(data)) {
	case "Ok.":
		return nil
	case "Fails.":
		return ErrRejected
	}
	// Newer versions return a structured result for synchronous adds.
	var response struct {
		SuccessCount int64 `json:"success_count"`
		PendingCount int64 `json:"pending_count"`
	}
	if json.Unmarshal(data, &response) == nil && (response.SuccessCount > 0 || response.PendingCount > 0) {
		return nil
	}
	return ErrResponse
}

func Magnet(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "magnet" && u.Host == "" && u.Opaque == "" && u.Fragment == "" &&
		u.Query().Get("xt") != ""
}

var hashPattern = regexp.MustCompile(`^(?:[a-fA-F0-9]{40}|[a-fA-F0-9]{64})$`)

// Remove deletes one torrent from the client, with its payload data when
// deleteData is set. Removing an absent hash succeeds in qBittorrent.
func (c *Client) Remove(ctx context.Context, hash string, deleteData bool) error {
	if !hashPattern.MatchString(hash) {
		return ErrConfig
	}
	form := url.Values{"hashes": {hash}, "deleteFiles": {strconv.FormatBool(deleteData)}}
	_, err := c.call(ctx, http.MethodPost, "torrents/delete", nil, []byte(form.Encode()), "application/x-www-form-urlencoded")
	return err
}
