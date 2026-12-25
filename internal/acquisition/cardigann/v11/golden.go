package v11

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/acquisition"
	"github.com/gpdl49/bonnyread/internal/acquisition/cardigann"
	"github.com/gpdl49/bonnyread/internal/dotnetregex"
	"github.com/gpdl49/bonnyread/internal/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/store/model"
	"golang.org/x/net/html"
	"gopkg.in/yaml.v3"
)

type goldenManifest struct {
	Tree        string
	Definitions map[string][]goldenCase
}

type goldenCase struct {
	PathIndex   int
	Values      cardigann.SearchValues
	ResponseURL string
	Body        json.RawMessage
	// Now is the deterministic clock for relative dates, in RFC 3339. A case
	// that reads the current time without it fails with date-clock.
	Now          *time.Time `json:",omitempty"`
	WantPath     *string
	WantInputs   map[string]string
	WantReleases []acquisition.Release
}

type fixtureResult struct {
	Cases, Passed int
	Failures      []fixtureFailure      `json:",omitempty"`
	Render        *recordedRenderResult `json:",omitempty"` // recorded mode only
}

type fixtureFailure struct {
	Case int // 1-based, or zero when no case exists.
	Kind string
}

func loadCases(path string) (*goldenManifest, error) {
	const maxManifestBytes = 16 << 20
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxManifestBytes+1))
	if err != nil || len(data) > maxManifestBytes {
		return nil, errors.New("cannot read golden manifest within byte limit")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var manifest goldenManifest
	if dec.Decode(&manifest) != nil || dec.Decode(new(any)) != io.EOF || len(manifest.Definitions) == 0 {
		return nil, errors.New("expected one golden manifest with definition cases")
	}
	return &manifest, nil
}

func runCases(root *yaml.Node, cases []goldenCase) *fixtureResult {
	r := &fixtureResult{Cases: len(cases)}
	if len(cases) == 0 {
		r.Failures = []fixtureFailure{{Kind: "missing-fixture"}}
	}
	for i, c := range cases {
		if kind := checkCase(root, c); kind != "" {
			r.Failures = append(r.Failures, fixtureFailure{i + 1, kind})
		} else {
			r.Passed++
		}
	}
	return r
}

func checkCase(root *yaml.Node, c goldenCase) string {
	if c.WantPath == nil || c.WantInputs == nil || c.WantReleases == nil {
		return "missing-expectation"
	}
	search := field(root, "search")
	paths := field(search, "paths")
	if paths == nil || paths.Kind != yaml.SequenceNode || c.PathIndex < 0 || c.PathIndex >= len(paths.Content) {
		return "search-path"
	}
	path := paths.Content[c.PathIndex]
	format := responseFormat(path)
	if format == "" {
		return "unsupported-response"
	}
	rawPath := field(path, "path")
	if !isString(rawPath) {
		return "search-path"
	}
	renderedPath, err := renderText(rawPath.Value, c.Values)
	if err != nil {
		return "path-" + templateError(err)
	}
	if renderedPath != *c.WantPath {
		return "path-mismatch"
	}
	inputs := map[string]string{}
	if node := field(path, "inheritinputs"); node == nil || node.Value != "false" {
		if kind := renderInputs(inputs, field(search, "inputs"), c.Values); kind != "" {
			return kind
		}
	}
	if kind := renderInputs(inputs, field(path, "inputs"), c.Values); kind != "" {
		return kind
	}
	if !maps.Equal(inputs, c.WantInputs) {
		return "inputs-mismatch"
	}
	releases, kind := extractReleases(search, c, format)
	if kind != "" {
		return kind
	}
	if !reflect.DeepEqual(releases, c.WantReleases) {
		return "releases-mismatch"
	}
	return ""
}

func isString(node *yaml.Node) bool {
	return node != nil && node.Kind == yaml.ScalarNode && node.ShortTag() == "!!str"
}

func stringValue(node *yaml.Node) string {
	if !isString(node) {
		return ""
	}
	return node.Value
}

func renderText(s string, values cardigann.SearchValues) (string, error) {
	t, err := cardigann.Compile(s)
	if err != nil {
		return "", err
	}
	return t.Render(values)
}

func renderInputs(out map[string]string, inputs *yaml.Node, values cardigann.SearchValues) string {
	if inputs == nil {
		return ""
	}
	if inputs.Kind != yaml.MappingNode {
		return "unsupported-input"
	}
	seen := map[string]bool{}
	for i := 0; i < len(inputs.Content); i += 2 {
		key, value := inputs.Content[i], inputs.Content[i+1]
		if !isString(key) || strings.Contains(key.Value, "{{") || !inputScalar(value) || seen[key.Value] {
			return "unsupported-input"
		}
		seen[key.Value] = true
		rendered, err := renderText(value.Value, values)
		if err != nil {
			return "input-" + templateError(err)
		}
		out[key.Value] = rendered
	}
	return ""
}

// inputScalar reports whether an input value is a string, number or boolean
// scalar. Prowlarr reads inputs as Dictionary<string, string>, so YamlDotNet
// keeps the scalar's source text; yaml.v3 also keeps it in Value.
func inputScalar(node *yaml.Node) bool {
	if node == nil || node.Kind != yaml.ScalarNode {
		return false
	}
	switch node.ShortTag() {
	case "!!str", "!!int", "!!float", "!!bool":
		return true
	}
	return false
}

// responseFormat returns "json" or "html" for a search path, or empty text
// for an unsupported response block. A v11 path without a response block is
// parsed as HTML; the schema allows only json and xml as explicit types.
func responseFormat(path *yaml.Node) string {
	response := field(path, "response")
	if response == nil {
		return "html"
	}
	if onlyKeys(response, "type") && stringValue(field(response, "type")) == "json" {
		return "json"
	}
	return ""
}

func extractReleases(search *yaml.Node, c goldenCase, format string) ([]acquisition.Release, string) {
	compiled, kind := compileSearch(search, format)
	if kind != "" {
		return nil, kind
	}
	base, err := url.Parse(c.ResponseURL)
	if err != nil || !isHTTP(base) {
		return nil, "response-url"
	}
	if len(c.Body) > maxBodyBytes {
		return nil, "response-limit"
	}
	return compiled.extract(c.Body, responsePage{base: base, values: c.Values, now: newClock(c.Now)})
}

const maxBodyBytes = 1 << 20

// searchExtractor is the compiled rows and fields of a search block for one
// response format. Its filters cache state, so it is not safe for concurrent
// use.
type searchExtractor struct {
	html   bool
	rows   rowsBlock
	fields []releaseField
}

func compileSearch(search *yaml.Node, format string) (searchExtractor, string) {
	var s searchExtractor
	if field(search, "preprocessingfilters") != nil {
		return s, "unsupported-preprocessing"
	}
	s.html = format == "html"
	rows, kind := compileRows(field(search, "rows"), s.html)
	if kind != "" {
		return s, kind
	}
	fields := field(search, "fields")
	if fields == nil || fields.Kind != yaml.MappingNode {
		return s, "unsupported-fields"
	}
	s.rows = rows
	s.fields, kind = compileFields(fields, s.html, maxReleaseFilters-rows.filters)
	return s, kind
}

// responsePage is the context of one response. categories and magnets are
// set only by the runtime: categories maps the category field's tracker key,
// and magnets accepts a magnet URI as a download.
type responsePage struct {
	base       *url.URL
	values     cardigann.SearchValues
	now        clock
	categories func(string) []int
	magnets    bool
}

// extract returns the Releases of one response body. An HTML body is passed as
// a JSON string and a JSON body raw.
func (s searchExtractor) extract(body json.RawMessage, p responsePage) ([]acquisition.Release, string) {
	filterDeadline := time.Now().Add(releaseFilterBudget)
	now := p.now
	var source responseRows
	var kind string
	if s.html {
		source, kind = parseHTMLRows(body, s.rows)
	} else {
		source, kind = parseJSONRows(body, s.rows, p.values, filterDeadline, now)
	}
	if kind != "" {
		return nil, kind
	}
	terms, andmatch := andmatchTerms(s.rows.andmatch, p.values)
	releases := make([]acquisition.Release, 0, source.count())
rowsLoop:
	for row := range source.count() {
		values := p.values
		values.Result = make(map[string]string, len(s.fields)+len(p.values.Result))
		maps.Copy(values.Result, p.values.Result)
		extracted := map[string]string{}
		typed := typedFields{base: p.base}
		for _, f := range s.fields {
			result, present, kind := rawField(source, row, f, values)
			if kind != "" {
				return nil, kind
			}
			result, present, fate, kind := finishField(f, result, present, values, filterDeadline, now)
			if kind == "" && fate == fieldKept && present {
				result, present, fate, kind = typed.convert(f, result, now)
			}
			if kind != "" {
				return nil, kind
			}
			switch {
			case fate == fieldDropsRow, fate == fieldThrows && s.html:
				// Cardigann skips an HTML row whose required field throws.
				continue rowsLoop
			case fate == fieldThrows:
				// A required JSON field that throws fails the response.
				return nil, "invalid-field"
			}
			if !present {
				// An unset field renders empty through .Result, as in
				// Cardigann.
				continue
			}
			extracted[f.name], values.Result[f.name] = result, result
		}
		if s.html && (strings.TrimSpace(extracted["title"]) == "" || strings.TrimSpace(extracted["download"]) == "") {
			// HTML rows without a title or download value are not Releases.
			continue
		}
		category, hasCategory := extracted["category"]
		if p.categories != nil {
			// The runtime maps the tracker's own category key itself.
			delete(extracted, "category")
		}
		release, ok := toRelease(p.base, extracted, typed, p.magnets)
		if ok && p.categories != nil && hasCategory {
			release.Categories = p.categories(category)
		}
		if !ok {
			return nil, "invalid-release"
		}
		if andmatch && !matchesTerms(release.Title, terms) {
			continue
		}
		releases = append(releases, release)
	}
	return releases, ""
}

// rawField returns the value of one field before filters: the rendered text
// template, or the selected value or case output. present is false when the
// field is unset.
func rawField(source responseRows, row int, f releaseField, values cardigann.SearchValues) (string, bool, string) {
	if f.text != nil {
		result, err := f.text.Render(values)
		if err != nil {
			return "", false, "field-" + templateError(err)
		}
		return result, true, ""
	}
	return source.value(row, f, values)
}

// fieldFate reports what a field does to its row.
type fieldFate int

const (
	fieldKept fieldFate = iota
	// fieldDropsRow: the row is not a Release.
	fieldDropsRow
	// fieldThrows: a required field failed as a Cardigann exception, which
	// skips an HTML row and fails a JSON response.
	fieldThrows
)

// failField returns the outcome of a field whose filter or conversion threw:
// an optional field is unset without its default, as in Cardigann.
func failField(f releaseField, fate fieldFate) (string, bool, fieldFate, string) {
	if f.optional {
		return "", false, fieldKept, ""
	}
	return "", false, fate, ""
}

// dateError maps a date or size error to its fixed code, or to a field
// failure.
func dateError(f releaseField, err error) (string, bool, fieldFate, string) {
	if kind, ok := isFilterTemplateError(err); ok {
		return "", false, fieldKept, kind
	}
	switch {
	case errors.Is(err, errDateInvalid), errors.Is(err, errSizeInvalid), errors.Is(err, errFilterThrows):
		return failField(f, fieldThrows)
	case errors.Is(err, errConversionThrows):
		return failField(f, fieldThrows)
	case errors.Is(err, errNumberUnsupported):
		return "", false, fieldKept, "unsupported-number"
	case errors.Is(err, errPosterUnsupported):
		return "", false, fieldKept, "unsupported-poster"
	case errors.Is(err, errQueryUnsupported):
		return "", false, fieldKept, "unsupported-querystring"
	case errors.Is(err, errDateUnsupported):
		return "", false, fieldKept, "unsupported-date"
	case errors.Is(err, errSizeUnsupported):
		return "", false, fieldKept, "unsupported-size"
	case errors.Is(err, errDateClock):
		return "", false, fieldKept, "date-clock"
	}
	return "", false, fieldKept, filterRegexError(err)
}

// finishField applies the field's filters and then its optional and default
// modifiers.
func finishField(f releaseField, result string, present bool, values cardigann.SearchValues, deadline time.Time, now clock) (string, bool, fieldFate, string) {
	if present {
		var err error
		result, err = applyFieldFilters(f.filters, result, values, deadline, now)
		if errors.Is(err, dotnetregex.ErrTimeout) {
			// A timeout fails the field. Cardigann leaves an optional field
			// unset without its default; a required field drops the row.
			return failField(f, fieldDropsRow)
		}
		if err != nil {
			return dateError(f, err)
		}
	}
	if f.optional && (!present || strings.TrimSpace(result) == "") {
		// The default is rendered but not filtered, and a blank default
		// leaves the field unset.
		if f.fallback == nil {
			return "", false, fieldKept, ""
		}
		fallback, err := f.fallback.Render(values)
		if err != nil {
			return "", false, fieldKept, "field-" + templateError(err)
		}
		if strings.TrimSpace(fallback) == "" {
			return "", false, fieldKept, ""
		}
		return fallback, true, fieldKept, ""
	}
	if present && len(f.filters) > 0 && (f.name == "title" || f.name == "download") && strings.TrimSpace(result) == "" {
		return "", false, fieldDropsRow, ""
	}
	return result, present, fieldKept, ""
}

// typedFields holds the size and date fields as Prowlarr's ParseFields
// converts them.
type typedFields struct {
	size *int64
	date *time.Time
	// attributes holds the other converted ParseFields values under their
	// Release attribute names; base resolves poster URLs.
	attributes map[string]string
	base       *url.URL
}

// convert parses the size and date fields after their filters and default,
// as ParseFields does, and returns the text that .Result then holds: the
// byte count, or the date in Prowlarr's RFC 1123 pattern.
func (t *typedFields) convert(f releaseField, result string, now clock) (string, bool, fieldFate, string) {
	switch f.name {
	case "size":
		n, err := parseBytes(result)
		if err != nil {
			return dateError(f, err)
		}
		t.size = &n
		return strconv.FormatInt(n, 10), true, fieldKept, ""
	case "date":
		d, err := fromUnknown(result, now)
		if err != nil {
			return dateError(f, err)
		}
		t.date = &d
		return formatRFC1123Z(d), true, fieldKept, ""
	}
	if _, ok := releaseFieldKinds[f.name]; !ok {
		return result, true, fieldKept, ""
	}
	converted, err := t.convertReleaseField(f.name, result)
	if err != nil {
		return dateError(f, err)
	}
	return converted, true, fieldKept, ""
}

// responseRows yields the selected rows of one response and the raw value of
// a selector field in a row. present is false when the field is unset; kind
// is a fixed failure code.
type responseRows interface {
	count() int
	value(row int, f releaseField, values cardigann.SearchValues) (result string, present bool, kind string)
}

const maxResponseRows = 1024

// jsonRow is one JSON row. sel is the object that field selectors read,
// which differs from the rows array element only under rows.attribute; a
// field selector starting with .. reads the element itself, as Cardigann's
// parent selector does.
type jsonRow struct {
	element, sel map[string]any
}

type jsonRows []jsonRow

func parseJSONRows(body json.RawMessage, rows rowsBlock, values cardigann.SearchValues, deadline time.Time, now clock) (responseRows, string) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var doc any
	if dec.Decode(&doc) != nil || dec.Decode(new(any)) != io.EOF {
		return nil, "response-json"
	}
	selector, ok := rows.jsonSelector(values)
	if !ok {
		return nil, "unsupported-rows"
	}
	if rows.count != nil && countBelowOne(doc, *rows.count, values, deadline, now) {
		return jsonRows{}, ""
	}
	selected := selectJSON(doc, selector.path)
	if selected == nil && rows.missingNoResults {
		return jsonRows{}, ""
	}
	list, ok := selected.([]any)
	if !ok {
		return nil, "rows-missing"
	}
	if len(list) > maxResponseRows {
		return nil, "response-limit"
	}
	result := make(jsonRows, 0, len(list))
	for _, item := range list {
		element, ok := item.(map[string]any)
		if !ok {
			return nil, "invalid-row"
		}
		keep, kind := matchJSONFilters(element, selector.filters)
		if kind != "" {
			return nil, kind
		}
		if !keep {
			continue
		}
		if rows.attribute == nil && !rows.multiple {
			result = append(result, jsonRow{element, element})
			continue
		}
		if result, kind = appendJSONRows(result, element, rows); kind != "" {
			return nil, kind
		}
	}
	return result, ""
}

// appendJSONRows expands one rows array element as Prowlarr's CardigannParser
// does for rows.attribute and rows.multiple. A missing attribute skips the
// element under missingAttributeEqualsNoResults and otherwise fails the
// response; a JSON null attribute is present and is not skipped. Without
// multiple the selection must be an object. With multiple it must be an array
// of objects or an empty object, as JContainer.Values<JObject>() converts each
// child. A null array item becomes a null row in Prowlarr, which this subset
// does not model.
func appendJSONRows(result jsonRows, element map[string]any, rows rowsBlock) (jsonRows, string) {
	sel := any(element)
	if rows.attribute != nil {
		var found bool
		if sel, found = lookupJSON(element, rows.attribute); !found {
			if rows.missingNoResults {
				return result, ""
			}
			return nil, "rows-attribute"
		}
	}
	if !rows.multiple {
		switch v := sel.(type) {
		case map[string]any:
			return append(result, jsonRow{element, v}), ""
		case nil:
			return nil, "unsupported-json-row"
		}
		return nil, "invalid-row"
	}
	switch v := sel.(type) {
	case map[string]any:
		if len(v) == 0 {
			return result, ""
		}
	case []any:
		for _, item := range v {
			switch object := item.(type) {
			case map[string]any:
				if len(result) == maxResponseRows {
					return nil, "response-limit"
				}
				result = append(result, jsonRow{element, object})
			case nil:
				return nil, "unsupported-json-row"
			default:
				return nil, "invalid-row"
			}
		}
		return result, ""
	}
	return nil, "invalid-row"
}

func (r jsonRows) count() int { return len(r) }

func (r jsonRows) value(row int, f releaseField, values cardigann.SearchValues) (string, bool, string) {
	if f.parent {
		return jsonField(r[row].element, f, values)
	}
	return jsonField(r[row].sel, f, values)
}

// jsonField selects a JSON field value. A missing or null value is unset for
// an optional field and fails a required one, which in Cardigann fails the
// whole response. A case block compares the untrimmed value, or matches *,
// and its output replaces the value.
func jsonField(node any, f releaseField, values cardigann.SearchValues) (string, bool, string) {
	var result string
	present := false
	if f.path != nil {
		selected := selectJSON(node, f.path)
		if selected != nil && f.where != nil {
			// A failed pseudo-selector leaves the selection unmatched.
			keep, kind := matchJSONFilters(selected, f.where)
			if kind != "" {
				return "", false, kind
			}
			if !keep {
				selected = nil
			}
		}
		if selected == nil {
			if !f.optional {
				return "", false, "invalid-field"
			}
		} else {
			var kind string
			if list, ok := selected.([]any); ok {
				result, kind = joinJSONArray(list)
			} else if text, ok := scalarText(selected); ok {
				result = text
			} else {
				kind = "invalid-field"
			}
			if kind != "" {
				return "", false, kind
			}
			present = true
		}
	}
	if f.cases != nil {
		matched := false
		for _, c := range f.cases {
			if c.key == "*" || present && c.key == result {
				rendered, err := c.value.Render(values)
				if err != nil {
					return "", false, "field-" + templateError(err)
				}
				result, present, matched = rendered, true, true
				break
			}
		}
		if !matched {
			if !f.optional {
				return "", false, "invalid-field"
			}
			return "", false, ""
		}
	}
	if !present {
		return "", false, ""
	}
	if len(result) > maxFilterValueBytes {
		return "", false, "response-limit"
	}
	return strings.TrimSpace(result), true, ""
}

type htmlRows struct {
	matcher *cssMatcher
	rows    []*html.Node
}

// parseHTMLRows decodes an HTML fixture body, which the case supplies as a
// JSON string, selects its rows and merges each row with the following
// rows.after rows.
func parseHTMLRows(body json.RawMessage, rows rowsBlock) (responseRows, string) {
	var text string
	dec := json.NewDecoder(bytes.NewReader(body))
	if dec.Decode(&text) != nil || dec.Decode(new(any)) != io.EOF {
		return nil, "response-html"
	}
	selector, ok := compileCSS(rows.selector)
	if !ok {
		return nil, "unsupported-selector"
	}
	doc, ok := parseHTMLBounded(text)
	if !ok {
		return nil, "response-limit"
	}
	r := htmlRows{matcher: &cssMatcher{}}
	var err error
	if r.rows, err = r.matcher.queryAll(doc, selector, maxResponseRows); err != nil {
		if len(r.rows) == maxResponseRows {
			return nil, "response-limit"
		}
		return nil, "selector-limit"
	}
	if rows.after > 0 {
		if r.rows, ok = mergeAfter(r.rows, rows.after); !ok {
			return nil, "rows-after"
		}
	}
	return r, ""
}

func (r htmlRows) count() int { return len(r.rows) }

// value follows Cardigann's HTML selector block: the row itself when it
// matches the selector, otherwise its first matching descendant; then remove
// matching descendants, which persists for later fields of the row; then the
// first case whose selector matches the selection or a descendant, or the
// attribute, or the text content, trimmed of white space. A selector, case or
// attribute that does not match leaves the field unset.
func (r htmlRows) value(row int, f releaseField, values cardigann.SearchValues) (string, bool, string) {
	selection := r.rows[row]
	if f.css != nil {
		ok, err := r.matcher.matches(selection, f.css)
		if err == nil && !ok {
			selection, err = r.matcher.queryFirst(selection, f.css)
		}
		if err != nil {
			return "", false, "selector-limit"
		}
		if selection == nil {
			return "", false, ""
		}
	}
	if f.remove != nil {
		removed, err := r.matcher.queryAll(selection, f.remove, maxHTMLNodes)
		if err != nil {
			return "", false, "selector-limit"
		}
		for _, n := range removed {
			n.Parent.RemoveChild(n)
		}
	}
	var result string
	switch {
	case f.cases != nil:
		matched := false
		for _, c := range f.cases {
			ok, err := r.matcher.matches(selection, c.css)
			if err == nil && !ok {
				var n *html.Node
				n, err = r.matcher.queryFirst(selection, c.css)
				ok = n != nil
			}
			if err != nil {
				return "", false, "selector-limit"
			}
			if ok {
				if result, err = c.value.Render(values); err != nil {
					return "", false, "field-" + templateError(err)
				}
				matched = true
				break
			}
		}
		if !matched {
			return "", false, ""
		}
	case f.attribute != "":
		var ok bool
		if result, ok = attribute(selection, f.attribute); !ok {
			return "", false, ""
		}
	default:
		var err error
		if result, err = r.matcher.textContent(selection); err != nil {
			return "", false, "selector-limit"
		}
	}
	if len(result) > maxFilterValueBytes {
		return "", false, "response-limit"
	}
	return strings.TrimSpace(result), true, ""
}

type releaseField struct {
	name string
	path []string // JSON selector
	// where holds the pseudo-selectors of a JSON selector.
	where []jsonFilter
	// parent marks a JSON selector starting with .., which reads the rows
	// array element instead of the rows.attribute selection.
	parent  bool
	text    *cardigann.Template
	filters []releaseFilter
	// Selector modifiers. fallback is the default template, used only when
	// the field is optional.
	optional bool
	fallback *cardigann.Template
	cases    []fieldCase
	// HTML selector block. A nil css selects the row itself.
	css, remove cssSelector
	attribute   string
}

// fieldCase is one entry of a case block in YAML order. HTML keys are
// selectors; JSON keys are literal values or *.
type fieldCase struct {
	key   string
	css   cssSelector
	value cardigann.Template
}

const maxFieldCases = 64

func compileFields(fields *yaml.Node, isHTML bool, remainingFilters int) ([]releaseField, string) {
	var result []releaseField
	seen := map[string]bool{}
	for i := 0; i < len(fields.Content); i += 2 {
		key, value := fields.Content[i], fields.Content[i+1]
		if !isString(key) || seen[key.Value] {
			return nil, "unsupported-fields"
		}
		// Names outside ParseFields provide intermediate .Result bindings.
		if kind := fieldNameKind(key.Value); kind != "" {
			return nil, kind
		}
		seen[key.Value] = true
		f, n, kind := compileField(key.Value, value, isHTML, remainingFilters)
		if kind != "" {
			return nil, kind
		}
		remainingFilters -= n
		result = append(result, f)
	}
	return result, ""
}

// compileField compiles one selector block and reports the number of filters
// it uses.
func compileField(name string, value *yaml.Node, isHTML bool, remainingFilters int) (releaseField, int, string) {
	keys := []string{"selector", "text", "filters", "optional", "default", "case"}
	if isHTML {
		keys = append(keys, "attribute", "remove")
	}
	if !onlyKeys(value, keys...) {
		return releaseField{}, 0, "unsupported-field"
	}
	selector, text := field(value, "selector"), field(value, "text")
	attribute, remove := field(value, "attribute"), field(value, "remove")
	caseNode := field(value, "case")
	if text != nil && (selector != nil || attribute != nil || remove != nil || caseNode != nil) ||
		text == nil && selector == nil && caseNode == nil && !isHTML {
		return releaseField{}, 0, "unsupported-field"
	}
	filters, kind := compileReleaseFilters(field(value, "filters"), remainingFilters)
	if kind != "" {
		return releaseField{}, 0, kind
	}
	f := releaseField{name: name, filters: filters}
	if kind := compileModifiers(&f, value, isHTML); kind != "" {
		return releaseField{}, 0, kind
	}
	// CardigannBase.OptionalFields are optional without optional: true.
	f.optional = f.optional || slices.Contains(implicitOptionalFields, name)
	if text != nil {
		tmpl, kind := compileScalarTemplate(text)
		if kind != "" {
			return releaseField{}, 0, kind
		}
		f.text = &tmpl
	} else if isHTML {
		if kind := compileHTMLField(&f, selector, attribute, remove); kind != "" {
			return releaseField{}, 0, kind
		}
	} else if selector != nil {
		compiled, parent, ok := compileFieldSelector(stringValue(selector))
		f.path, f.where, f.parent = compiled.path, compiled.filters, parent
		if !ok {
			return releaseField{}, 0, "unsupported-field"
		}
	}
	return f, len(filters), ""
}

// compileModifiers compiles the optional, default and case modifiers of a
// selector block.
func compileModifiers(f *releaseField, value *yaml.Node, isHTML bool) string {
	if node := field(value, "optional"); node != nil {
		if node.Kind != yaml.ScalarNode || node.ShortTag() != "!!bool" || node.Decode(&f.optional) != nil {
			return "unsupported-field"
		}
	}
	if node := field(value, "default"); node != nil {
		tmpl, kind := compileScalarTemplate(node)
		if kind != "" {
			return kind
		}
		f.fallback = &tmpl
	}
	node := field(value, "case")
	if node == nil {
		return ""
	}
	if node.Kind != yaml.MappingNode || len(node.Content) == 0 || len(node.Content)/2 > maxFieldCases {
		return "unsupported-field"
	}
	seen := map[string]bool{}
	f.cases = make([]fieldCase, 0, len(node.Content)/2)
	for i := 0; i < len(node.Content); i += 2 {
		key := node.Content[i]
		if key.Kind != yaml.ScalarNode || key.ShortTag() == "!!null" || seen[key.Value] {
			return "unsupported-field"
		}
		seen[key.Value] = true
		c := fieldCase{key: key.Value}
		var kind string
		if c.value, kind = compileScalarTemplate(node.Content[i+1]); kind != "" {
			return kind
		}
		if isHTML {
			var ok bool
			if c.css, ok = compileCSS(key.Value); !ok {
				return "unsupported-selector"
			}
		}
		f.cases = append(f.cases, c)
	}
	return ""
}

// compileScalarTemplate compiles a string or number scalar as template text,
// keeping the YAML spelling of numbers as Cardigann's string binding does.
func compileScalarTemplate(node *yaml.Node) (cardigann.Template, string) {
	if node == nil || node.Kind != yaml.ScalarNode {
		return cardigann.Template{}, "unsupported-field"
	}
	switch node.ShortTag() {
	case "!!str", "!!int", "!!float":
	default:
		return cardigann.Template{}, "unsupported-field"
	}
	tmpl, err := cardigann.Compile(node.Value)
	if err != nil {
		return cardigann.Template{}, "field-" + templateError(err)
	}
	return tmpl, ""
}

func compileHTMLField(f *releaseField, selector, attribute, remove *yaml.Node) string {
	var ok bool
	if selector != nil {
		if !isString(selector) {
			return "unsupported-field"
		}
		if f.css, ok = compileCSS(selector.Value); !ok {
			return "unsupported-selector"
		}
	}
	if remove != nil {
		if !isString(remove) {
			return "unsupported-field"
		}
		if f.remove, ok = compileCSS(remove.Value); !ok {
			return "unsupported-selector"
		}
	}
	if attribute != nil {
		// HTML attribute names are ASCII case-insensitive and the parser
		// lowercases them.
		f.attribute = strings.ToLower(stringValue(attribute))
		if f.attribute == "" || strings.ContainsAny(f.attribute, "{} \t\r\n\f=\"'<>/") {
			return "unsupported-field"
		}
	}
	return ""
}

func onlyKeys(node *yaml.Node, names ...string) bool {
	if node == nil || node.Kind != yaml.MappingNode {
		return false
	}
	allowed := make(map[string]bool, len(names))
	for _, name := range names {
		allowed[name] = true
	}
	for i := 0; i < len(node.Content); i += 2 {
		key := node.Content[i]
		if !isString(key) || !allowed[key.Value] {
			return false
		}
		delete(allowed, key.Value)
	}
	return true
}

// compileFieldSelector compiles a JSON field selector. Cardigann trims its
// leading dots, and a selector starting with .. reads the rows array element.
func compileFieldSelector(selector string) (compiled jsonPredicate, parent bool, ok bool) {
	compiled, ok = parseJSONSelector(strings.TrimLeft(selector, "."))
	return compiled, strings.HasPrefix(selector, ".."), ok && len(compiled.path) > 0
}

func selectJSON(node any, path []string) any {
	node, _ = lookupJSON(node, path)
	return node
}

// lookupJSON follows a dotted path through JSON objects and array indexes.
// found is false for a missing key or index, or a path through the wrong
// type, where Newtonsoft's SelectToken returns null; a JSON null value is found.
func lookupJSON(node any, path []string) (any, bool) {
	for _, key := range path {
		if key[0] == '[' {
			list, ok := node.([]any)
			i, err := strconv.Atoi(strings.Trim(key, "[]"))
			if !ok || err != nil || i >= len(list) {
				return nil, false
			}
			node = list[i]
			continue
		}
		object, ok := node.(map[string]any)
		if !ok {
			return nil, false
		}
		if node, ok = object[key]; !ok {
			return nil, false
		}
	}
	return node, true
}

const maxJSONArrayItems = 256

// joinJSONArray joins a selected JSON array with commas, as Cardigann's
// string.Join(",", JArray) does through JValue.ToString(). The subset holds
// strings, integers within 64 bits, booleans and nulls, which convert the
// same in every culture. Nested arrays and objects (indented JSON), other
// numbers (culture-formatted doubles) and strings that Newtonsoft's default
// DateParseHandling reads as dates fail with unsupported-json-array.
func joinJSONArray(list []any) (string, string) {
	if len(list) > maxJSONArrayItems {
		return "", "response-limit"
	}
	parts := make([]string, len(list))
	size := 0
	for i, item := range list {
		switch v := item.(type) {
		case nil:
			// JValue.ToString() of a null value is empty.
		case string:
			if jsonDateLike(v) {
				return "", "unsupported-json-array"
			}
			parts[i] = v
		case bool:
			parts[i], _ = scalarText(v)
		case json.Number:
			n, err := strconv.ParseInt(v.String(), 10, 64)
			if err != nil {
				return "", "unsupported-json-array"
			}
			parts[i] = strconv.FormatInt(n, 10)
		default:
			return "", "unsupported-json-array"
		}
		if size += len(parts[i]) + 1; size > maxFilterValueBytes+1 {
			return "", "response-limit"
		}
	}
	return strings.Join(parts, ","), ""
}

// jsonDateLike reports strings that Newtonsoft's JsonTextReader may parse as
// dates under the default DateParseHandling: ISO 8601 candidates of 19 to 40
// characters with a leading digit and T at index 10, and Microsoft /Date(
// values.
func jsonDateLike(s string) bool {
	if strings.HasPrefix(s, "/Date(") {
		return true
	}
	return len(s) >= 19 && len(s) <= 40 && s[0] >= '0' && s[0] <= '9' && s[10] == 'T'
}

func scalarText(value any) (string, bool) {
	switch v := value.(type) {
	case string:
		return v, true
	case json.Number:
		return v.String(), true
	case bool:
		// Newtonsoft.Json converts JSON booleans to True and False.
		if v {
			return "True", true
		}
		return "False", true
	}
	return "", false
}

func isHTTP(u *url.URL) bool {
	return (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != "" && u.User == nil
}

func toRelease(base *url.URL, fields map[string]string, typed typedFields, magnets bool) (acquisition.Release, bool) {
	download, err := base.Parse(fields["download"])
	title := strings.TrimSpace(fields["title"])
	if title == "" || strings.TrimSpace(fields["download"]) == "" || err != nil ||
		!isHTTP(download) && !(magnets && qbittorrent.Magnet(download.String())) {
		return acquisition.Release{}, false
	}
	guid := download.String()
	if details, ok := fields["details"]; ok {
		u, err := base.Parse(details)
		if strings.TrimSpace(details) == "" || err != nil || !isHTTP(u) {
			return acquisition.Release{}, false
		}
		guid = u.String()
	}
	r := acquisition.Release{
		Protocol: model.ProtocolTorrent, GUID: guid, Key: fmt.Sprintf("%x", sha256.Sum256([]byte(guid))),
		Title: title, Download: download.String(),
	}
	if typed.size != nil {
		r.Size = *typed.size
	}
	if value, ok := fields["category"]; ok {
		category, err := strconv.Atoi(value)
		if err != nil || category <= 0 {
			return acquisition.Release{}, false
		}
		r.Categories = []int{category}
	}
	if typed.date != nil {
		r.PublishedAt = *typed.date
	}
	for name, value := range typed.attributes {
		if r.Attributes == nil {
			r.Attributes = map[string]string{}
		}
		r.Attributes[name] = value
	}
	for _, name := range []string{"seeders", "leechers"} {
		if value, ok := fields[name]; ok {
			n, err := strconv.ParseUint(value, 10, 64)
			if err != nil {
				return acquisition.Release{}, false
			}
			if r.Attributes == nil {
				r.Attributes = map[string]string{}
			}
			r.Attributes[name] = strconv.FormatUint(n, 10)
		}
	}
	return r, true
}
