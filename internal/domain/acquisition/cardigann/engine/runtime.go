package engine

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v4"
	"golang.org/x/text/encoding/htmlindex"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/cardigann"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/cardigann/feed"
)

// ErrUnsupported marks a definition construct the runtime cannot execute.
// Callers classify it as a definition error (ACQ-032).
var ErrUnsupported = errors.New("cardigann: unsupported definition construct")

// DefinitionError carries the fixed failure code of the extractor.
type DefinitionError struct {
	Code string
	Host string
}

func (e *DefinitionError) Error() string {
	if e.Host != "" {
		return "cardigann definition: " + e.Code + " (" + e.Host + ")"
	}
	return "cardigann definition: " + e.Code
}

func definitionError(code string) error { return &DefinitionError{Code: code} }

// Setting is one user setting a definition declares.
type Setting struct {
	Name    string `json:"name"`
	Type    string `json:"type"`
	Label   string `json:"label,omitempty"`
	Default string `json:"default,omitempty"`
	// Options lists the values of a select setting.
	Options []string `json:"options,omitempty"`
}

// Secret reports whether the setting holds a credential that must never be
// echoed (ACQ-115 redaction).
func (s Setting) Secret() bool {
	switch s.Type {
	case "password":
		return true
	}
	switch strings.ToLower(s.Name) {
	case "password", "cookie", "apikey", "passkey", "pid", "rsskey", "token", "2fa", "alt2fatoken":
		return true
	}
	return false
}

// Definition is a parsed v11 definition ready to run.
type Definition struct {
	root, search, login, download *yaml.Node
	ID                            string
	Links                         []string
	Settings                      []Setting
	encoding                      string
	caps                          acquisition.Caps
	siteCategories                map[string][]int // site id -> Newznab ids
	newznabCategories             map[int][]string // Newznab id -> site ids
	keywordFilters                []releaseFilter
	defaultCategories             []string         // site ids marked default
	categoryDescs                 map[string][]int // lowercased desc -> Newznab ids
	public                        bool
	requestDelay                  time.Duration
}

// maxRequestDelay bounds a definition's requestDelay.
const maxRequestDelay = 5 * time.Minute

// Private reports a tracker whose definition declares restricted membership.
func (d *Definition) Private() bool {
	switch strings.ToLower(stringValue(field(d.root, "type"))) {
	case "private", "semi-private", "semiprivate":
		return true
	default:
		return false
	}
}

// RequestDelay is the definition's minimum spacing between requests to the
// site (requestDelay), or zero.
func (d *Definition) RequestDelay() time.Duration { return d.requestDelay }

// Parse decodes and checks a definition body. It applies the same file
// validation as the definition store, so only stored-valid bodies run.
func Parse(name string, body []byte) (*Definition, error) {
	if result := feed.Validate(name, body); !result.Valid {
		return nil, definitionError("invalid-" + strings.Join(result.Errors, ","))
	}
	var doc yaml.Node
	if err := yaml.NewDecoder(bytes.NewReader(body)).Decode(&doc); err != nil || len(doc.Content) != 1 {
		return nil, definitionError("yaml")
	}
	root := doc.Content[0]
	d := &Definition{
		root: root, search: field(root, "search"), login: field(root, "login"), download: field(root, "download"),
		ID: strings.TrimSuffix(name, ".yml"), encoding: stringValue(field(root, "encoding")),
		siteCategories: map[string][]int{}, newznabCategories: map[int][]string{}, categoryDescs: map[string][]int{},
		public: strings.EqualFold(stringValue(field(root, "type")), "public"),
	}
	if delay := field(root, "requestDelay"); delay != nil {
		var seconds float64
		if delay.Decode(&seconds) == nil && seconds > 0 {
			d.requestDelay = time.Duration(min(seconds, maxRequestDelay.Seconds()) * float64(time.Second))
		}
	}
	for _, link := range field(root, "links").Content {
		if u, err := url.Parse(link.Value); err == nil && isHTTP(u) {
			d.Links = append(d.Links, link.Value)
		}
	}
	if err := d.parseCaps(field(root, "caps")); err != nil {
		return nil, err
	}
	if settings := field(root, "settings"); settings != nil && settings.Kind == yaml.SequenceNode {
		for _, s := range settings.Content {
			setting := Setting{Name: stringValue(field(s, "name")), Type: stringValue(field(s, "type")),
				Label: stringValue(field(s, "label")), Default: scalarString(field(s, "default"))}
			if options := field(s, "options"); options != nil && options.Kind == yaml.MappingNode {
				for i := 0; i+1 < len(options.Content); i += 2 {
					setting.Options = append(setting.Options, options.Content[i].Value)
				}
			}
			if setting.Name != "" {
				d.Settings = append(d.Settings, setting)
			}
		}
	}
	if filters := field(d.search, "keywordsfilters"); filters != nil {
		var kind string
		if d.keywordFilters, kind = compileReleaseFilters(filters, maxReleaseFilters); kind != "" {
			return nil, definitionError(kind)
		}
	}
	return d, nil
}

func scalarString(n *yaml.Node) string {
	if n == nil || n.Kind != yaml.ScalarNode {
		return ""
	}
	return n.Value
}

// newznabNames are the standard Newznab/Torznab category names and ids that
// v11 categorymappings name in their `cat` key.
var newznabNames = map[string]int{
	"console": 1000, "console/nds": 1010, "console/psp": 1020, "console/wii": 1030, "console/xbox": 1040,
	"console/xbox 360": 1050, "console/wiiware": 1060, "console/xbox 360 dlc": 1070, "console/ps3": 1080,
	"console/other": 1090, "console/3ds": 1110, "console/ps vita": 1120, "console/wiiu": 1130,
	"console/xbox one": 1140, "console/ps4": 1180,
	"movies": 2000, "movies/foreign": 2010, "movies/other": 2020, "movies/sd": 2030, "movies/hd": 2040,
	"movies/uhd": 2045, "movies/bluray": 2050, "movies/3d": 2060, "movies/dvd": 2070, "movies/web-dl": 2080,
	"movies/x265": 2090,
	"audio":       3000, "audio/mp3": 3010, "audio/video": 3020, "audio/audiobook": 3030, "audio/lossless": 3040,
	"audio/other": 3050, "audio/foreign": 3060,
	"pc": 4000, "pc/0day": 4010, "pc/iso": 4020, "pc/mac": 4030, "pc/mobile-other": 4040, "pc/games": 4050,
	"pc/mobile-ios": 4060, "pc/mobile-android": 4070,
	"tv": 5000, "tv/web-dl": 5010, "tv/foreign": 5020, "tv/sd": 5030, "tv/hd": 5040, "tv/uhd": 5045,
	"tv/other": 5050, "tv/sport": 5060, "tv/anime": 5070, "tv/documentary": 5080, "tv/x265": 5090,
	"xxx": 6000, "xxx/dvd": 6010, "xxx/wmv": 6020, "xxx/xvid": 6030, "xxx/x264": 6040, "xxx/uhd": 6045,
	"xxx/pack": 6050, "xxx/imageset": 6060, "xxx/other": 6070, "xxx/sd": 6080, "xxx/web-dl": 6090,
	"books": 7000, "books/mags": 7010, "books/ebook": 7020, "books/comics": 7030, "books/technical": 7040,
	"books/other": 7050, "books/foreign": 7060,
	"other": 8000, "other/misc": 8010, "other/hashed": 8020,
}

func (d *Definition) parseCaps(caps *yaml.Node) error {
	d.caps = acquisition.Caps{Modes: map[string][]string{}, MaxPage: maxIndexerPage}
	parents := map[int]*acquisition.Category{}
	var order []int
	addCategory := func(id int, name string) {
		parentID := id / 1000 * 1000
		parent, ok := parents[parentID]
		if !ok {
			parent = &acquisition.Category{ID: parentID, Name: categoryName(parentID)}
			parents[parentID] = parent
			order = append(order, parentID)
		}
		if id != parentID && !slices.ContainsFunc(parent.Children, func(c acquisition.Category) bool { return c.ID == id }) {
			parent.Children = append(parent.Children, acquisition.Category{ID: id, Name: name})
		}
	}
	if mappings := field(caps, "categorymappings"); mappings != nil && mappings.Kind == yaml.SequenceNode {
		for _, m := range mappings.Content {
			site := scalarString(field(m, "id"))
			name := scalarString(field(m, "cat"))
			id, ok := newznabNames[strings.ToLower(name)]
			if site == "" || !ok {
				continue // unknown cat names are skipped, not fatal
			}
			d.siteCategories[site] = append(d.siteCategories[site], id)
			d.newznabCategories[id] = append(d.newznabCategories[id], site)
			addCategory(id, name)
			if desc := strings.ToLower(strings.TrimSpace(scalarString(field(m, "desc")))); desc != "" &&
				!slices.Contains(d.categoryDescs[desc], id) {
				d.categoryDescs[desc] = append(d.categoryDescs[desc], id)
			}
			if strings.EqualFold(scalarString(field(m, "default")), "true") {
				d.defaultCategories = append(d.defaultCategories, site)
			}
		}
	}
	if categories := field(caps, "categories"); categories != nil && categories.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(categories.Content); i += 2 {
			site, name := categories.Content[i].Value, categories.Content[i+1].Value
			if id, ok := newznabNames[strings.ToLower(name)]; ok {
				d.siteCategories[site] = append(d.siteCategories[site], id)
				d.newznabCategories[id] = append(d.newznabCategories[id], site)
				addCategory(id, name)
			}
		}
	}
	slices.Sort(order)
	for _, id := range order {
		d.caps.Categories = append(d.caps.Categories, *parents[id])
	}
	if modes := field(caps, "modes"); modes != nil && modes.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(modes.Content); i += 2 {
			name := strings.TrimSuffix(modes.Content[i].Value, "-search")
			var params []string
			for _, p := range modes.Content[i+1].Content {
				if p.Value != "" && p.Value != "rid" {
					params = append(params, p.Value)
				}
			}
			if name == "search" && len(params) == 0 {
				params = []string{"q"}
			}
			d.caps.Modes[name] = params
		}
	}
	if len(d.caps.Modes) == 0 {
		d.caps.Modes["search"] = []string{"q"}
	}
	return nil
}

func categoryName(id int) string {
	for name, value := range newznabNames {
		if value == id && !strings.Contains(name, "/") {
			return strings.ToUpper(name[:1]) + name[1:]
		}
	}
	return strconv.Itoa(id)
}

// maxIndexerPage is reported as the page size. Cardigann searches return one
// page, so a caller paging by this size makes exactly one request.
const maxIndexerPage = 1000

// Caps returns the capabilities derived from the definition (ACQ-072).
func (d *Definition) Caps() acquisition.Caps {
	caps := d.caps
	caps.Modes = maps.Clone(d.caps.Modes)
	caps.Categories = slices.Clone(d.caps.Categories)
	return caps
}

// Config merges user settings over definition defaults and adds sitelink.
// Checkbox settings render as "True" when set and empty otherwise, which is
// how .True and .False compare in the template language.
func (d *Definition) Config(base *url.URL, user map[string]string) map[string]string {
	config := map[string]string{"sitelink": base.String()}
	for _, s := range d.Settings {
		value, ok := user[s.Name]
		if !ok {
			value = s.Default
		}
		if s.Type == "checkbox" {
			if b, err := strconv.ParseBool(value); err == nil && b {
				value = "True"
			} else {
				value = ""
			}
		}
		config[s.Name] = value
	}
	return config
}

// Query is a search request in Newznab terms, as the acquisition planner
// builds it (t, q, imdbid, tmdbid, tvdbid, season, ep, year, cat).
type Query = url.Values

// values builds the template context for one query.
func (d *Definition) values(q Query, config map[string]string, now time.Time) (cardigann.SearchValues, error) {
	keywords := strings.TrimSpace(q.Get("q"))
	kind := q.Get("t")
	query := map[string]string{"Type": kind, "Q": keywords}
	switch kind {
	case "tvsearch":
		query["Type"] = "tvsearch"
		season, ep := q.Get("season"), q.Get("ep")
		query["Series"], query["Season"], query["Ep"] = keywords, season, ep
		if season != "" {
			if n, err := strconv.Atoi(season); err == nil {
				episode := fmt.Sprintf("S%02d", n)
				if e, err := strconv.Atoi(ep); err == nil {
					episode += fmt.Sprintf("E%02d", e)
				} else if ep != "" {
					episode += ep
				}
				keywords = strings.TrimSpace(keywords + " " + episode)
			}
		}
	case "movie":
		query["Type"] = "movie"
		query["Movie"] = keywords
	default:
		query["Type"] = "search"
	}
	if year := q.Get("year"); year != "" {
		query["Year"] = year
	}
	if imdb := q.Get("imdbid"); imdb != "" {
		short := strings.TrimPrefix(imdb, "tt")
		query["IMDBIDShort"], query["IMDBID"] = short, "tt"+short
	}
	for key, name := range map[string]string{"tmdbid": "TMDBID", "tvdbid": "TVDBID", "tvmazeid": "TVMazeID",
		"traktid": "TraktID", "doubanid": "DoubanID", "genre": "Genre"} {
		if v := q.Get(key); v != "" {
			query[name] = v
		}
	}
	query["Limit"], query["Offset"] = "100", "0"
	values := cardigann.SearchValues{Keywords: keywords, Query: query, Config: config, Today: now}
	var newznab []int
	for part := range strings.SplitSeq(q.Get("cat"), ",") {
		if id, err := strconv.Atoi(strings.TrimSpace(part)); err == nil {
			newznab = append(newznab, id)
		}
	}
	values.Categories = d.mapCategories(newznab)
	if len(values.Categories) == 0 {
		values.Categories = slices.Clone(d.defaultCategories)
	}
	query["Categories"] = strings.Join(values.Categories, ",")
	if len(d.keywordFilters) > 0 {
		filtered, err := applyFieldFilters(d.keywordFilters, values.Keywords, values, time.Now().Add(releaseFilterBudget), newClock(&now))
		if err != nil {
			return values, definitionError("keywordsfilters")
		}
		values.Keywords = filtered
	}
	return values, nil
}

// mapCategories maps Newznab ids to site ids. A parent id also selects its
// children's site ids, as Cardigann does.
func (d *Definition) mapCategories(ids []int) []string {
	var out []string
	add := func(sites []string) {
		for _, s := range sites {
			if !slices.Contains(out, s) {
				out = append(out, s)
			}
		}
	}
	for _, id := range ids {
		add(d.newznabCategories[id])
		if id%1000 == 0 {
			keys := slices.Sorted(maps.Keys(d.newznabCategories))
			for _, child := range keys {
				if child/1000*1000 == id && child != id {
					add(d.newznabCategories[child])
				}
			}
		}
	}
	return out
}

// SearchRequest is one rendered search path.
type SearchRequest struct {
	Path   int
	Method string
	URL    *url.URL
	Form   url.Values // POST body; nil for GET
	Header map[string]string
	format string
	values cardigann.SearchValues
	follow bool
}

func (d *Definition) searchPaths() []*yaml.Node {
	if paths := field(d.search, "paths"); paths != nil && paths.Kind == yaml.SequenceNode {
		return paths.Content
	}
	if path := field(d.search, "path"); path != nil {
		return []*yaml.Node{{Kind: yaml.MappingNode, Content: []*yaml.Node{
			{Kind: yaml.ScalarNode, Value: "path", Tag: "!!str"}, path}}}
	}
	return nil
}

// SearchRequests renders the search paths that apply to q (03-acquisition
// §3.2). A path with categories applies only when the query selects one of
// them; the query's own categories are otherwise passed unchanged.
func (d *Definition) SearchRequests(base *url.URL, q Query, config map[string]string, now time.Time) ([]SearchRequest, error) {
	values, err := d.values(q, config, now)
	if err != nil {
		return nil, err
	}
	paths := d.searchPaths()
	if paths == nil {
		return nil, definitionError("search-path")
	}
	headers, err := renderHeaders(field(d.search, "headers"), values)
	if err != nil {
		return nil, err
	}
	var out []SearchRequest
	for i, path := range paths {
		if cats := field(path, "categories"); cats != nil && cats.Kind == yaml.SequenceNode && len(values.Categories) > 0 {
			// A leading "!" negates the list.
			list := cats.Content
			negate := len(list) > 0 && list[0].Value == "!"
			if negate {
				list = list[1:]
			}
			match := false
			for _, c := range list {
				match = match || slices.Contains(values.Categories, c.Value)
			}
			if match == negate {
				continue
			}
		}
		format := responseFormat(path)
		if format == "" {
			return nil, definitionError("unsupported-response")
		}
		raw := field(path, "path")
		if !isString(raw) {
			return nil, definitionError("search-path")
		}
		rendered, err := renderPath(raw.Value, values, d.encoding)
		if err != nil {
			return nil, definitionError("path-" + templateError(err))
		}
		inputs := map[string]string{}
		if node := field(path, "inheritinputs"); node == nil || node.Value != "false" {
			if kind := renderInputs(inputs, field(d.search, "inputs"), values); kind != "" {
				return nil, definitionError(kind)
			}
		}
		if kind := renderInputs(inputs, field(path, "inputs"), values); kind != "" {
			return nil, definitionError(kind)
		}
		target, err := base.Parse(rendered)
		if err != nil || !isHTTP(target) {
			return nil, definitionError("search-url")
		}
		req := SearchRequest{Path: i, Method: strings.ToUpper(stringValue(field(path, "method"))), URL: target,
			Header: headers, format: format, values: values}
		if req.Method == "" {
			req.Method = "GET"
		}
		follow := field(path, "followredirect") // a YAML boolean, so not stringValue
		req.follow = follow == nil || strings.EqualFold(scalarString(follow), "true")
		form := url.Values{}
		rawQuery := ""
		allowEmpty := strings.EqualFold(scalarString(field(d.search, "allowEmptyInputs")), "true")
		for _, key := range slices.Sorted(maps.Keys(inputs)) {
			if key == "$raw" {
				rawQuery = d.encodeRaw(inputs[key])
				continue
			}
			if !allowEmpty && strings.TrimSpace(inputs[key]) == "" {
				continue
			}
			form.Set(key, d.encode(inputs[key]))
		}
		if req.Method == "POST" {
			req.Form = form
		} else {
			query := target.Query()
			for k, v := range form {
				query[k] = v
			}
			target.RawQuery = query.Encode()
			if rawQuery != "" {
				if target.RawQuery != "" {
					target.RawQuery += "&"
				}
				target.RawQuery += rawQuery
			}
		}
		out = append(out, req)
	}
	return out, nil
}

func renderHeaders(node *yaml.Node, values cardigann.SearchValues) (map[string]string, error) {
	if node == nil || node.Kind != yaml.MappingNode {
		return nil, nil
	}
	out := map[string]string{}
	for i := 0; i+1 < len(node.Content); i += 2 {
		value := node.Content[i+1]
		if value.Kind == yaml.SequenceNode && len(value.Content) > 0 {
			value = value.Content[0]
		}
		rendered, err := renderText(value.Value, values)
		if err != nil {
			return nil, definitionError("header-" + templateError(err))
		}
		out[node.Content[i].Value] = rendered
	}
	return out, nil
}

// encodeRaw escapes each key=value pair of a rendered $raw input.
func (d *Definition) encodeRaw(raw string) string {
	var out []string
	for part := range strings.SplitSeq(raw, "&") {
		key, value, _ := strings.Cut(part, "=")
		if key != "" {
			out = append(out, url.QueryEscape(d.encode(key))+"="+url.QueryEscape(d.encode(value)))
		}
	}
	return strings.Join(out, "&")
}

// encode converts request text to the site encoding.
func (d *Definition) encode(s string) string { return encodeText(d.encoding, s) }

// encodeText converts text to the named encoding. Text the encoding cannot
// represent is sent as UTF-8.
func encodeText(encoding, s string) string {
	if e, err := htmlindex.Get(encoding); err == nil {
		if out, err := e.NewEncoder().String(s); err == nil {
			return out
		}
	}
	return s
}

// decode converts a page in the site encoding to UTF-8.
func (d *Definition) decode(body []byte) []byte {
	if e, err := htmlindex.Get(d.encoding); err == nil {
		if out, err := e.NewDecoder().Bytes(body); err == nil {
			return out
		}
	}
	return body
}

// Releases extracts the releases of one search response.
func (d *Definition) Releases(req SearchRequest, responseURL string, body []byte, now time.Time) ([]acquisition.Release, error) {
	if req.format == "xml" {
		body = d.decodeXML(body)
	} else {
		body = d.decode(body)
	}
	var raw json.RawMessage
	if req.format != "json" {
		text, err := json.Marshal(string(body))
		if err != nil {
			return nil, definitionError("response-html")
		}
		raw = text
	} else {
		raw = body
	}
	c := goldenCase{PathIndex: req.Path, Values: req.values, ResponseURL: responseURL, Body: raw, Now: &now,
		encoding: d.encoding, categories: d.siteCategories, categoryDescs: d.categoryDescs,
		publicMagnets: d.public}
	releases, kind := extractReleases(d.search, c, req.format)
	if kind != "" {
		return nil, definitionError(kind)
	}
	return releases, nil
}

func readLimited(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, definitionError("response-limit")
	}
	return data, nil
}
