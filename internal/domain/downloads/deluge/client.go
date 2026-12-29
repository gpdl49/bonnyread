// Package deluge implements a subset of Deluge Web 2.1.1 for an already
// connected Web UI. The wire contract comes from the deluge-2.1.1 tag:
// https://github.com/deluge-torrent/deluge/tree/deluge-2.1.1/deluge
// (ui/web/{auth,json_api}.py and core/{core,filtermanager,torrentmanager}.py).
package deluge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"path"
	"regexp"
	"strings"
	"sync/atomic"
	"unicode"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/metainfo"
	"github.com/gpdl49/bonnyread/internal/platform/httpx"
)

var (
	ErrConfig    = errors.New("invalid Deluge endpoint or input")
	ErrAuth      = errors.New("Deluge authentication failed")
	ErrMethod    = errors.New("Deluge method unavailable")
	ErrRPC       = errors.New("Deluge RPC failed")
	ErrResponse  = errors.New("invalid Deluge response")
	ErrDuplicate = errors.New("torrent already present in Deluge")
	ErrUnknown   = errors.New("Deluge add outcome unknown")
)

var hashPattern = regexp.MustCompile("^[a-fA-F0-9]{40}$")

type Client struct {
	endpoint *url.URL
	http     *httpx.Client
	id       atomic.Uint64
}

// New accepts the Web UI base URL, including any reverse proxy mount point.
func New(base string) (*Client, error) {
	u, err := url.Parse(base)
	if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") ||
		strings.ContainsAny(base, "?#\\") || u.RawPath != "" {
		return nil, ErrConfig
	}
	p := strings.TrimSuffix(u.Path, "/")
	if p != "" && path.Clean(p) != p {
		return nil, ErrConfig
	}
	h, err := httpx.New(httpx.Policy{Purpose: "torrent-client", Host: u.Hostname(), Class: httpx.AdminConfigured, DisableRetries: true})
	if err != nil {
		return nil, err
	}
	// A base URL without a path still needs an absolute endpoint path, or
	// the session cookie (Path=/json) would never match it.
	u.Path = p
	if u.Path == "" {
		u.Path = "/"
	}
	return &Client{endpoint: u.JoinPath("json"), http: h}, nil
}

func (c *Client) CloseIdleConnections() { c.http.CloseIdleConnections() }

type Session struct {
	client *Client
	cookie *http.Cookie
}

// Login obtains an independent session. Call Login again after ErrAuth.
func (c *Client) Login(ctx context.Context, password string) (*Session, error) {
	if password == "" {
		return nil, ErrConfig
	}
	var accepted bool
	cookies, err := c.call(ctx, nil, "auth.login", []any{password}, &accepted)
	if err != nil {
		return nil, err
	}
	if !accepted {
		return nil, ErrAuth
	}
	jar, _ := cookiejar.New(nil)
	jar.SetCookies(c.endpoint, cookies)
	for _, cookie := range jar.Cookies(c.endpoint) {
		if cookie.Name == "_session_id" && cookie.Value != "" && cookie.Valid() == nil {
			return &Session{client: c, cookie: cookie}, nil
		}
	}
	return nil, ErrResponse
}

func (c *Client) call(ctx context.Context, cookie *http.Cookie, method string, params []any, result any) ([]*http.Cookie, error) {
	id := c.id.Add(1)
	body, err := json.Marshal(map[string]any{"id": id, "method": method, "params": params})
	if err != nil {
		return nil, ErrConfig
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint.String(), bytes.NewReader(body))
	if err != nil {
		return nil, ErrConfig
	}
	req.Header.Set("Content-Type", "application/json")
	if cookie != nil {
		req.AddCookie(cookie)
	}
	res, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, ErrAuth
	default:
		return nil, ErrRPC
	}
	data, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, err
	}
	var reply struct {
		ID     *uint64
		Error  json.RawMessage
		Result json.RawMessage
	}
	if !unambiguous(data) || json.Unmarshal(data, &reply) != nil || reply.ID == nil || *reply.ID != id || len(reply.Error) == 0 || len(reply.Result) == 0 {
		return nil, ErrResponse
	}
	if string(reply.Error) != "null" {
		var failure struct{ Code *int }
		if string(reply.Result) != "null" || json.Unmarshal(reply.Error, &failure) != nil || failure.Code == nil {
			return nil, ErrResponse
		}
		switch *failure.Code {
		case 1:
			return nil, ErrAuth
		case 2:
			return nil, ErrMethod
		default:
			return nil, ErrRPC
		}
	}
	// A nil destination is reserved for RPCs whose declared result is None.
	if result == nil {
		if string(reply.Result) != "null" {
			return nil, ErrResponse
		}
		return res.Cookies(), nil
	}
	if string(reply.Result) == "null" || json.Unmarshal(reply.Result, result) != nil {
		return nil, ErrResponse
	}
	return res.Cookies(), nil
}

type Torrent struct {
	Name  string
	State string
}

// List requests just the selected v1 info hashes. Missing torrents are omitted.
func (s *Session) List(ctx context.Context, hashes []string) (map[string]Torrent, error) {
	if len(hashes) == 0 || len(hashes) > 256 {
		return nil, ErrConfig
	}
	ids := make([]string, 0, len(hashes))
	selected := make(map[string]bool, len(hashes))
	for _, hash := range hashes {
		if !hashPattern.MatchString(hash) {
			return nil, ErrConfig
		}
		id := strings.ToLower(hash)
		if !selected[id] {
			ids = append(ids, id)
			selected[id] = true
		}
	}
	var rows map[string]Torrent
	_, err := s.client.call(ctx, s.cookie, "core.get_torrents_status", []any{map[string][]string{"id": ids}, []string{"name", "state"}}, &rows)
	if err != nil {
		return nil, err
	}
	for id, row := range rows {
		if !selected[id] || row.State == "" || row.Name == "" {
			return nil, ErrResponse
		}
	}
	return rows, nil
}

// AddPaused submits a trackerless v1 magnet using Deluge's default location.
// Only an observed pre-existing hash is a duplicate. A racing add or lost
// reply may require reconciliation by List before another submission.
func (s *Session) AddPaused(ctx context.Context, hash string) error {
	if !hashPattern.MatchString(hash) {
		return ErrConfig
	}
	id := strings.ToLower(hash)
	_, err := s.add(ctx, id, "core.add_torrent_magnet", []any{"magnet:?xt=urn:btih:" + id, map[string]bool{"add_paused": true}})
	return err
}

// MaxTorrentFileBytes is this adapter's raw metainfo limit before base64 encoding.
const MaxTorrentFileBytes = metainfo.MaxBytes

// AddFilePaused sends the original metainfo bytes unchanged to Deluge, using
// the default download location. With an expected hash, it verifies the
// payload before checking for a duplicate or submitting the verified bytes.
// Without an expected hash, it submits the bounded payload directly and
// checks the shape of the returned v1 ID. An uncertain add is never replayed.
func (s *Session) AddFilePaused(ctx context.Context, payload []byte, expectedHash string) (string, error) {
	return s.addFile(ctx, payload, expectedHash, map[string]bool{"add_paused": true})
}

func (s *Session) addFile(ctx context.Context, payload []byte, expectedHash string, options any) (string, error) {
	if len(payload) == 0 || len(payload) > MaxTorrentFileBytes || (expectedHash != "" && !hashPattern.MatchString(expectedHash)) {
		return "", ErrConfig
	}
	if expectedHash != "" {
		verified, err := metainfo.Read(bytes.NewReader(payload), expectedHash)
		if err != nil {
			return "", errors.Join(ErrConfig, err)
		}
		payload, expectedHash = verified.Bytes, verified.Hash
	}
	// encoding/json encodes []byte as standard padded base64.
	params := []any{"release.torrent", payload, options}
	return s.add(ctx, expectedHash, "core.add_torrent_file", params)
}

func (s *Session) add(ctx context.Context, expected, method string, params []any) (string, error) {
	if expected != "" {
		rows, err := s.List(ctx, []string{expected})
		if err != nil {
			return "", err
		}
		if _, exists := rows[expected]; exists {
			return "", ErrDuplicate
		}
	}
	var added string
	_, err := s.client.call(ctx, s.cookie, method, params, &added)
	if err != nil {
		return "", errors.Join(ErrUnknown, err)
	}
	if !hashPattern.MatchString(added) || (expected != "" && !strings.EqualFold(added, expected)) {
		return "", errors.Join(ErrUnknown, ErrResponse)
	}
	return strings.ToLower(added), nil
}

// unambiguous rejects a JSON document containing an object with two keys that
// encoding/json would treat as the same field. Unmarshal folds key case and
// keeps the last duplicate, so such a reply has no single meaning.
func unambiguous(data []byte) bool {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var walk func() bool
	walk = func() bool {
		tok, err := dec.Token()
		if err != nil {
			return false
		}
		switch tok {
		case json.Delim('{'):
			keys := map[string]bool{}
			for dec.More() {
				k, err := dec.Token()
				key, ok := k.(string)
				if err != nil || !ok || keys[fold(key)] {
					return false
				}
				keys[fold(key)] = true
				if !walk() {
					return false
				}
			}
		case json.Delim('['):
			for dec.More() {
				if !walk() {
					return false
				}
			}
		default:
			return true
		}
		_, err = dec.Token()
		return err == nil
	}
	return walk()
}

// fold maps each rune to the smallest member of its simple case-folding orbit,
// so keys equal under strings.EqualFold share one representation.
func fold(s string) string {
	return strings.Map(func(r rune) rune {
		lowest := r
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			lowest = min(lowest, f)
		}
		return lowest
	}, s)
}
