package v11

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/acquisition"
	"github.com/gpdl49/bonnyread/internal/acquisition/cardigann"
	"github.com/gpdl49/bonnyread/internal/httpx"
	"golang.org/x/net/html/charset"
	"gopkg.in/yaml.v3"
)

const (
	formContentType = "application/x-www-form-urlencoded"
	maxRedirects    = 5
)

type request struct {
	method      string
	url         *url.URL
	body        []byte
	contentType string
	headers     http.Header
}

type response struct {
	status int
	url    *url.URL // of the request
	header http.Header
	body   []byte
}

func (r *response) redirect() bool {
	return r.status >= 300 && r.status < 400 && r.header.Get("Location") != ""
}

// location is the redirect target, or nil.
func (r *response) location() *url.URL {
	u, err := r.url.Parse(r.header.Get("Location"))
	if err != nil {
		return nil
	}
	return u
}

// statusError classifies a response status (ACQ-111).
func (r *response) statusError() error {
	switch {
	case r.status == http.StatusUnauthorized || r.status == http.StatusForbidden:
		return authError()
	case r.status == http.StatusTooManyRequests:
		return &acquisition.RequestError{Class: "rate_limited", RetryAt: retryAt(r.header.Get("Retry-After"))}
	case r.status >= 200 && r.status < 400:
		return nil
	}
	return transientError()
}

func retryAt(value string) time.Time {
	now := time.Now()
	if seconds, err := strconv.Atoi(value); err == nil && seconds > 0 && seconds <= 86400*30 {
		return now.Add(time.Duration(seconds) * time.Second)
	}
	if date, err := http.ParseTime(value); err == nil && date.After(now) {
		return date
	}
	return now.Add(time.Hour)
}

func sameSite(a, b *url.URL) bool {
	return isHTTP(a) && a.Scheme == b.Scheme && strings.EqualFold(a.Host, b.Host)
}

// allowed reports whether u is on the site's origin or on one of the
// definition's links.
func (s *Site) allowed(u *url.URL) bool {
	return u != nil && slices.ContainsFunc(s.origins, func(o *url.URL) bool { return sameSite(u, o) })
}

// send performs one request without following redirects. Cookies and the
// definition's headers go only to the site's own origin.
func (s *Site) send(ctx context.Context, r request, limit int64) (*response, error) {
	if !s.allowed(r.url) {
		return nil, definitionError()
	}
	if s.delay > 0 && !s.last.IsZero() {
		timer := time.NewTimer(time.Until(s.last.Add(s.delay)))
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
	var body io.Reader
	if r.body != nil {
		body = bytes.NewReader(r.body)
	}
	req, err := http.NewRequestWithContext(ctx, r.method, r.url.String(), body)
	if err != nil {
		return nil, definitionError()
	}
	own := sameSite(r.url, s.base)
	if own {
		for name, values := range r.headers {
			req.Header[name] = slices.Clone(values)
		}
	}
	if r.contentType != "" {
		req.Header.Set("Content-Type", r.contentType)
	}
	if own {
		s.addCookies(req)
	}
	resp, err := s.http.Do(req)
	s.last = time.Now()
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var limited *acquisition.RequestError
		if errors.As(err, &limited) {
			return nil, limited
		}
		return nil, transientError()
	}
	defer resp.Body.Close()
	if own {
		s.storeCookies(resp.Cookies())
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	switch {
	case int64(len(data)) > limit || errors.Is(err, httpx.ErrResponseTooLarge):
		return nil, definitionError()
	case err != nil:
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, transientError()
	}
	return &response{status: resp.StatusCode, url: r.url, header: resp.Header, body: data}, nil
}

// follow follows the redirects of resp, the response to r, within the
// allowed origins. A redirect to a magnet URI is returned unfollowed.
func (s *Site) follow(ctx context.Context, r request, resp *response, limit int64) (*response, error) {
	for hop := 0; resp.redirect(); hop++ {
		next := resp.location()
		if next != nil && next.Scheme == "magnet" {
			return resp, nil
		}
		if hop == maxRedirects || !s.allowed(next) {
			return nil, definitionError()
		}
		if resp.status != http.StatusTemporaryRedirect && resp.status != http.StatusPermanentRedirect {
			r.method, r.body, r.contentType = http.MethodGet, nil, ""
		}
		next.Fragment = ""
		r.url = next
		var err error
		if resp, err = s.send(ctx, r, limit); err != nil {
			return nil, err
		}
	}
	return resp, nil
}

// fetch sends a request and follows its redirects.
func (s *Site) fetch(ctx context.Context, r request, limit int64) (*response, error) {
	resp, err := s.send(ctx, r, limit)
	if err != nil {
		return nil, err
	}
	return s.follow(ctx, r, resp, limit)
}

func (s *Site) addCookies(req *http.Request) {
	names := make([]string, 0, len(s.jar))
	for name := range s.jar {
		names = append(names, name)
	}
	slices.Sort(names)
	now := time.Now()
	var parts []string
	if existing := req.Header.Get("Cookie"); existing != "" {
		parts = append(parts, existing)
	}
	for _, name := range names {
		c := s.jar[name]
		if c.Expires.IsZero() || c.Expires.After(now) {
			parts = append(parts, c.Name+"="+c.Value)
		}
	}
	if len(parts) > 0 {
		req.Header.Set("Cookie", strings.Join(parts, "; "))
	}
}

func (s *Site) storeCookies(cookies []*http.Cookie) {
	now := time.Now()
	for _, c := range cookies {
		expires := c.Expires
		if c.MaxAge > 0 {
			expires = now.Add(time.Duration(c.MaxAge) * time.Second)
		}
		if c.MaxAge < 0 || !expires.IsZero() && !expires.After(now) {
			delete(s.jar, c.Name)
			continue
		}
		s.jar[c.Name] = &http.Cookie{Name: c.Name, Value: c.Value, Expires: expires}
	}
}

// Cookies returns the current session cookies for the caller to persist.
func (s *Site) Cookies() []*http.Cookie {
	s.gate <- struct{}{}
	defer s.unlock()
	cookies := make([]*http.Cookie, 0, len(s.jar))
	for _, c := range s.jar {
		clone := *c
		cookies = append(cookies, &clone)
	}
	slices.SortFunc(cookies, func(a, b *http.Cookie) int { return strings.Compare(a.Name, b.Name) })
	return cookies
}

// textCodec converts between UTF-8 and the definition's site encoding.
type textCodec struct{ decode, encode func(string) string }

func newTextCodec(label string) (textCodec, bool) {
	identity := func(s string) string { return s }
	if label == "" {
		return textCodec{identity, identity}, true
	}
	encoding, name := charset.Lookup(label)
	if encoding == nil {
		return textCodec{}, false
	}
	if name == "utf-8" {
		return textCodec{identity, identity}, true
	}
	convert := func(f func(string) (string, error)) func(string) string {
		return func(s string) string {
			out, err := f(s)
			if err != nil {
				return s
			}
			return out
		}
	}
	return textCodec{
		decode: convert(func(s string) (string, error) { return encoding.NewDecoder().String(s) }),
		encode: convert(func(s string) (string, error) { return encoding.NewEncoder().String(s) }),
	}, true
}

type pair struct{ name, value string }

func (s *Site) encodePairs(pairs []pair, separator string) string {
	parts := make([]string, len(pairs))
	for i, p := range pairs {
		parts[i] = url.QueryEscape(s.charset.encode(p.name)) + "=" + url.QueryEscape(s.charset.encode(p.value))
	}
	return strings.Join(parts, separator)
}

func withQuery(u *url.URL, query, separator string) *url.URL {
	out := *u
	if query == "" {
		return &out
	}
	if out.RawQuery != "" {
		query = out.RawQuery + separator + query
	}
	out.RawQuery = query
	return &out
}

// urlDelimiters are the characters of a template value that would change the
// structure of a URL.
var urlDelimiters = strings.NewReplacer("%", "%25", "?", "%3F", "#", "%23", "&", "%26", "/", "%2F",
	`\`, "%5C", "=", "%3D", "+", "%2B", ";", "%3B")

// escapeValues escapes the URL delimiters of the query and setting values.
// Spaces stay, so that a template's re_replace still sees them.
func escapeValues(v cardigann.SearchValues) cardigann.SearchValues {
	escape := func(in map[string]string) map[string]string {
		out := make(map[string]string, len(in))
		for name, value := range in {
			if name != "sitelink" {
				value = urlDelimiters.Replace(value)
			}
			out[name] = value
		}
		return out
	}
	v.Keywords = urlDelimiters.Replace(v.Keywords)
	v.Query, v.Config, v.Result = escape(v.Query), escape(v.Config), escape(v.Result)
	return v
}

// escapeRest percent-encodes what may not appear in a URL: a space becomes +,
// and controls, non-ASCII bytes and unsafe punctuation become %XX.
func escapeRest(s string) string {
	var b strings.Builder
	for i := range len(s) {
		switch c := s[i]; {
		case c == ' ':
			b.WriteByte('+')
		case c <= ' ' || c >= 0x7f || strings.IndexByte("\"<>\\^`{|}", c) >= 0:
			const hex = "0123456789ABCDEF"
			b.Write([]byte{'%', hex[c>>4], hex[c&15]})
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

func unescapeLenient(s string) string {
	out, err := url.QueryUnescape(s)
	if err != nil {
		return s
	}
	return out
}

// renderURL renders a path template with escaped values and resolves it
// against base.
func (s *Site) renderURL(path cardigann.Template, values cardigann.SearchValues, base *url.URL) (*url.URL, error) {
	text, err := path.Render(escapeValues(values))
	if err != nil {
		return nil, definitionError()
	}
	text = escapeRest(s.charset.encode(text))
	// A colon in the first segment would read as a scheme.
	if first, _, _ := strings.Cut(text, "/"); strings.Contains(first, ":") && !strings.Contains(text, "://") {
		text = "./" + text
	}
	u, err := base.Parse(text)
	if err != nil {
		return nil, definitionError()
	}
	u.Fragment = ""
	return u, nil
}

// renderPath compiles and renders a path held in a YAML scalar.
func (s *Site) renderPath(source string, values cardigann.SearchValues, base *url.URL) (*url.URL, error) {
	tmpl, err := cardigann.Compile(source)
	if err != nil {
		return nil, definitionError()
	}
	return s.renderURL(tmpl, values, base)
}

// renderHeaders renders a headers block: names to lists of templates.
func renderHeaders(node *yaml.Node, values cardigann.SearchValues) (http.Header, error) {
	headers := http.Header{}
	if node == nil || node.Kind != yaml.MappingNode {
		return headers, nil
	}
	for i := 0; i < len(node.Content); i += 2 {
		items := []*yaml.Node{node.Content[i+1]}
		if items[0].Kind == yaml.SequenceNode {
			items = items[0].Content
		}
		for _, item := range items {
			value, err := renderText(item.Value, values)
			if err != nil || strings.ContainsAny(value, "\r\n\x00") {
				return nil, definitionError()
			}
			if value != "" {
				headers.Add(node.Content[i].Value, value)
			}
		}
	}
	return headers, nil
}
