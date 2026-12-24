package main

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
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/acquisition"
	"github.com/gpdl49/bonnyread/internal/acquisition/cardigann"
	"github.com/gpdl49/bonnyread/internal/dotnetregex"
	"github.com/gpdl49/bonnyread/internal/store/model"
	"gopkg.in/yaml.v3"
)

type goldenManifest struct {
	Tree        string
	Definitions map[string][]goldenCase
}

type goldenCase struct {
	PathIndex    int
	Values       cardigann.SearchValues
	ResponseURL  string
	Body         json.RawMessage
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
	if stringValue(field(field(path, "response"), "type")) != "json" {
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
	releases, kind := extractReleases(search, c)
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
		if !isString(key) || strings.Contains(key.Value, "{{") || !isString(value) || seen[key.Value] {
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

func extractReleases(search *yaml.Node, c goldenCase) ([]acquisition.Release, string) {
	if field(search, "preprocessingfilters") != nil {
		return nil, "unsupported-preprocessing"
	}
	rows := field(search, "rows")
	if !onlyKeys(rows, "selector") || !isString(field(rows, "selector")) {
		return nil, "unsupported-rows"
	}
	fields := field(search, "fields")
	if fields == nil || fields.Kind != yaml.MappingNode {
		return nil, "unsupported-fields"
	}
	selectors, kind := compileFields(fields)
	if kind != "" {
		return nil, kind
	}
	base, err := url.Parse(c.ResponseURL)
	if err != nil || !isHTTP(base) {
		return nil, "response-url"
	}
	const maxBodyBytes = 1 << 20
	if len(c.Body) > maxBodyBytes {
		return nil, "response-limit"
	}
	dec := json.NewDecoder(bytes.NewReader(c.Body))
	dec.UseNumber()
	var body any
	if dec.Decode(&body) != nil || dec.Decode(new(any)) != io.EOF {
		return nil, "response-json"
	}
	selector, ok := compileSelector(field(rows, "selector").Value)
	if !ok {
		return nil, "unsupported-rows"
	}
	list, ok := selectJSON(body, selector).([]any)
	if !ok {
		return nil, "rows-missing"
	}
	if len(list) > 1024 {
		return nil, "response-limit"
	}
	releases := make([]acquisition.Release, 0, len(list))
	filterDeadline := time.Now().Add(releaseFilterBudget)
rowsLoop:
	for _, row := range list {
		if _, ok := row.(map[string]any); !ok {
			return nil, "invalid-row"
		}
		values := c.Values
		values.Result = make(map[string]string, len(selectors)+len(c.Values.Result))
		maps.Copy(values.Result, c.Values.Result)
		extracted := map[string]string{}
		for _, f := range selectors {
			var result string
			if f.text != nil {
				result, err = f.text.Render(values)
				if err != nil {
					return nil, "field-" + templateError(err)
				}
			} else {
				result, ok = scalarText(selectJSON(row, f.path))
				if !ok {
					return nil, "invalid-field"
				}
			}
			result, err = applyReleaseFilters(f.filters, result, filterDeadline)
			if errors.Is(err, dotnetregex.ErrTimeout) {
				// All configured fields in this subset are required to extract.
				continue rowsLoop
			}
			if err != nil {
				return nil, filterRegexError(err)
			}
			if len(f.filters) > 0 && (f.name == "title" || f.name == "download") && strings.TrimSpace(result) == "" {
				continue rowsLoop
			}
			extracted[f.name], values.Result[f.name] = result, result
		}
		release, ok := toRelease(base, extracted)
		if !ok {
			return nil, "invalid-release"
		}
		releases = append(releases, release)
	}
	return releases, ""
}

type releaseField struct {
	name    string
	path    []string
	text    *cardigann.Template
	filters []releaseFilter
}

func compileFields(fields *yaml.Node) ([]releaseField, string) {
	var result []releaseField
	remainingFilters := maxReleaseFilters
	seen := map[string]bool{}
	for i := 0; i < len(fields.Content); i += 2 {
		key, value := fields.Content[i], fields.Content[i+1]
		if !isString(key) || seen[key.Value] {
			return nil, "unsupported-fields"
		}
		switch key.Value {
		case "title", "download", "details", "size", "category", "date", "seeders", "leechers":
		default:
			// Underscore-prefixed fields provide intermediate .Result bindings.
			if !strings.HasPrefix(key.Value, "_") || len(key.Value) == 1 {
				return nil, "unsupported-fields"
			}
		}
		seen[key.Value] = true
		if !onlyKeys(value, "selector", "text", "filters") {
			return nil, "unsupported-field"
		}
		selector, text := field(value, "selector"), field(value, "text")
		if (selector == nil) == (text == nil) {
			return nil, "unsupported-field"
		}
		filters, kind := compileReleaseFilters(field(value, "filters"), remainingFilters)
		if kind != "" {
			return nil, kind
		}
		remainingFilters -= len(filters)
		f := releaseField{name: key.Value, filters: filters}
		if text != nil {
			if !isString(text) {
				return nil, "unsupported-field"
			}
			tmpl, err := cardigann.Compile(text.Value)
			if err != nil {
				return nil, "field-" + templateError(err)
			}
			f.text = &tmpl
		} else {
			var ok bool
			f.path, ok = compileSelector(stringValue(selector))
			if !ok || len(f.path) == 0 {
				return nil, "unsupported-field"
			}
		}
		result = append(result, f)
	}
	return result, ""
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

func compileSelector(selector string) ([]string, bool) {
	if selector == "" {
		return nil, true // Top-level array for rows.
	}
	if strings.ContainsAny(selector, "[]():*{} \t\r\n") {
		return nil, false
	}
	path := strings.Split(selector, ".")
	for _, key := range path {
		if key == "" {
			return nil, false
		}
	}
	return path, true
}

func selectJSON(node any, path []string) any {
	for _, key := range path {
		object, ok := node.(map[string]any)
		if !ok {
			return nil
		}
		node = object[key]
	}
	return node
}

func scalarText(value any) (string, bool) {
	switch v := value.(type) {
	case string:
		return v, true
	case json.Number:
		return v.String(), true
	case bool:
		return strconv.FormatBool(v), true
	}
	return "", false
}

func isHTTP(u *url.URL) bool {
	return (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != "" && u.User == nil
}

func toRelease(base *url.URL, fields map[string]string) (acquisition.Release, bool) {
	download, err := base.Parse(fields["download"])
	title := strings.TrimSpace(fields["title"])
	if title == "" || strings.TrimSpace(fields["download"]) == "" || err != nil || !isHTTP(download) {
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
	if size, ok := fields["size"]; ok {
		r.Size, err = strconv.ParseInt(size, 10, 64)
		if err != nil || r.Size < 0 {
			return acquisition.Release{}, false
		}
	}
	if value, ok := fields["category"]; ok {
		category, err := strconv.Atoi(value)
		if err != nil || category <= 0 {
			return acquisition.Release{}, false
		}
		r.Categories = []int{category}
	}
	if date, ok := fields["date"]; ok {
		r.PublishedAt, err = time.Parse(time.RFC3339, date)
		if err != nil {
			return acquisition.Release{}, false
		}
		r.PublishedAt = r.PublishedAt.UTC()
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
