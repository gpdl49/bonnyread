package engine

import (
	"context"
	"encoding/base64"
	"errors"
	"maps"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.yaml.in/yaml/v4"
	"golang.org/x/net/html"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/cardigann"
	"github.com/gpdl49/bonnyread/internal/platform/httpx"
)

const (
	maxResponseBytes = 8 << 20
	maxRedirects     = 5
	// sessionTest is how long a successful login is trusted before
	// login.test runs again (ACQ-119).
	sessionTest = 30 * time.Minute
)

// Doer sends one request without following redirects. In production it is
// the per-indexer tracker client (httpx, egress, rate slot and solver).
type Doer interface {
	Do(*http.Request) (*http.Response, error)
}

// Errors returned by the client. Callers map them to acquisition classes.
var (
	ErrAuthFailed = &acquisition.RequestError{Class: "auth"}
	ErrNeedsUser  = &acquisition.RequestError{Class: "needs_user"}
)

// Client runs one definition against one site with one session.
type Client struct {
	Def    *Definition
	Base   *url.URL
	Config map[string]string // merged settings (Definition.Config)
	HTTP   Doer
	// SearchHTTP sends public extra-origin requests without the site session or solver.
	SearchHTTP Doer
	Now        func() time.Time
	// Sleep waits between requests for the definition's requestDelay.
	Sleep func(context.Context, time.Duration) error

	// LoginGate, when set, wraps every login so callers can make it
	// single-flight across nodes and share the result (ACQ-120). It must
	// either run login or restore a fresher session with SetCookies.
	LoginGate func(ctx context.Context, login func(context.Context) error) error

	mu       sync.Mutex
	jar      *cookiejar.Jar
	loggedAt time.Time

	slotMu   sync.Mutex
	nextSlot time.Time // earliest start of the next request
}

// NewClient prepares a session. Cookie-method definitions start with the
// user's cookie string.
func NewClient(def *Definition, base *url.URL, user map[string]string, doer Doer) (*Client, error) {
	if !isHTTP(base) {
		return nil, definitionError("base-url")
	}
	origins, _ := def.extraSearchOrigins()
	if origins.extra != nil && sameHost(base, origins.extra) {
		return nil, refusedHost("search-origin-as-site", origins.extra)
	}
	jar, _ := cookiejar.New(nil)
	c := &Client{Def: def, Base: base, Config: def.Config(base, user), HTTP: doer, jar: jar, Now: time.Now, Sleep: sleep}
	return c, nil
}

func (c *Client) now() time.Time { return c.Now().UTC() }

func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// waitSlot spaces the start of consecutive requests by the definition's
// requestDelay, across every goroutine that uses this client.
func (c *Client) waitSlot(ctx context.Context) error {
	delay := c.Def.requestDelay
	if delay <= 0 {
		return nil
	}
	c.slotMu.Lock()
	now := c.Now()
	start := now
	if c.nextSlot.After(start) {
		start = c.nextSlot
	}
	c.nextSlot = start.Add(delay)
	c.slotMu.Unlock()
	if wait := start.Sub(now); wait > 0 {
		return c.Sleep(ctx, wait)
	}
	return nil
}

type response struct {
	URL    *url.URL
	Status int
	Header http.Header
	Body   []byte
}

// sameHost reports whether two URLs name the same host and port; default
// ports are equal, so an http to https upgrade stays on the site.
func sameHost(a, b *url.URL) bool {
	port := func(u *url.URL) string {
		if p := u.Port(); p != "" && !(u.Scheme == "http" && p == "80") && !(u.Scheme == "https" && p == "443") {
			return p
		}
		return ""
	}
	return strings.EqualFold(a.Hostname(), b.Hostname()) && port(a) == port(b)
}

// do sends a request to the configured site with its session cookies.
func (c *Client) do(ctx context.Context, method string, target *url.URL, form url.Values, headers map[string]string, follow bool) (*response, error) {
	if !isHTTP(target) || !sameHost(target, c.Base) {
		return nil, c.refuseTarget(target)
	}
	return c.doRequest(ctx, method, target, form, headers, follow, false)
}

func (c *Client) doRequest(ctx context.Context, method string, target *url.URL, form url.Values, headers map[string]string, follow, extra bool) (*response, error) {
	doer := c.HTTP
	if extra {
		doer = c.SearchHTTP
	}
	for hop := 0; ; hop++ {
		var body *strings.Reader
		if form != nil {
			body = strings.NewReader(form.Encode())
		} else {
			body = strings.NewReader("")
		}
		req, err := http.NewRequestWithContext(ctx, method, target.String(), body)
		if err != nil {
			return nil, definitionError("request")
		}
		if form != nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		} else {
			req.Body, req.ContentLength = http.NoBody, 0
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		if !extra {
			for _, cookie := range c.jar.Cookies(target) {
				req.AddCookie(cookie)
			}
		}
		if err := c.waitSlot(ctx); err != nil {
			return nil, err
		}
		resp, err := doer.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if extra && errors.Is(err, httpx.ErrDestination) {
				return nil, refusedHost("search-origin-public", target)
			}
			var requestErr *acquisition.RequestError
			if errors.As(err, &requestErr) {
				return nil, requestErr
			}
			return nil, &acquisition.RequestError{Class: "transient"}
		}
		if acquisition.IsChallenge(resp) {
			resp.Body.Close()
			return nil, &acquisition.RequestError{Class: "transient"}
		}
		// Classify throttling from the headers even if the body cannot be read.
		if resp.StatusCode == http.StatusTooManyRequests {
			resp.Body.Close()
			return nil, &acquisition.RequestError{Class: "rate_limited", RetryAt: retryAt(resp.Header, c.now())}
		}
		if resp.StatusCode >= 500 {
			resp.Body.Close()
			return nil, &acquisition.RequestError{Class: "transient"}
		}
		if !extra {
			c.jar.SetCookies(target, resp.Cookies())
		}
		data, err := readLimited(resp.Body, maxResponseBytes)
		resp.Body.Close()
		if err != nil {
			return nil, err
		}
		if (follow || extra) && resp.StatusCode >= 300 && resp.StatusCode < 400 && resp.Header.Get("Location") != "" {
			next, err := target.Parse(resp.Header.Get("Location"))
			if extra && (err != nil || !sameSearchOrigin(next, target)) {
				return nil, c.refuseTarget(next)
			}
			if extra && hasCredentialInputs(next.Query()) {
				return nil, refusedHost("search-origin-credentials", next)
			}
			if !follow || err != nil || !isHTTP(next) || !sameHost(next, target) || hop >= maxRedirects {
				return &response{URL: target, Status: resp.StatusCode, Header: resp.Header, Body: data}, nil
			}
			if resp.StatusCode != http.StatusTemporaryRedirect && resp.StatusCode != http.StatusPermanentRedirect {
				method, form = http.MethodGet, nil
			}
			target = next
			continue
		}
		return &response{URL: target, Status: resp.StatusCode, Header: resp.Header, Body: data}, nil
	}
}

// retryAt reads Retry-After (seconds or an HTTP date), defaulting to an hour.
func retryAt(header http.Header, now time.Time) time.Time {
	value := header.Get("Retry-After")
	if seconds, err := strconv.Atoi(value); err == nil && seconds > 0 {
		return now.Add(time.Duration(min(seconds, 86400)) * time.Second)
	}
	if date, err := http.ParseTime(value); err == nil && date.After(now) {
		return date.UTC()
	}
	return now.Add(time.Hour)
}

func (c *Client) templateValues() cardigann.SearchValues {
	return cardigann.SearchValues{Config: c.Config, Query: map[string]string{}, Today: c.now()}
}

// EnsureLogin logs in when the definition has a login block and the session
// is new or older than the trust window (ACQ-119).
func (c *Client) EnsureLogin(ctx context.Context) error {
	if c.Def.login == nil {
		return nil
	}
	c.mu.Lock()
	loggedAt := c.loggedAt
	c.mu.Unlock()
	if !loggedAt.IsZero() && c.now().Sub(loggedAt) < sessionTest {
		return nil
	}
	if !loggedAt.IsZero() {
		if ok, err := c.testLogin(ctx); err != nil || ok {
			if ok {
				c.mu.Lock()
				c.loggedAt = c.now()
				c.mu.Unlock()
			}
			return err
		}
	}
	login := func(ctx context.Context) error {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.login(ctx)
	}
	if c.LoginGate != nil {
		return c.LoginGate(ctx, login)
	}
	return login(ctx)
}

// EnsureLoginUngated logs in now without the LoginGate. Callers use it while
// they already hold the gate, for example to fetch a fresh captcha.
func (c *Client) EnsureLoginUngated(ctx context.Context) error {
	if c.Def.login == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.login(ctx)
}

// LoggedAt is when the current session was obtained or last tested.
func (c *Client) LoggedAt() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.loggedAt
}

// invalidate forgets the login so the next request logs in again.
func (c *Client) invalidate() {
	c.mu.Lock()
	c.loggedAt = time.Time{}
	c.mu.Unlock()
}

// Cookies returns the session cookies for the site, for persistence.
func (c *Client) Cookies() []*http.Cookie { return c.jar.Cookies(c.Base) }

// SetCookies restores persisted session cookies and trusts them until the
// next test.
func (c *Client) SetCookies(cookies []*http.Cookie, obtained time.Time) {
	c.jar.SetCookies(c.Base, cookies)
	c.mu.Lock()
	c.loggedAt = obtained
	c.mu.Unlock()
}

func (c *Client) login(ctx context.Context) error {
	login := c.Def.login
	values := c.templateValues()
	headers, err := renderHeaders(field(login, "headers"), values)
	if err != nil {
		return err
	}
	method := loginMethod(login)
	path := stringValue(field(login, "path"))
	renderedPath, err := renderText(path, values)
	if err != nil {
		return definitionError("login-" + templateError(err))
	}
	loginURL, err := c.Base.Parse(renderedPath)
	if err != nil || !isHTTP(loginURL) {
		return definitionError("login-url")
	}
	inputs := map[string]string{}
	if kind := renderInputs(inputs, field(login, "inputs"), values); kind != "" {
		return definitionError("login-" + kind)
	}
	// login.cookies are preset before the login request.
	if preset := field(login, "cookies"); preset != nil && preset.Kind == yaml.SequenceNode {
		for _, cookie := range preset.Content {
			c.jar.SetCookies(c.Base, parseCookieHeader(cookie.Value))
		}
	}
	var resp *response
	switch method {
	case "cookie":
		cookie := strings.TrimSpace(c.Config["cookie"])
		if cookie == "" {
			return ErrNeedsUser
		}
		c.jar.SetCookies(c.Base, parseCookieHeader(cookie))
	case "post":
		resp, err = c.do(ctx, http.MethodPost, loginURL, formValues(inputs), headers, true)
	case "get":
		target := *loginURL
		q := target.Query()
		for k, v := range inputs {
			q.Set(k, v)
		}
		target.RawQuery = q.Encode()
		resp, err = c.do(ctx, http.MethodGet, &target, nil, headers, true)
	case "oneurl":
		target, perr := c.Base.Parse(renderedPath + c.Config["oneurl"])
		if perr != nil || !isHTTP(target) {
			return definitionError("login-url")
		}
		resp, err = c.do(ctx, http.MethodGet, target, nil, headers, true)
	case "form":
		resp, err = c.loginForm(ctx, login, loginURL, inputs, headers, values)
	default:
		return definitionError("login-method")
	}
	if err != nil {
		return err
	}
	if resp != nil {
		if resp.Status == http.StatusUnauthorized || resp.Status == http.StatusForbidden {
			return ErrAuthFailed
		}
		if err := c.checkLoginErrors(resp, values); err != nil {
			return err
		}
	}
	if ok, err := c.testLogin(ctx); err != nil {
		return err
	} else if !ok {
		if method == "cookie" {
			return ErrNeedsUser // the pasted cookie expired (ACQ-122)
		}
		return ErrAuthFailed
	}
	c.loggedAt = c.now()
	return nil
}

func formValues(inputs map[string]string) url.Values {
	form := url.Values{}
	for _, k := range slices.Sorted(maps.Keys(inputs)) {
		form.Set(k, inputs[k])
	}
	return form
}

func parseCookieHeader(header string) []*http.Cookie {
	// Users often paste the whole "Cookie: ..." request header line.
	if prefix := "cookie:"; len(header) >= len(prefix) && strings.EqualFold(header[:len(prefix)], prefix) {
		header = strings.TrimSpace(header[len(prefix):])
	}
	cookies, err := http.ParseCookie(header)
	if err != nil {
		// Be lenient with stray separators in pasted cookies.
		for part := range strings.SplitSeq(header, ";") {
			name, value, ok := strings.Cut(strings.TrimSpace(part), "=")
			if ok && name != "" {
				cookies = append(cookies, &http.Cookie{Name: name, Value: value})
			}
		}
	}
	return cookies
}

// loginForm fetches the login page, reads the form's inputs, applies the
// definition's inputs and selector inputs, and submits the form.
func (c *Client) loginForm(ctx context.Context, login *yaml.Node, loginURL *url.URL, inputs map[string]string,
	headers map[string]string, values cardigann.SearchValues) (*response, error) {
	page, err := c.do(ctx, http.MethodGet, loginURL, nil, headers, true)
	if err != nil {
		return nil, err
	}
	doc, ok := parseHTMLBounded(string(c.Def.decode(page.Body)))
	if !ok {
		return nil, definitionError("login-page")
	}
	formSelector := stringValue(field(login, "form"))
	if formSelector == "" {
		formSelector = "form"
	}
	selector, ok := compileCSS(formSelector)
	if !ok {
		return nil, definitionError("login-form-selector")
	}
	m := &cssMatcher{}
	form, err := m.queryFirst(doc, selector)
	if err != nil || form == nil {
		return nil, ErrAuthFailed
	}
	submit, query := map[string]string{}, map[string]string{}
	inputSelector, _ := compileCSS("input, select, textarea")
	fields, err := m.queryAll(form, inputSelector, 1024)
	if err != nil {
		return nil, definitionError("login-form")
	}
	for _, n := range fields {
		name, ok := attribute(n, "name")
		if !ok || name == "" {
			continue
		}
		kind, _ := attribute(n, "type")
		kind = strings.ToLower(kind)
		if (kind == "checkbox" || kind == "radio") && !hasAttribute(n, "checked") {
			continue
		}
		if kind == "submit" || kind == "image" || kind == "button" {
			continue
		}
		value, hasValue := attribute(n, "value")
		switch {
		case n.Data == "select":
			value = selectedOption(n)
		case !hasValue && (kind == "checkbox" || kind == "radio"):
			value = "on"
		}
		submit[name] = value
	}
	for _, block := range []string{"selectorinputs", "getselectorinputs"} {
		node := field(login, block)
		if node == nil || node.Kind != yaml.MappingNode {
			continue
		}
		for i := 0; i+1 < len(node.Content); i += 2 {
			value, err := selectValue(m, doc, node.Content[i+1], values, c.now())
			if err != nil {
				return nil, err
			}
			if block == "getselectorinputs" {
				query[node.Content[i].Value] = value
			} else {
				submit[node.Content[i].Value] = value
			}
		}
	}
	// With selectors, input keys are CSS selectors naming the form fields.
	if flag := field(login, "selectors"); flag != nil && strings.EqualFold(flag.Value, "true") {
		for key, value := range inputs {
			sel, ok := compileCSS(key)
			if !ok {
				return nil, definitionError("login-input-selector")
			}
			n, err := m.queryFirst(doc, sel)
			if err != nil || n == nil {
				return nil, definitionError("login-input-selector")
			}
			name, _ := attribute(n, "name")
			submit[name] = value
		}
	} else {
		maps.Copy(submit, inputs)
	}
	action, _ := attribute(form, "action")
	if sp := stringValue(field(login, "submitpath")); sp != "" {
		action = sp
	}
	target, err := page.URL.Parse(action)
	if err != nil || !isHTTP(target) {
		return nil, definitionError("login-action")
	}
	if len(query) > 0 {
		q := target.Query()
		for k, v := range query {
			q.Set(k, v)
		}
		target.RawQuery = q.Encode()
	}
	method, _ := attribute(form, "method")
	pending := LoginForm{URL: target.String(), Get: strings.EqualFold(method, "get"), Values: submit, Headers: headers}
	if captcha := field(login, "captcha"); captcha != nil {
		if sel, ok := compileCSS(stringValue(field(captcha, "selector"))); ok {
			if n, _ := m.queryFirst(doc, sel); n != nil {
				// An image captcha needs the user (ACQ-122): hand back the
				// image and the form so the answer can resume the login.
				return nil, c.captchaChallenge(ctx, page.URL, n, stringValue(field(captcha, "input")), pending, headers)
			}
		}
	}
	return c.submitForm(ctx, pending)
}

// LoginForm is a scraped login form ready to submit.
type LoginForm struct {
	URL     string            `json:"url"`
	Get     bool              `json:"get,omitempty"`
	Values  map[string]string `json:"values"`
	Headers map[string]string `json:"headers,omitempty"`
}

func (c *Client) submitForm(ctx context.Context, form LoginForm) (*response, error) {
	target, err := url.Parse(form.URL)
	if err != nil || !isHTTP(target) {
		return nil, definitionError("login-action")
	}
	if form.Get {
		q := target.Query()
		for k, v := range form.Values {
			q.Set(k, v)
		}
		target.RawQuery = q.Encode()
		return c.do(ctx, http.MethodGet, target, nil, form.Headers, true)
	}
	return c.do(ctx, http.MethodPost, target, formValues(form.Values), form.Headers, true)
}

// Captcha is a pending image captcha: the image for the user and the login
// form its answer completes. It holds no credentials beyond the form values
// the definition rendered, so callers store it as sensitive.
type Captcha struct {
	Image       []byte    `json:"image"`
	ContentType string    `json:"contentType"`
	Input       string    `json:"input"`
	Form        LoginForm `json:"form"`
}

// CaptchaError reports that login needs the user to solve a captcha. It has
// the needs_user class.
type CaptchaError struct{ Captcha Captcha }

func (e *CaptchaError) Error() string { return "cardigann: login needs a captcha answer" }

// Unwrap lets errors.As find the needs_user RequestError.
func (e *CaptchaError) Unwrap() error { return ErrNeedsUser }

const maxCaptchaBytes = 1 << 20

func (c *Client) captchaChallenge(ctx context.Context, page *url.URL, img *html.Node, input string, form LoginForm, headers map[string]string) error {
	if input == "" {
		return definitionError("login-captcha")
	}
	src, _ := attribute(img, "src")
	challenge := Captcha{Input: input, Form: form}
	if data, ok := strings.CutPrefix(src, "data:"); ok {
		meta, payload, found := strings.Cut(data, ",")
		kind, isBase64 := strings.CutSuffix(meta, ";base64")
		if !found || !isBase64 {
			return definitionError("login-captcha")
		}
		image, err := base64.StdEncoding.DecodeString(payload)
		if err != nil || len(image) > maxCaptchaBytes {
			return definitionError("login-captcha")
		}
		challenge.Image, challenge.ContentType = image, kind
	} else {
		link, err := page.Parse(src)
		if err != nil || src == "" {
			return definitionError("login-captcha")
		}
		resp, err := c.do(ctx, http.MethodGet, link, nil, headers, true)
		if err != nil {
			return err
		}
		if resp.Status != http.StatusOK || len(resp.Body) > maxCaptchaBytes {
			return &acquisition.RequestError{Class: "transient"}
		}
		challenge.Image, challenge.ContentType = resp.Body, http.DetectContentType(resp.Body)
	}
	if !strings.HasPrefix(challenge.ContentType, "image/") {
		return definitionError("login-captcha")
	}
	return &CaptchaError{Captcha: challenge}
}

// ResumeLogin submits a captcha answer with the stored login form and, when
// the site accepts it, trusts the session (ACQ-122). The session cookies of
// the challenge must have been restored with SetCookies first.
func (c *Client) ResumeLogin(ctx context.Context, challenge Captcha, answer string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	form := challenge.Form
	values := maps.Clone(form.Values)
	if values == nil {
		values = map[string]string{}
	}
	values[challenge.Input] = answer
	form.Values = values
	resp, err := c.submitForm(ctx, form)
	if err != nil {
		return err
	}
	if err := c.checkLoginErrors(resp, c.templateValues()); err != nil {
		return err
	}
	if ok, err := c.testLogin(ctx); err != nil {
		return err
	} else if !ok {
		return ErrAuthFailed
	}
	c.loggedAt = c.now()
	return nil
}

// selectedOption returns the value a browser submits for a select element.
func selectedOption(n *html.Node) string {
	var first, selected *html.Node
	for d := range n.Descendants() {
		if d.Type != html.ElementNode || d.Data != "option" {
			continue
		}
		if first == nil {
			first = d
		}
		if selected == nil && hasAttribute(d, "selected") {
			selected = d
		}
	}
	if selected == nil {
		selected = first
	}
	if selected == nil {
		return ""
	}
	if value, ok := attribute(selected, "value"); ok {
		return value
	}
	if selected.FirstChild != nil {
		return strings.TrimSpace(selected.FirstChild.Data)
	}
	return ""
}

func hasAttribute(n *html.Node, name string) bool {
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, name) {
			return true
		}
	}
	return false
}

// selectValue evaluates a selector block (selector, attribute, filters) on a
// document. A missing element yields empty text.
func selectValue(m *cssMatcher, doc *html.Node, block *yaml.Node, values cardigann.SearchValues, now time.Time) (string, error) {
	selector := stringValue(field(block, "selector"))
	if selector == "" {
		if text := field(block, "text"); text != nil {
			return renderText(text.Value, values)
		}
		return "", definitionError("selector-block")
	}
	template, kind := compileCSSSelection(selector, false)
	if kind != "" {
		return "", definitionError(kind)
	}
	deadline := time.Now().Add(releaseFilterBudget)
	compiled, kind := template.resolve(values, deadline)
	if kind != "" {
		return "", definitionError(kind)
	}
	n, err := m.queryFirst(doc, compiled)
	if err != nil {
		return "", definitionError("selector-limit")
	}
	if n == nil {
		return "", nil
	}
	var value string
	if attr := stringValue(field(block, "attribute")); attr != "" {
		value, _ = attribute(n, attr)
	} else if value, err = m.textContent(n); err != nil {
		return "", definitionError("selector-limit")
	}
	value = strings.TrimSpace(value)
	if filters := field(block, "filters"); filters != nil {
		compiled, kind := compileReleaseFilters(filters, maxReleaseFilters)
		if kind != "" {
			return "", definitionError(kind)
		}
		if value, err = applyFieldFilters(compiled, value, values, deadline, newClock(&now)); err != nil {
			return "", definitionError("filter")
		}
	}
	return value, nil
}

// checkLoginErrors applies login.error: a matching selector means the login
// failed.
func (c *Client) checkLoginErrors(resp *response, values cardigann.SearchValues) error {
	errs := field(c.Def.login, "error")
	if errs == nil || errs.Kind != yaml.SequenceNode {
		return nil
	}
	doc, ok := parseHTMLBounded(string(c.Def.decode(resp.Body)))
	if !ok {
		return nil
	}
	m := &cssMatcher{}
	for _, e := range errs.Content {
		sel, ok := compileCSS(stringValue(field(e, "selector")))
		if !ok {
			return definitionError("login-error-selector")
		}
		if n, _ := m.queryFirst(doc, sel); n != nil {
			return ErrAuthFailed
		}
	}
	return nil
}

// testLogin runs login.test. Without a test block a login is trusted.
func (c *Client) testLogin(ctx context.Context) (bool, error) {
	test := field(c.Def.login, "test")
	if test == nil {
		return true, nil
	}
	values := c.templateValues()
	path, err := renderText(stringValue(field(test, "path")), values)
	if err != nil {
		return false, definitionError("login-test-" + templateError(err))
	}
	target, err := c.Base.Parse(path)
	if err != nil || !isHTTP(target) {
		return false, definitionError("login-test-url")
	}
	resp, err := c.do(ctx, http.MethodGet, target, nil, nil, false)
	if err != nil {
		return false, err
	}
	if resp.Status >= 300 && resp.Status < 400 || resp.Status == http.StatusUnauthorized || resp.Status == http.StatusForbidden {
		return false, nil
	}
	selector := stringValue(field(test, "selector"))
	if selector == "" {
		return resp.Status == http.StatusOK, nil
	}
	doc, ok := parseHTMLBounded(string(c.Def.decode(resp.Body)))
	if !ok {
		return false, nil
	}
	compiled, ok := compileCSS(selector)
	if !ok {
		return false, definitionError("login-test-selector")
	}
	n, _ := (&cssMatcher{}).queryFirst(doc, compiled)
	return n != nil, nil
}

// loginPage reports whether a response to a request for requested was
// redirected to the login page. A redirect is required, because many sites
// serve login.path and search from the same script.
func (c *Client) loginPage(resp *response, requested *url.URL) bool {
	if c.Def.login == nil {
		return false
	}
	path := stringValue(field(c.Def.login, "path"))
	if path == "" || strings.Contains(path, "{{") {
		return false
	}
	loginURL, err := c.Base.Parse(path)
	if err != nil {
		return false
	}
	landed := resp.URL
	if location := resp.Header.Get("Location"); resp.Status >= 300 && resp.Status < 400 && location != "" {
		if landed, err = resp.URL.Parse(location); err != nil {
			return false
		}
	}
	if landed.String() == requested.String() || landed.Path == "/" ||
		strings.TrimRight(landed.Path, "/") != strings.TrimRight(loginURL.Path, "/") {
		return false
	}
	// A login path with a query names one page of a shared script.
	got := landed.Query()
	for key, want := range loginURL.Query() {
		if !slices.Equal(got[key], want) {
			return false
		}
	}
	return true
}

// errSessionExpired marks a download attempt that found the session ended.
var errSessionExpired = errors.New("cardigann: session expired")

// hasLoginForm reports whether a page shows the definition's login form: a
// login.form match that holds a password field. The password field keeps a
// generic selector such as "form" from matching a search box.
func (c *Client) hasLoginForm(resp *response) bool {
	selector := stringValue(field(c.Def.login, "form"))
	if selector == "" && strings.EqualFold(stringValue(field(c.Def.login, "method")), "form") {
		selector = "form"
	}
	form, ok := compileCSS(selector)
	if !ok {
		return false
	}
	doc, ok := parseHTMLBounded(string(c.Def.decode(resp.Body)))
	if !ok {
		return false
	}
	password, _ := compileCSS(`input[type="password"], input[type="Password"], input[type="PASSWORD"]`)
	m := &cssMatcher{}
	forms, _ := m.queryAll(doc, form, 64)
	for _, f := range forms {
		if n, err := m.queryFirst(f, password); err == nil && n != nil {
			return true
		}
	}
	return false
}

// sessionExpired judges a page that did not yield what was asked for, which a
// site may serve with status 200 when the session has ended. It uses only the
// definition's own signals: the page shows the login form, or login.test now
// fails. Pages that yield results are never tested.
func (c *Client) sessionExpired(ctx context.Context, resp *response) (bool, error) {
	if c.Def.login == nil {
		return false, nil
	}
	if c.hasLoginForm(resp) {
		return true, nil
	}
	ok, err := c.testLogin(ctx)
	return err == nil && !ok, err
}

// renewSession logs in again after an expiry, once per operation. A second
// expiry, or one that cannot be renewed, is returned as an error.
func (c *Client) renewSession(ctx context.Context, attempt int) error {
	if c.Def.login == nil {
		return ErrAuthFailed
	}
	if attempt > 0 {
		if strings.EqualFold(stringValue(field(c.Def.login, "method")), "cookie") {
			return ErrNeedsUser // only the user can replace the cookie (ACQ-122)
		}
		return ErrAuthFailed
	}
	c.invalidate()
	return c.EnsureLogin(ctx)
}

// Search runs every applicable search path for q and returns the
// deduplicated releases. An expired session triggers one fresh login and a
// retry.
func (c *Client) Search(ctx context.Context, q Query) ([]acquisition.Release, error) {
	plan, err := c.Def.extraSearchOrigins()
	if err != nil {
		return nil, err
	}
	if err := plan.checkSettings(c.Def, c.Config); err != nil {
		return nil, err
	}
	requests, err := c.Def.SearchRequests(c.Base, q, c.Config, c.now())
	if err != nil {
		return nil, err
	}
	for _, req := range requests {
		if err := plan.check(c.Base, req); err != nil {
			if definitionCode(err) == "off-site-url" {
				return nil, c.refuseTarget(req.URL)
			}
			return nil, err
		}
	}
	if err := c.EnsureLogin(ctx); err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []acquisition.Release
	for _, req := range requests {
		for attempt := 0; ; attempt++ {
			resp, err := c.doSearch(ctx, req, plan.paths[req.Path])
			if err != nil {
				return out, err
			}
			expired := c.loginPage(resp, req.URL) || resp.Status == http.StatusUnauthorized || resp.Status == http.StatusForbidden
			var releases []acquisition.Release
			if !expired {
				if resp.Status != http.StatusOK {
					return out, &acquisition.RequestError{Class: "transient"}
				}
				releases, err = c.Def.Releases(req, resp.URL.String(), resp.Body, c.now())
				if err != nil || len(releases) == 0 {
					ended, testErr := c.sessionExpired(ctx, resp)
					switch {
					case ended:
						expired = true
					case testErr != nil:
						return out, testErr
					case err != nil:
						return out, err
					}
				}
			}
			if expired {
				if err := c.renewSession(ctx, attempt); err != nil {
					return out, err
				}
				continue
			}
			for _, r := range releases {
				if !seen[r.Key] {
					seen[r.Key] = true
					out = append(out, r)
				}
			}
			break
		}
	}
	return out, nil
}

// Payload is a fetched grab payload.
type Payload struct {
	Torrent []byte
	Magnet  string
}

// Download runs the download block for a release's download URL and returns
// the torrent bytes or a magnet (ACQ-127, ACQ-128).
func (c *Client) Download(ctx context.Context, raw string) (Payload, error) {
	link, err := c.Base.Parse(raw)
	if err != nil || (!isHTTP(link) && link.Scheme != "magnet") {
		return Payload{}, definitionError("download-url")
	}
	if link.Scheme != "magnet" && !sameHost(link, c.Base) {
		return Payload{}, c.refuseTarget(link)
	}
	if err := c.EnsureLogin(ctx); err != nil {
		return Payload{}, err
	}
	if link.Scheme == "magnet" {
		return Payload{Magnet: link.String()}, nil
	}
	for attempt := 0; ; attempt++ {
		payload, err := c.download(ctx, link)
		if !errors.Is(err, errSessionExpired) {
			return payload, err
		}
		if err := c.renewSession(ctx, attempt); err != nil {
			return Payload{}, err
		}
	}
}

// expiredOr returns errSessionExpired when page shows the session ended, else
// fallback.
func (c *Client) expiredOr(ctx context.Context, page *response, requested *url.URL, fallback error) error {
	if c.loginPage(page, requested) {
		return errSessionExpired
	}
	ended, err := c.sessionExpired(ctx, page)
	if ended {
		return errSessionExpired
	}
	if err != nil {
		return err
	}
	return fallback
}

// download is one attempt at a download with the current session.
func (c *Client) download(ctx context.Context, link *url.URL) (Payload, error) {
	download := c.Def.download
	values := c.templateValues()
	values.DownloadURI = link.String()
	headers, err := renderHeaders(field(download, "headers"), values)
	if err != nil {
		return Payload{}, err
	}
	method := strings.ToUpper(stringValue(field(download, "method")))
	if method == "" {
		method = http.MethodGet
	}
	var before *response
	if b := field(download, "before"); b != nil {
		target, err := c.beforeURL(ctx, link, b, headers, values)
		if err != nil {
			return Payload{}, err
		}
		if target != nil {
			inputs := map[string]string{}
			if kind := renderInputs(inputs, field(b, "inputs"), values); kind != "" {
				return Payload{}, definitionError("download-before-" + kind)
			}
			if strings.EqualFold(stringValue(field(b, "method")), http.MethodPost) {
				before, err = c.do(ctx, http.MethodPost, target, formValues(inputs), headers, true)
			} else {
				q := target.Query()
				for k, v := range inputs {
					q.Set(k, v)
				}
				target.RawQuery = q.Encode()
				before, err = c.do(ctx, http.MethodGet, target, nil, headers, true)
			}
			if err != nil {
				return Payload{}, err
			}
		}
	}
	if infohash := field(download, "infohash"); infohash != nil {
		page, err := c.pageFor(ctx, link, before, field(infohash, "usebeforeresponse"), headers)
		if err != nil {
			return Payload{}, err
		}
		doc, _ := parseHTMLBounded(string(c.Def.decode(page.Body)))
		m := &cssMatcher{}
		hash, err := selectValue(m, doc, field(infohash, "hash"), values, c.now())
		if err != nil {
			return Payload{}, err
		}
		title, err := selectValue(m, doc, field(infohash, "title"), values, c.now())
		if err != nil {
			return Payload{}, err
		}
		if len(hash) != 40 && len(hash) != 32 {
			return Payload{}, c.expiredOr(ctx, page, link, &acquisition.RequestError{Class: "definition"})
		}
		magnet := "magnet:?xt=urn:btih:" + hash
		if title != "" {
			magnet += "&dn=" + url.QueryEscape(title)
		}
		return Payload{Magnet: magnet}, nil
	}
	target := link
	if selectors := field(download, "selectors"); selectors != nil && selectors.Kind == yaml.SequenceNode {
		var found *url.URL
		var last *response
		for _, sel := range selectors.Content {
			page, err := c.pageFor(ctx, link, before, field(sel, "usebeforeresponse"), headers)
			if err != nil {
				return Payload{}, err
			}
			last = page
			doc, ok := parseHTMLBounded(string(c.Def.decode(page.Body)))
			if !ok {
				continue
			}
			value, err := selectValue(&cssMatcher{}, doc, sel, values, c.now())
			if err != nil {
				return Payload{}, err
			}
			if value == "" {
				continue
			}
			if u, err := page.URL.Parse(value); err == nil && (isHTTP(u) || u.Scheme == "magnet") {
				found = u
				break
			}
		}
		if found == nil {
			unavailable := &acquisition.RequestError{Class: "release_unavailable"}
			if last == nil {
				return Payload{}, unavailable
			}
			return Payload{}, c.expiredOr(ctx, last, link, unavailable)
		}
		if found.Scheme == "magnet" {
			return Payload{Magnet: found.String()}, nil
		}
		target = found
	}
	resp, err := c.do(ctx, method, target, nil, headers, false)
	if err != nil {
		return Payload{}, err
	}
	if resp.Status >= 300 && resp.Status < 400 && !strings.HasPrefix(resp.Header.Get("Location"), "magnet:") {
		resp, err = c.do(ctx, http.MethodGet, target, nil, headers, true)
		if err != nil {
			return Payload{}, err
		}
	}
	// The redirect chain may end in a magnet link, which is not followed.
	if loc := resp.Header.Get("Location"); resp.Status >= 300 && resp.Status < 400 && strings.HasPrefix(loc, "magnet:") {
		return Payload{Magnet: loc}, nil
	}
	switch {
	case resp.Status >= 300 && resp.Status < 400:
		next, err := resp.URL.Parse(resp.Header.Get("Location"))
		if err == nil && isHTTP(next) && !sameHost(next, c.Base) {
			return Payload{}, c.refuseTarget(next)
		}
		return Payload{}, &acquisition.RequestError{Class: "definition"}
	case resp.Status == http.StatusUnauthorized || resp.Status == http.StatusForbidden || c.loginPage(resp, target):
		if c.Def.login != nil {
			return Payload{}, errSessionExpired
		}
		return Payload{}, ErrAuthFailed
	case resp.Status == http.StatusNotFound || resp.Status == http.StatusGone:
		return Payload{}, &acquisition.RequestError{Class: "release_unavailable"}
	case resp.Status != http.StatusOK:
		return Payload{}, &acquisition.RequestError{Class: "transient"}
	}
	body := resp.Body
	if strings.HasPrefix(string(body), "magnet:") {
		return Payload{Magnet: strings.TrimSpace(string(body))}, nil
	}
	if len(body) < 2 || body[0] != 'd' || body[len(body)-1] != 'e' {
		return Payload{}, c.expiredOr(ctx, resp, target, &acquisition.ErrPayloadInvalid{})
	}
	return Payload{Torrent: body}, nil
}

// beforeURL is the address of the download.before request: its templated
// path, or the link pathselector finds on the details page. It is nil when the
// pathselector matches nothing, so there is no request to make.
func (c *Client) beforeURL(ctx context.Context, link *url.URL, before *yaml.Node, headers map[string]string,
	values cardigann.SearchValues) (*url.URL, error) {
	base, value := link, ""
	if selector := field(before, "pathselector"); selector != nil {
		page, err := c.do(ctx, http.MethodGet, link, nil, headers, true)
		if err != nil {
			return nil, err
		}
		if doc, ok := parseHTMLBounded(string(c.Def.decode(page.Body))); ok {
			if value, err = selectValue(&cssMatcher{}, doc, selector, values, c.now()); err != nil {
				return nil, err
			}
		}
		if value == "" {
			if err := c.expiredOr(ctx, page, link, nil); err != nil {
				return nil, err
			}
			return nil, nil
		}
		base = page.URL
	} else {
		var err error
		if value, err = renderText(stringValue(field(before, "path")), values); err != nil {
			return nil, definitionError("download-before-" + templateError(err))
		}
	}
	target, err := base.Parse(value)
	if err != nil || !isHTTP(target) {
		return nil, definitionError("download-before-url")
	}
	return target, nil
}

// pageFor returns the page a download selector reads: the before response
// when requested, else the release's download (details) page.
func (c *Client) pageFor(ctx context.Context, link *url.URL, before *response, useBefore *yaml.Node, headers map[string]string) (*response, error) {
	if before != nil && useBefore != nil && useBefore.Value == "true" {
		return before, nil
	}
	return c.do(ctx, http.MethodGet, link, nil, headers, true)
}
