package v11

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/gpdl49/bonnyread/internal/acquisition"
	"github.com/gpdl49/bonnyread/internal/acquisition/cardigann"
	"github.com/gpdl49/bonnyread/internal/httpx"
	"golang.org/x/text/runes"
	"golang.org/x/text/transform"
	"golang.org/x/text/unicode/norm"
	"gopkg.in/yaml.v3"
)

// The runtime executes one definition against one live site: login (login.go),
// search (this file) and grab (download.go), all through the caller's shared
// egress client (ACQ-114).
//
// Not supported: captchas (including simpleCaptcha), FlareSolverr, XML
// responses, preprocessingfilters, client certificates, and search or login
// URLs on another origin than the configured site.

const (
	defaultMaxPage  = 100 // Caps.MaxPage
	maxRequestDelay = time.Minute
)

// SiteOptions configures one indexer's use of a definition.
type SiteOptions struct {
	// BaseURL is the indexer's configured site URL: http(s) without
	// credentials, query or fragment. Requests are resolved against it and
	// stay on its origin. Download and redirect targets may also be on the
	// origin of one of the definition's links or legacylinks.
	BaseURL string
	// Settings are values for the definition's settings (.Config.<name>):
	// checkbox "true" or "false", select the option key.
	Settings map[string]string
	// HTTP is the indexer's egress client. Its policy must not follow
	// redirects (MaxRedirects zero), or cookies set by a redirect are lost.
	HTTP *httpx.Client
	// Cookies are the persisted session cookies of an earlier login. The
	// caller drops them when the indexer's settings change.
	Cookies []*http.Cookie
	// Now is the clock for .Today and relative dates; nil is time.Now.
	Now func() time.Time
}

// Site is a compiled definition bound to one indexer. It is safe for
// concurrent use; calls run one at a time, which also makes login
// single-flight within a process.
type Site struct {
	id      string
	base    *url.URL // path ends in a slash
	origins []*url.URL
	http    *httpx.Client
	now     func() time.Time
	config  map[string]string
	charset textCodec

	delay          time.Duration
	followRedirect bool
	caps           acquisition.Caps
	categories     categoryMap

	search   searchSpec
	login    *loginSpec
	download *yaml.Node

	gate     chan struct{} // held for one public call
	jar      map[string]*http.Cookie
	loggedIn bool
	last     time.Time // previous request
}

type searchSpec struct {
	paths      []searchPath
	headers    *yaml.Node
	keywords   []releaseFilter
	errors     *yaml.Node
	allowEmpty bool
}

type searchPath struct {
	path          cardigann.Template
	post, follow  bool
	json          bool
	categories    []string
	exclude       bool // categories starts with "!"
	inputs        []inputTemplate
	separator     string
	noResultsText string
	extractor     searchExtractor
}

type inputTemplate struct {
	name  string
	value cardigann.Template
}

// Query is one search. Zero numbers are absent.
type Query struct {
	Mode       string // "search", "tv-search", "movie-search" and others
	Keywords   string
	Categories []int  // Newznab category IDs
	IMDBID     string // "tt1234567"

	TMDBID, TVDBID, Year, Season, Episode int
	Limit, Offset                         int
}

func definitionError() error { return &acquisition.RequestError{Class: "definition"} }
func authError() error       { return &acquisition.RequestError{Class: "auth"} }
func transientError() error  { return &acquisition.RequestError{Class: "transient"} }

// NewSite parses and compiles a definition once. id labels the definition and
// is not interpreted.
func NewSite(id string, body []byte, opts SiteOptions) (*Site, error) {
	base, err := url.Parse(opts.BaseURL)
	if err != nil || !isHTTP(base) || base.Opaque != "" || base.RawQuery != "" || base.ForceQuery || base.Fragment != "" ||
		opts.HTTP == nil || len(body) > maxFileBytes {
		return nil, definitionError()
	}
	if !strings.HasSuffix(base.Path, "/") {
		base.Path += "/"
		if base.RawPath != "" {
			base.RawPath += "/"
		}
	}
	doc, ok := decodeDocument(body)
	if !ok || doc.Content[0].Kind != yaml.MappingNode || !compilableTemplates(doc) {
		return nil, definitionError()
	}
	root := doc.Content[0]
	s := &Site{
		id: id, base: base, origins: []*url.URL{base}, http: opts.HTTP, now: opts.Now,
		gate: make(chan struct{}, 1), jar: map[string]*http.Cookie{},
	}
	if s.now == nil {
		s.now = time.Now
	}
	for _, key := range []string{"links", "legacylinks"} {
		for _, link := range sequence(field(root, key)) {
			if u, err := url.Parse(link.Value); err == nil && isHTTP(u) {
				s.origins = append(s.origins, u)
			}
		}
	}
	if s.charset, ok = newTextCodec(stringValue(field(root, "encoding"))); !ok {
		return nil, definitionError()
	}
	if node := field(root, "requestDelay"); node != nil {
		seconds, err := strconv.ParseFloat(node.Value, 64)
		if err != nil || seconds < 0 {
			return nil, definitionError()
		}
		s.delay = time.Duration(min(seconds, maxRequestDelay.Seconds()) * float64(time.Second))
	}
	s.followRedirect = isTrue(field(root, "followredirect"))
	s.config = siteConfig(field(root, "settings"), opts.Settings)
	s.config["sitelink"] = base.String()
	if !s.compileCaps(field(root, "caps")) || !s.compileSearchSpec(field(root, "search")) {
		return nil, definitionError()
	}
	if node := field(root, "login"); node != nil {
		if s.login, ok = s.compileLogin(node); !ok {
			return nil, definitionError()
		}
	}
	s.download = field(root, "download")
	now := s.now()
	for _, cookie := range opts.Cookies {
		if cookie != nil && cookie.Name != "" && (cookie.Expires.IsZero() || cookie.Expires.After(now)) {
			c := *cookie
			s.jar[c.Name] = &c
		}
	}
	s.loggedIn = len(s.jar) > 0
	return s, nil
}

// compilableTemplates reports whether every template of the definition
// compiles (ACQ-031).
func compilableTemplates(node *yaml.Node) bool {
	if node.Kind == yaml.ScalarNode && node.ShortTag() == "!!str" &&
		(strings.Contains(node.Value, "{{") || strings.Contains(node.Value, "}}")) {
		_, err := cardigann.Compile(node.Value)
		return err == nil
	}
	for _, child := range node.Content {
		if !compilableTemplates(child) {
			return false
		}
	}
	return true
}

func sequence(node *yaml.Node) []*yaml.Node {
	if node == nil || node.Kind != yaml.SequenceNode {
		return nil
	}
	return node.Content
}

func isTrue(node *yaml.Node) bool {
	return node != nil && node.Kind == yaml.ScalarNode && strings.EqualFold(node.Value, "true")
}

// siteConfig combines the definition's setting defaults with the indexer's
// values. A set checkbox is "True" and a cleared one empty.
func siteConfig(settings *yaml.Node, values map[string]string) map[string]string {
	config := map[string]string{}
	checkbox := map[string]bool{}
	for _, setting := range sequence(settings) {
		name := stringValue(field(setting, "name"))
		kind := stringValue(field(setting, "type"))
		if name == "" || strings.HasPrefix(kind, "info") {
			continue
		}
		checkbox[name] = kind == "checkbox"
		if node := field(setting, "default"); node != nil && node.Kind == yaml.ScalarNode {
			config[name] = node.Value
		}
	}
	maps.Copy(config, values)
	for name, isCheckbox := range checkbox {
		if !isCheckbox {
			continue
		}
		if strings.EqualFold(config[name], "true") {
			config[name] = "True"
		} else {
			config[name] = ""
		}
	}
	return config
}

func (s *Site) compileCaps(caps *yaml.Node) bool {
	s.caps = acquisition.Caps{Modes: map[string][]string{}, MaxPage: defaultMaxPage}
	for _, entry := range sequence(field(caps, "categorymappings")) {
		key := field(entry, "id")
		if key == nil || key.Kind != yaml.ScalarNode {
			return false
		}
		if id, ok := newznabCategories[stringValue(field(entry, "cat"))]; ok {
			s.categories = append(s.categories, categoryMapping{key.Value, id, isTrue(field(entry, "default"))})
		}
	}
	// The older form maps a tracker key straight to a category name.
	if node := field(caps, "categories"); node != nil && node.Kind == yaml.MappingNode {
		for i := 0; i < len(node.Content); i += 2 {
			if id, ok := newznabCategories[node.Content[i+1].Value]; ok {
				s.categories = append(s.categories, categoryMapping{tracker: node.Content[i].Value, id: id})
			}
		}
	}
	if modes := field(caps, "modes"); modes != nil && modes.Kind == yaml.MappingNode {
		for i := 0; i < len(modes.Content); i += 2 {
			params := []string{}
			for _, p := range sequence(modes.Content[i+1]) {
				params = append(params, p.Value)
			}
			s.caps.Modes[modes.Content[i].Value] = params
		}
	}
	s.caps.Categories = s.categories.tree()
	return true
}

// Caps returns the definition's search modes, keyed by the definition's mode
// names ("search", "tv-search", "movie-search", ...), and the Newznab
// categories that it maps (ACQ-072).
func (s *Site) Caps() acquisition.Caps {
	caps := s.caps
	caps.Modes = make(map[string][]string, len(s.caps.Modes))
	for mode, params := range s.caps.Modes {
		caps.Modes[mode] = slices.Clone(params)
	}
	caps.Categories = slices.Clone(caps.Categories)
	for i := range caps.Categories {
		caps.Categories[i].Children = slices.Clone(caps.Categories[i].Children)
	}
	return caps
}

// RequestDelay is the definition's minimum delay between requests.
func (s *Site) RequestDelay() time.Duration { return s.delay }

func compileInputs(inputs *yaml.Node) ([]inputTemplate, bool) {
	if inputs == nil {
		return nil, true
	}
	if inputs.Kind != yaml.MappingNode {
		return nil, false
	}
	var result []inputTemplate
	for i := 0; i < len(inputs.Content); i += 2 {
		key, value := inputs.Content[i], inputs.Content[i+1]
		if key.Kind != yaml.ScalarNode || !inputScalar(value) {
			return nil, false
		}
		tmpl, err := cardigann.Compile(value.Value)
		if err != nil {
			return nil, false
		}
		result = setInput(result, inputTemplate{key.Value, tmpl})
	}
	return result, true
}

func setInput(list []inputTemplate, input inputTemplate) []inputTemplate {
	if i := slices.IndexFunc(list, func(v inputTemplate) bool { return v.name == input.name }); i >= 0 {
		list[i] = input
		return list
	}
	return append(list, input)
}

func (s *Site) compileSearchSpec(search *yaml.Node) bool {
	if search == nil || search.Kind != yaml.MappingNode {
		return false
	}
	spec := searchSpec{
		headers: field(search, "headers"), errors: field(search, "error"),
		allowEmpty: isTrue(field(search, "allowEmptyInputs")),
	}
	var ok bool
	if spec.keywords, ok = compileKeywordFilters(field(search, "keywordsfilters")); !ok {
		return false
	}
	shared, ok := compileInputs(field(search, "inputs"))
	if !ok {
		return false
	}
	paths := sequence(field(search, "paths"))
	if len(paths) == 0 && isString(field(search, "path")) {
		paths = []*yaml.Node{{Kind: yaml.MappingNode, Content: []*yaml.Node{
			{Kind: yaml.ScalarNode, Tag: "!!str", Value: "path"}, field(search, "path"),
		}}}
	}
	for _, node := range paths {
		p := searchPath{
			post:      strings.EqualFold(stringValue(field(node, "method")), "post"),
			follow:    s.followRedirect || isTrue(field(node, "followredirect")),
			separator: "&",
		}
		raw := field(node, "path")
		if !isString(raw) {
			return false
		}
		var err error
		if p.path, err = cardigann.Compile(raw.Value); err != nil {
			return false
		}
		format := "html"
		if response := field(node, "response"); response != nil {
			if stringValue(field(response, "type")) != "json" {
				return false
			}
			format, p.json = "json", true
			p.noResultsText = stringValue(field(response, "noResultsMessage"))
		}
		var kind string
		if p.extractor, kind = compileSearch(search, format); kind != "" {
			return false
		}
		for i, c := range sequence(field(node, "categories")) {
			if i == 0 && c.Value == "!" {
				p.exclude = true
				continue
			}
			p.categories = append(p.categories, c.Value)
		}
		if inherit := field(node, "inheritinputs"); inherit == nil || inherit.Value != "false" {
			p.inputs = slices.Clone(shared)
		}
		own, ok := compileInputs(field(node, "inputs"))
		if !ok {
			return false
		}
		for _, input := range own {
			p.inputs = setInput(p.inputs, input)
		}
		if sep := stringValue(field(node, "queryseparator")); sep != "" {
			p.separator = sep
		}
		spec.paths = append(spec.paths, p)
	}
	s.search = spec
	return len(spec.paths) > 0
}

// compileKeywordFilters compiles keywordsfilters: the field filters plus
// tolower, toupper and diacritics, which only keywords use.
func compileKeywordFilters(list *yaml.Node) ([]releaseFilter, bool) {
	var filters []releaseFilter
	for _, node := range sequence(list) {
		var transformation func(string) (string, error)
		switch stringValue(field(node, "name")) {
		case "tolower":
			transformation = func(v string) (string, error) { return strings.ToLower(v), nil }
		case "toupper":
			transformation = func(v string) (string, error) { return strings.ToUpper(v), nil }
		case "diacritics":
			transformation = func(v string) (string, error) {
				out, _, err := transform.String(transform.Chain(norm.NFD, runes.Remove(runes.In(unicode.Mn)), norm.NFC), v)
				return out, err
			}
		default:
			compiled, kind := compileReleaseFilters(&yaml.Node{Kind: yaml.SequenceNode, Content: []*yaml.Node{node}}, 1)
			if kind != "" {
				return nil, false
			}
			filters = append(filters, compiled...)
			continue
		}
		filters = append(filters, releaseFilter{transform: transformation})
	}
	return filters, true
}

// lock serializes public calls and gives up with the context.
func (s *Site) lock(ctx context.Context) error {
	select {
	case s.gate <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Site) unlock() { <-s.gate }

// baseValues is the template context without a query.
func (s *Site) baseValues() cardigann.SearchValues {
	return cardigann.SearchValues{Config: s.config, Today: s.now().UTC(), Query: map[string]string{}}
}

var queryTypes = map[string]string{
	"": "search", "search": "search", "tv-search": "tvsearch", "tv": "tvsearch",
	"movie-search": "movie", "music-search": "music", "audio-search": "music", "book-search": "book",
}

func (s *Site) queryValues(q Query) (cardigann.SearchValues, error) {
	values := s.baseValues()
	number := func(n int) string {
		if n <= 0 {
			return ""
		}
		return strconv.Itoa(n)
	}
	kind, ok := queryTypes[q.Mode]
	if !ok {
		kind = q.Mode
	}
	// Definitions' keywordsfilters rewrite the SxxEyy form.
	keywords := strings.TrimSpace(q.Keywords)
	if q.Season > 0 {
		episode := fmt.Sprintf("S%02d", q.Season)
		if q.Episode > 0 {
			episode += fmt.Sprintf("E%02d", q.Episode)
		}
		keywords = strings.TrimSpace(keywords + " " + episode)
	}
	values.Query = map[string]string{
		"Type": kind, "Q": q.Keywords, "Keywords": keywords,
		"IMDBID": q.IMDBID, "IMDBIDShort": strings.TrimPrefix(q.IMDBID, "tt"),
		"TMDBID": number(q.TMDBID), "TVDBID": number(q.TVDBID), "Year": number(q.Year),
		"Season": number(q.Season), "Ep": number(q.Episode),
		"Limit": number(q.Limit), "Offset": number(q.Offset),
	}
	values.Categories = s.categories.trackerKeys(q.Categories)
	now := values.Today
	filtered, err := applyFieldFilters(s.search.keywords, keywords, values, time.Now().Add(releaseFilterBudget), newClock(&now))
	if err != nil {
		return values, definitionError()
	}
	values.Keywords = filtered
	return values, nil
}

func (p searchPath) selected(categories []string) bool {
	if len(p.categories) == 0 || len(categories) == 0 {
		return true
	}
	matches := slices.ContainsFunc(categories, func(c string) bool { return slices.Contains(p.categories, c) })
	return matches != p.exclude
}

// Search runs every search path that serves the query's categories and returns
// their Releases. An empty-keyword "search" query lists recent releases.
//
// Download and GUID values are what the definition extracts. Private trackers
// put passkeys in those URLs, so callers treat them as secrets (ACQ-129).
func (s *Site) Search(ctx context.Context, q Query) ([]acquisition.Release, error) {
	if err := s.lock(ctx); err != nil {
		return nil, err
	}
	defer s.unlock()
	values, err := s.queryValues(q)
	if err != nil {
		return nil, err
	}
	fresh := false // logged in during this call
	if s.login != nil && !s.loggedIn {
		if err := s.runLogin(ctx); err != nil {
			return nil, err
		}
		fresh = true
	}
	releases := []acquisition.Release{}
	seen := map[string]bool{}
	for i := range s.search.paths {
		path := &s.search.paths[i]
		if !path.selected(values.Categories) {
			continue
		}
		found, loggedOut, err := s.searchPath(ctx, path, values, fresh)
		if loggedOut && !fresh {
			s.loggedIn = false
			if err := s.runLogin(ctx); err != nil {
				return nil, err
			}
			fresh = true
			found, _, err = s.searchPath(ctx, path, values, fresh)
		}
		if err != nil {
			return nil, err
		}
		for _, release := range found {
			if !seen[release.Key] {
				seen[release.Key] = true
				releases = append(releases, release)
			}
		}
	}
	return releases, nil
}

// searchRequest renders one path's request.
func (s *Site) searchRequest(path *searchPath, values cardigann.SearchValues) (request, error) {
	target, err := s.renderURL(path.path, values, s.base)
	if err != nil || !sameSite(target, s.base) {
		return request{}, definitionError()
	}
	var pairs []pair
	for _, input := range path.inputs {
		if input.name == "$raw" {
			raw, err := input.value.Render(escapeValues(values))
			if err != nil {
				return request{}, definitionError()
			}
			for part := range strings.SplitSeq(raw, "&") {
				name, value, _ := strings.Cut(part, "=")
				if name == "" {
					continue
				}
				pairs = append(pairs, pair{unescapeLenient(name), unescapeLenient(value)})
			}
			continue
		}
		value, err := input.value.Render(values)
		if err != nil {
			return request{}, definitionError()
		}
		if value != "" || s.search.allowEmpty {
			pairs = append(pairs, pair{input.name, value})
		}
	}
	headers, err := renderHeaders(s.search.headers, values)
	if err != nil {
		return request{}, err
	}
	r := request{method: http.MethodGet, url: target, headers: headers}
	if path.post {
		r.method, r.contentType = http.MethodPost, formContentType
		r.body = []byte(s.encodePairs(pairs, "&"))
	} else {
		r.url = withQuery(target, s.encodePairs(pairs, path.separator), path.separator)
	}
	return r, nil
}

// searchPath fetches and extracts one path. loggedOut asks the caller to log
// in and repeat the request.
func (s *Site) searchPath(ctx context.Context, path *searchPath, values cardigann.SearchValues, fresh bool) ([]acquisition.Release, bool, error) {
	req, err := s.searchRequest(path, values)
	if err != nil {
		return nil, false, err
	}
	resp, err := s.send(ctx, req, maxBodyBytes)
	if err != nil {
		return nil, false, err
	}
	if resp.redirect() {
		// A redirect that is not followed means an ended session until a
		// fresh login shows otherwise.
		toLogin := s.isLoginURL(resp.location())
		if s.login != nil && (toLogin || !path.follow && !fresh) {
			return nil, true, authError()
		}
		if !path.follow {
			return nil, false, definitionError()
		}
		if resp, err = s.follow(ctx, req, resp, maxBodyBytes); err != nil {
			return nil, false, err
		}
	}
	if err := resp.statusError(); err != nil {
		denied := resp.status == http.StatusUnauthorized || resp.status == http.StatusForbidden
		return nil, s.login != nil && denied, err
	}
	text := strings.TrimPrefix(s.charset.decode(string(resp.body)), "\ufeff")
	var body json.RawMessage
	loggedOut := false
	if path.json {
		if path.noResultsText != "" && strings.Contains(text, path.noResultsText) {
			return nil, false, nil
		}
		body = json.RawMessage(text)
	} else {
		page, ok := parseHTMLBounded(text)
		if !ok {
			return nil, false, definitionError()
		}
		if s.login != nil && s.login.testSelector != "" {
			present, err := s.selects(page, s.login.testSelector, values)
			if err != nil {
				return nil, false, err
			}
			loggedOut = !present
		}
		if loggedOut && !fresh {
			return nil, true, authError()
		}
		if matched, err := s.matchesError(page, s.search.errors, values); err != nil {
			return nil, false, err
		} else if matched {
			return nil, false, transientError()
		}
		if body, err = json.Marshal(text); err != nil {
			return nil, false, definitionError()
		}
	}
	now := values.Today
	releases, kind := path.extractor.extract(body, responsePage{
		base: resp.url, values: values, now: newClock(&now), categories: s.categories.ids, magnets: true,
	})
	// Some search pages never show the login test element, so after a fresh
	// login only an empty page with a password prompt counts as logged out.
	if loggedOut && (kind != "" || len(releases) == 0) && hasPasswordInput(text) {
		return nil, false, authError()
	}
	if kind != "" {
		return nil, false, definitionError()
	}
	return releases, false, nil
}

func hasPasswordInput(text string) bool {
	page, ok := parseHTMLBounded(text)
	selector, compiled := compileCSS(`input[type="password"]`)
	if !ok || !compiled {
		return false
	}
	n, err := (&cssMatcher{}).queryFirst(page, selector)
	return err == nil && n != nil
}
