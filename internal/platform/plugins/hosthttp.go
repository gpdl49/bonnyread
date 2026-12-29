package plugins

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/plugins/bundle"
)

const (
	defaultResponseBytes = 10 << 20
	maxRedirects         = 5
	// cookieKey holds the configuration's cookie jar in kv. Guests cannot use
	// keys with the reserved prefix.
	reservedKVPrefix = "bonny:"
	cookieKey        = reservedKVPrefix + "cookies"
	maxCookieBytes   = 64 << 10
)

// HTTPDoer sends one request with the plug-in policy. The host builds it with
// [NewHTTPClient]; tests and the indexer tracker client (ACQ) may substitute
// their own. It must not follow redirects: http_do checks each hop against the
// allow-list itself.
type HTTPDoer interface {
	Do(*http.Request) (*http.Response, error)
}

// HTTPOptions configures the httpx client of one plug-in configuration.
type HTTPOptions struct {
	Proxy     *httpx.Proxy
	Metrics   *httpx.Metrics
	UserAgent string
	// BeforeRequest reserves a slot on the configuration's rate key. Nil uses
	// a node-local limiter from the manifest's rate.
	BeforeRequest func(context.Context) error
}

// NewHTTPClient builds the httpx client for http_do: class plugin (SSRF
// guard, private networks only with the grant), TLS always verified, no
// redirects followed by the transport, the manifest's response cap and a
// rate limiter (PLT-118 to PLT-121, PLT-147).
func NewHTTPClient(m bundle.Manifest, opts HTTPOptions) (*httpx.Client, error) {
	caps := bundle.Capabilities{}
	if m.Capabilities != nil {
		caps = *m.Capabilities
	}
	before := opts.BeforeRequest
	if before == nil && m.Rate != nil && m.Rate.RPS > 0 {
		before = newTokenBucket(m.Rate.RPS, float64(max(m.Rate.Burst, 1)), time.Now).wait
	}
	return httpx.New(httpx.Policy{
		Purpose:                  "plugin:" + m.ID,
		UseConfiguredRequestHost: false,
		Host:                     "plugin:" + m.ID,
		Timeout:                  60 * time.Second,
		MaxResponseBytes:         int64(responseCap(caps)),
		DisableRetries:           true,
		UserAgent:                opts.UserAgent,
		Class:                    httpx.Plugin,
		PluginPrivateNetworks:    caps.HTTP != nil && caps.HTTP.PrivateNetworks,
		Proxy:                    opts.Proxy,
		Metrics:                  opts.Metrics,
		BeforeRequest:            before,
	})
}

func responseCap(caps bundle.Capabilities) int {
	if caps.HTTP != nil && caps.HTTP.MaxResponseBytes != 0 {
		return int(caps.HTTP.MaxResponseBytes)
	}
	return defaultResponseBytes
}

type httpRequest struct {
	Method  string              `json:"method"`
	URL     string              `json:"url"`
	Headers map[string][]string `json:"headers"`
	Body    []byte              `json:"body"`
	// Solver routes the request through the configured Cloudflare solver
	// (PLT-147, grant cloudflare).
	Solver bool `json:"solver"`
}

type httpResponse struct {
	Status  int                 `json:"status"`
	URL     string              `json:"url"`
	Headers map[string][]string `json:"headers"`
	Body    []byte              `json:"body"`
}

type pluginHTTP struct {
	env *Env
	jar *pluginJar
}

func newPluginHTTP(env *Env, jar *pluginJar) *pluginHTTP { return &pluginHTTP{env: env, jar: jar} }

// allowed reports whether host matches the approved allow-list. A
// "*.example.org" entry matches subdomains, not the apex.
func allowed(hosts []string, host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if addr, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil {
		host = addr.String()
	}
	for _, entry := range hosts {
		if suffix, ok := strings.CutPrefix(entry, "*."); ok {
			if strings.HasSuffix(host, "."+suffix) {
				return true
			}
		} else if host == entry {
			return true
		}
	}
	return false
}

func callHTTP(ctx context.Context, e *hostEnv, request []byte) (any, error) {
	caps := e.caps()
	if caps.HTTP == nil && len(e.Manifest.Hosts) == 0 {
		return nil, notGranted("http_do", "capability http")
	}
	var req httpRequest
	if err := decode(request, &req); err != nil {
		return nil, err
	}
	if req.Solver {
		if !caps.Cloudflare {
			return nil, notGranted("http_do solver", "capability cloudflare")
		}
		if e.Solver == nil {
			return nil, fmt.Errorf("%w: cloudflare solver", ErrUnavailable)
		}
		// Solvers replay only plain GETs (PLT-123).
		if (req.Method != "" && !strings.EqualFold(req.Method, http.MethodGet)) || len(req.Body) > 0 {
			return nil, errors.New("http_do solver requests must be GET without a body")
		}
		return e.http.do(ctx, req, responseCap(caps), e.Solver)
	}
	if e.HTTP == nil {
		return nil, fmt.Errorf("%w: http", ErrUnavailable)
	}
	return e.http.do(ctx, req, responseCap(caps), e.HTTP)
}

func (p *pluginHTTP) do(ctx context.Context, in httpRequest, limit int, doer HTTPDoer) (*httpResponse, error) {
	method := strings.ToUpper(in.Method)
	if method == "" {
		method = http.MethodGet
	}
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions:
	default:
		return nil, errors.New("unsupported HTTP method")
	}
	target, err := url.Parse(in.URL)
	if err != nil || (target.Scheme != "https" && target.Scheme != "http") || target.Hostname() == "" || target.User != nil {
		return nil, errors.New("http_do requires an absolute http(s) URL without credentials")
	}
	if err := p.jar.load(ctx); err != nil {
		return nil, err
	}
	body := in.Body
	for hop := 0; ; hop++ {
		if !allowed(p.env.Manifest.Hosts, target.Hostname()) {
			return nil, fmt.Errorf("%w: host %q is not in the approved allow-list", ErrNotGranted, target.Hostname())
		}
		var reader io.Reader
		if body != nil {
			reader = bytes.NewReader(body)
		}
		req, err := http.NewRequestWithContext(ctx, method, target.String(), reader)
		if err != nil {
			return nil, errors.New("invalid HTTP request")
		}
		for name, values := range in.Headers {
			switch http.CanonicalHeaderKey(name) {
			case "Host", "Cookie", "Content-Length", "Transfer-Encoding", "Connection", "Proxy-Authorization":
				continue
			}
			for _, value := range values {
				req.Header.Add(name, value)
			}
		}
		for _, cookie := range p.jar.Cookies(target) {
			req.AddCookie(cookie)
		}
		resp, err := doer.Do(req)
		if err != nil {
			return nil, fmt.Errorf("http_do: %w", err)
		}
		p.jar.SetCookies(target, resp.Cookies())
		location := resp.Header.Get("Location")
		if isRedirect(resp.StatusCode) && location != "" && hop < maxRedirects {
			_ = resp.Body.Close()
			next, err := target.Parse(location)
			if err != nil || (next.Scheme != "https" && next.Scheme != "http") || next.User != nil {
				return nil, httpx.ErrRedirect
			}
			if target.Scheme == "https" && next.Scheme == "http" {
				return nil, httpx.ErrRedirect
			}
			if resp.StatusCode == http.StatusSeeOther || ((resp.StatusCode == 301 || resp.StatusCode == 302) && method == http.MethodPost) {
				method, body = http.MethodGet, nil
				delete(in.Headers, "Content-Type")
			}
			if next.Host != target.Host {
				// Credentials set by the guest are for the original host.
				delete(in.Headers, "Authorization")
			}
			target = next
			continue
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, int64(limit)+1))
		_ = resp.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("http_do: %w", err)
		}
		if len(data) > limit {
			return nil, httpx.ErrResponseTooLarge
		}
		if err := p.jar.save(ctx); err != nil {
			return nil, err
		}
		headers := map[string][]string{}
		for name, values := range resp.Header {
			if http.CanonicalHeaderKey(name) == "Set-Cookie" {
				continue
			}
			headers[name] = values
		}
		return &httpResponse{Status: resp.StatusCode, URL: target.String(), Headers: headers, Body: data}, nil
	}
}

func isRedirect(status int) bool {
	switch status {
	case 301, 302, 303, 307, 308:
		return true
	}
	return false
}

// pluginJar is the per-configuration cookie jar, persisted in kv under a
// reserved key so it survives instance replacement and is shared by nodes.
type pluginJar struct {
	kv KVStore

	mu      sync.Mutex
	jar     *cookiejar.Jar
	loaded  bool
	entries map[string][]*http.Cookie // URL string → cookies, for persistence
	dirty   bool
}

func newPluginJar(kv KVStore) *pluginJar {
	jar, _ := cookiejar.New(nil)
	return &pluginJar{kv: kv, jar: jar, entries: map[string][]*http.Cookie{}}
}

type storedCookie struct {
	Name    string    `json:"n"`
	Value   string    `json:"v"`
	Path    string    `json:"p,omitempty"`
	Domain  string    `json:"d,omitempty"`
	Expires time.Time `json:"e,omitzero"`
	Secure  bool      `json:"s,omitempty"`
}

func (j *pluginJar) load(ctx context.Context) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.loaded || j.kv == nil {
		return nil
	}
	data, ok, err := j.kv.Get(ctx, cookieKey)
	if err != nil {
		return fmt.Errorf("load cookie jar: %w", err)
	}
	j.loaded = true
	if !ok {
		return nil
	}
	var stored map[string][]storedCookie
	if json.Unmarshal(data, &stored) != nil {
		return nil // a corrupt jar starts empty
	}
	now := time.Now()
	for raw, cookies := range stored {
		u, err := url.Parse(raw)
		if err != nil {
			continue
		}
		var list []*http.Cookie
		for _, c := range cookies {
			if !c.Expires.IsZero() && c.Expires.Before(now) {
				continue
			}
			list = append(list, &http.Cookie{Name: c.Name, Value: c.Value, Path: c.Path, Domain: c.Domain, Expires: c.Expires, Secure: c.Secure})
		}
		j.jar.SetCookies(u, list)
		j.entries[raw] = list
	}
	return nil
}

func (j *pluginJar) Cookies(u *url.URL) []*http.Cookie {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.jar.Cookies(u)
}

func (j *pluginJar) SetCookies(u *url.URL, cookies []*http.Cookie) {
	if len(cookies) == 0 {
		return
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	j.jar.SetCookies(u, cookies)
	key := (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: "/"}).String()
	byName := map[string]*http.Cookie{}
	for _, c := range j.entries[key] {
		byName[c.Name+"\x00"+c.Path+"\x00"+c.Domain] = c
	}
	for _, c := range cookies {
		byName[c.Name+"\x00"+c.Path+"\x00"+c.Domain] = c
	}
	list := make([]*http.Cookie, 0, len(byName))
	for _, c := range byName {
		if c.MaxAge < 0 {
			continue
		}
		if c.MaxAge > 0 {
			c.Expires = time.Now().Add(time.Duration(c.MaxAge) * time.Second)
		}
		list = append(list, c)
	}
	j.entries[key] = list
	j.dirty = true
}

func (j *pluginJar) save(ctx context.Context) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if !j.dirty || j.kv == nil {
		return nil
	}
	stored := map[string][]storedCookie{}
	for raw, cookies := range j.entries {
		for _, c := range cookies {
			stored[raw] = append(stored[raw], storedCookie{c.Name, c.Value, c.Path, c.Domain, c.Expires, c.Secure})
		}
	}
	data, err := json.Marshal(stored)
	if err != nil {
		return err
	}
	if len(data) > maxCookieBytes {
		return errors.New("cookie jar exceeds 64 KiB")
	}
	// The jar is host state: it is not charged to the guest's kv quota.
	if err := j.kv.Put(ctx, cookieKey, data, time.Time{}, 0); err != nil {
		return fmt.Errorf("save cookie jar: %w", err)
	}
	j.dirty = false
	return nil
}
