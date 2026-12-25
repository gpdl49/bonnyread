package v11

import (
	"bytes"
	"context"
	"mime/multipart"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/acquisition/cardigann"
	"golang.org/x/net/html"
	"gopkg.in/yaml.v3"
)

// The login methods of ACQ-121. A captcha that the login page shows is not
// supported and fails the login.

type loginSpec struct {
	node         *yaml.Node
	method       string
	testPath     string
	testSelector string
}

func (s *Site) compileLogin(node *yaml.Node) (*loginSpec, bool) {
	if node.Kind != yaml.MappingNode {
		return nil, false
	}
	test := field(node, "test")
	spec := &loginSpec{
		node: node, method: stringValue(field(node, "method")),
		testPath: stringValue(field(test, "path")), testSelector: stringValue(field(test, "selector")),
	}
	switch spec.method {
	case "":
		spec.method = "form"
	case "form", "post", "cookie", "get", "oneurl":
	default:
		return nil, false
	}
	values := s.baseValues()
	selectors := []string{spec.testSelector, stringValue(field(node, "form"))}
	for _, block := range sequence(field(node, "error")) {
		selectors = append(selectors, stringValue(field(block, "selector")))
	}
	for _, selector := range selectors {
		// A templated selector is checked when its values are known.
		if selector == "" || strings.Contains(selector, "{{") {
			continue
		}
		if _, ok := compileSelectorText(selector, values); !ok {
			return nil, false
		}
	}
	return spec, true
}

// compileSelectorText renders and compiles a selector.
func compileSelectorText(selector string, values cardigann.SearchValues) (cssSelector, bool) {
	rendered, err := renderText(selector, values)
	if err != nil {
		return nil, false
	}
	return compileCSS(rendered)
}

// find returns the first element of page that the templated selector matches.
func (s *Site) find(page *html.Node, selector string, values cardigann.SearchValues) (*html.Node, error) {
	compiled, ok := compileSelectorText(selector, values)
	if !ok {
		return nil, definitionError()
	}
	n, err := (&cssMatcher{}).queryFirst(page, compiled)
	if err != nil {
		return nil, definitionError()
	}
	return n, nil
}

func (s *Site) selects(page *html.Node, selector string, values cardigann.SearchValues) (bool, error) {
	n, err := s.find(page, selector, values)
	return n != nil, err
}

// matchesError reports whether page matches one of the error blocks. Blocks
// without a selector are ignored.
func (s *Site) matchesError(page *html.Node, blocks *yaml.Node, values cardigann.SearchValues) (bool, error) {
	for _, block := range sequence(blocks) {
		selector := stringValue(field(block, "selector"))
		if selector == "" {
			continue
		}
		if matched, err := s.selects(page, selector, values); matched || err != nil {
			return matched, err
		}
	}
	return false, nil
}

// extractValue evaluates a selector block against page. The selector and
// attribute may be templates. present is false when nothing matches.
func (s *Site) extractValue(page *html.Node, block *yaml.Node, values cardigann.SearchValues) (string, bool, error) {
	if block == nil || block.Kind != yaml.MappingNode {
		return "", false, definitionError()
	}
	rendered := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	for i := 0; i < len(block.Content); i += 2 {
		key, value := block.Content[i], block.Content[i+1]
		switch key.Value {
		case "usebeforeresponse":
			continue
		case "selector", "attribute", "remove":
			text, err := renderText(value.Value, values)
			if err != nil {
				return "", false, definitionError()
			}
			value = &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: text}
		}
		rendered.Content = append(rendered.Content, key, value)
	}
	f, _, kind := compileField("value", rendered, true, maxReleaseFilters)
	if kind != "" {
		return "", false, definitionError()
	}
	var result string
	present := false
	if f.text != nil {
		text, err := f.text.Render(values)
		if err != nil {
			return "", false, definitionError()
		}
		result, present = text, true
	} else {
		rows := htmlRows{matcher: &cssMatcher{}, rows: []*html.Node{page}}
		if result, present, kind = rows.value(0, f, values); kind != "" {
			return "", false, definitionError()
		}
	}
	if present {
		now := values.Today
		var err error
		if result, err = applyFieldFilters(f.filters, result, values, time.Now().Add(releaseFilterBudget), newClock(&now)); err != nil {
			return "", false, definitionError()
		}
	}
	if (!present || result == "") && f.fallback != nil {
		text, err := f.fallback.Render(values)
		if err != nil {
			return "", false, definitionError()
		}
		result, present = text, text != ""
	}
	return result, present, nil
}

// Login starts a new session: it runs the login block, if any, and login.test.
// Search and Download call it when there is no session or the site shows a
// logged-out state.
func (s *Site) Login(ctx context.Context) error {
	if err := s.lock(ctx); err != nil {
		return err
	}
	defer s.unlock()
	return s.runLogin(ctx)
}

// runLogin replaces the session. A failed login leaves no cookies, so that the
// caller never persists a partial session.
func (s *Site) runLogin(ctx context.Context) error {
	err := s.newSession(ctx)
	if err != nil && s.login != nil {
		clear(s.jar)
	}
	return err
}

func (s *Site) newSession(ctx context.Context) error {
	s.loggedIn = false
	spec := s.login
	if spec == nil {
		s.loggedIn = true
		return nil
	}
	clear(s.jar)
	values := s.baseValues()
	for _, cookie := range sequence(field(spec.node, "cookies")) {
		s.setCookies(cookie.Value)
	}
	headerNode := field(spec.node, "headers")
	if headerNode == nil {
		headerNode = s.search.headers
	}
	headers, err := renderHeaders(headerNode, values)
	if err != nil {
		return err
	}
	var landing *response
	switch spec.method {
	case "cookie":
		cookie, err := renderText(stringValue(field(field(spec.node, "inputs"), "cookie")), values)
		if err != nil {
			return definitionError()
		}
		if !s.setCookies(cookie) {
			return authError()
		}
	case "form":
		landing, err = s.submitForm(ctx, values, headers)
	case "post", "get":
		landing, err = s.submitInputs(ctx, values, headers)
	case "oneurl":
		var suffix, path string
		if suffix, err = renderText(stringValue(field(field(spec.node, "inputs"), "oneurl")), values); err != nil || suffix == "" {
			return authError()
		}
		path = stringValue(field(spec.node, "path")) + suffix
		landing, err = s.loginPage(ctx, path, values, headers)
	}
	if err != nil {
		return err
	}
	var page *html.Node
	if landing != nil {
		if page, err = s.loginDocument(landing); err != nil {
			return err
		}
		// Error messages also arrive with a failure status.
		matched, err := s.matchesError(page, field(spec.node, "error"), values)
		if err != nil {
			return err
		}
		if matched {
			return authError()
		}
		if err := landing.statusError(); err != nil {
			return err
		}
	}
	if spec.testPath != "" {
		target, err := s.renderPath(spec.testPath, values, s.base)
		if err != nil || !sameSite(target, s.base) {
			return definitionError()
		}
		resp, err := s.send(ctx, request{method: http.MethodGet, url: target, headers: headers}, maxBodyBytes)
		if err != nil {
			return err
		}
		if resp.redirect() {
			return authError()
		}
		if err := resp.statusError(); err != nil {
			return err
		}
		if page, err = s.loginDocument(resp); err != nil {
			return err
		}
	}
	if spec.testSelector != "" && page != nil {
		present, err := s.selects(page, spec.testSelector, values)
		if err != nil {
			return err
		}
		if !present {
			return authError()
		}
	}
	s.loggedIn = true
	return nil
}

func (s *Site) loginDocument(resp *response) (*html.Node, error) {
	page, ok := parseHTMLBounded(s.charset.decode(string(resp.body)))
	if !ok {
		return nil, definitionError()
	}
	return page, nil
}

// setCookies adds the cookies of a "name=value; name=value" string and reports
// whether it held one.
func (s *Site) setCookies(text string) bool {
	text = strings.TrimSpace(text)
	if len(text) >= 7 && strings.EqualFold(text[:7], "cookie:") {
		text = text[7:]
	}
	found := false
	for part := range strings.SplitSeq(text, ";") {
		name, value, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok || name == "" || strings.ContainsAny(name+value, "\r\n\x00") {
			continue
		}
		s.jar[name] = &http.Cookie{Name: name, Value: value}
		found = true
	}
	return found
}

func (s *Site) loginURL(path string, values cardigann.SearchValues, base *url.URL) (*url.URL, error) {
	target, err := s.renderPath(path, values, base)
	if err != nil || !sameSite(target, s.base) {
		return nil, definitionError()
	}
	return target, nil
}

// isLoginURL reports whether a redirect target asks for a login.
func (s *Site) isLoginURL(target *url.URL) bool {
	if target == nil || s.login == nil {
		return false
	}
	if strings.Contains(strings.ToLower(target.Path), "login") {
		return true
	}
	login, err := s.loginURL(stringValue(field(s.login.node, "path")), s.baseValues(), s.base)
	return err == nil && login.Path != s.base.Path && login.Path == target.Path
}

func (s *Site) loginPage(ctx context.Context, path string, values cardigann.SearchValues, headers http.Header) (*response, error) {
	target, err := s.loginURL(path, values, s.base)
	if err != nil {
		return nil, err
	}
	return s.fetch(ctx, request{method: http.MethodGet, url: target, headers: headers}, maxBodyBytes)
}

func (s *Site) loginInputs(values cardigann.SearchValues) ([]pair, error) {
	inputs, ok := compileInputs(field(s.login.node, "inputs"))
	if !ok {
		return nil, definitionError()
	}
	pairs := make([]pair, 0, len(inputs))
	for _, input := range inputs {
		value, err := input.value.Render(values)
		if err != nil {
			return nil, definitionError()
		}
		pairs = append(pairs, pair{input.name, value})
	}
	return pairs, nil
}

// submitInputs is the post and get methods: the inputs alone are the request.
func (s *Site) submitInputs(ctx context.Context, values cardigann.SearchValues, headers http.Header) (*response, error) {
	target, err := s.loginURL(stringValue(field(s.login.node, "path")), values, s.base)
	if err != nil {
		return nil, err
	}
	pairs, err := s.loginInputs(values)
	if err != nil {
		return nil, err
	}
	r := request{method: http.MethodGet, url: withQuery(target, s.encodePairs(pairs, "&"), "&"), headers: headers}
	if s.login.method == "post" {
		r = request{method: http.MethodPost, url: target, headers: headers, contentType: formContentType, body: []byte(s.encodePairs(pairs, "&"))}
	}
	return s.fetch(ctx, r, maxBodyBytes)
}

func setPair(pairs []pair, name, value string) []pair {
	if i := slices.IndexFunc(pairs, func(p pair) bool { return p.name == name }); i >= 0 {
		pairs[i].value = value
		return pairs
	}
	return append(pairs, pair{name, value})
}

// submitForm loads the login page, fills its form and submits it.
func (s *Site) submitForm(ctx context.Context, values cardigann.SearchValues, headers http.Header) (*response, error) {
	node := s.login.node
	landing, err := s.loginPage(ctx, stringValue(field(node, "path")), values, headers)
	if err != nil {
		return nil, err
	}
	if err := landing.statusError(); err != nil {
		return nil, err
	}
	page, err := s.loginDocument(landing)
	if err != nil {
		return nil, err
	}
	if captcha := stringValue(field(field(node, "captcha"), "selector")); captcha != "" {
		shown, err := s.selects(page, captcha, values)
		if err != nil {
			return nil, err
		}
		if shown {
			return nil, authError()
		}
	}
	selector := stringValue(field(node, "form"))
	if selector == "" {
		selector = "form"
	}
	form, err := s.find(page, selector, values)
	if err != nil {
		return nil, err
	}
	if form == nil {
		return nil, definitionError()
	}
	pairs := formFields(form)
	inputs, err := s.loginInputs(values)
	if err != nil {
		return nil, err
	}
	bySelector := isTrue(field(node, "selectors"))
	for _, input := range inputs {
		if bySelector {
			element, err := s.find(page, input.name, values)
			if err != nil {
				return nil, err
			}
			name := ""
			if element != nil {
				name, _ = attribute(element, "name")
			}
			if name == "" {
				return nil, definitionError()
			}
			input.name = name
		}
		pairs = setPair(pairs, input.name, input.value)
	}
	var query []pair
	for _, group := range []struct {
		key string
		out *[]pair
	}{{"selectorinputs", &pairs}, {"getselectorinputs", &query}} {
		block := field(node, group.key)
		if block == nil || block.Kind != yaml.MappingNode {
			continue
		}
		for i := 0; i < len(block.Content); i += 2 {
			value, present, err := s.extractValue(page, block.Content[i+1], values)
			if err != nil {
				return nil, err
			}
			if !present {
				if isTrue(field(block.Content[i+1], "optional")) {
					continue
				}
				return nil, definitionError()
			}
			*group.out = setPair(*group.out, block.Content[i].Value, value)
		}
	}
	var target *url.URL
	if submit := stringValue(field(node, "submitpath")); submit != "" {
		target, err = s.loginURL(submit, values, s.base)
		if err != nil {
			return nil, err
		}
	} else {
		action, _ := attribute(form, "action")
		if target, err = landing.url.Parse(strings.TrimSpace(action)); err != nil || !sameSite(target, s.base) {
			return nil, definitionError()
		}
		target.Fragment = ""
	}
	target = withQuery(target, s.encodePairs(query, "&"), "&")
	headers = headers.Clone()
	if headers.Get("Referer") == "" {
		headers.Set("Referer", landing.url.String())
	}
	r := request{method: http.MethodPost, url: target, headers: headers, contentType: formContentType, body: []byte(s.encodePairs(pairs, "&"))}
	if enctype, _ := attribute(form, "enctype"); strings.EqualFold(enctype, "multipart/form-data") {
		var body bytes.Buffer
		writer := multipart.NewWriter(&body)
		for _, p := range pairs {
			if writer.WriteField(s.charset.encode(p.name), s.charset.encode(p.value)) != nil {
				return nil, definitionError()
			}
		}
		if writer.Close() != nil {
			return nil, definitionError()
		}
		r.contentType, r.body = writer.FormDataContentType(), body.Bytes()
	}
	return s.fetch(ctx, r, maxBodyBytes)
}

// formFields returns the values that submitting form would send untouched.
func formFields(form *html.Node) []pair {
	var pairs []pair
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		for child := n.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
			if child.Type != html.ElementNode {
				continue
			}
			name, _ := attribute(child, "name")
			if _, disabled := attribute(child, "disabled"); disabled || name == "" {
				continue
			}
			value, _ := attribute(child, "value")
			switch child.Data {
			case "input":
				switch kind, _ := attribute(child, "type"); strings.ToLower(kind) {
				case "checkbox", "radio":
					if _, checked := attribute(child, "checked"); !checked {
						continue
					}
					if value == "" {
						value = "on"
					}
				case "button", "reset", "file", "image":
					continue
				}
			case "textarea":
				value, _ = (&cssMatcher{}).textContent(child)
			case "select":
				value = selectedOption(child)
			default:
				continue
			}
			pairs = setPair(pairs, name, value)
		}
	}
	walk(form)
	return pairs
}

func selectedOption(node *html.Node) string {
	var first, selected *html.Node
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		for child := n.FirstChild; child != nil; child = child.NextSibling {
			if child.Type == html.ElementNode && child.Data == "option" {
				if first == nil {
					first = child
				}
				if _, ok := attribute(child, "selected"); ok && selected == nil {
					selected = child
				}
			}
			walk(child)
		}
	}
	walk(node)
	if selected == nil {
		selected = first
	}
	if selected == nil {
		return ""
	}
	if value, ok := attribute(selected, "value"); ok {
		return value
	}
	text, _ := (&cssMatcher{}).textContent(selected)
	return strings.TrimSpace(text)
}
