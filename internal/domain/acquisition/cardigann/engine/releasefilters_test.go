package engine

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/cardigann"
	"github.com/gpdl49/bonnyread/internal/platform/dotnetregex"
	"go.yaml.in/yaml/v4"
)

func TestReleaseFilterErrors(t *testing.T) {
	for _, tc := range []struct {
		name, filter, kind string
	}{
		{"unsupported", "{name: jsonjoinarray, args: [a, b]}", "unsupported-filter"},
		{"unknown key", "{name: regexp, args: x, extra: y}", "unsupported-filter"},
		{"invalid regexp", "{name: regexp, args: '['}", "filter-regex-invalid"},
		{"unknown block", "{name: regexp, args: '\\p{IsSyntheticMissing}'}", "regex_unknown_block"},
		{"bad scalar type", "{name: regexp, args: 12}", "filter-regex-args"},
		{"bad arity", "{name: re_replace, args: ['x']}", "filter-regex-args"},
		{"malformed replacement template", "{name: re_replace, args: ['x', '{{.Keywords']}", "field-syntax"},
		{"templated replacement, invalid pattern", "{name: re_replace, args: ['[', '{{.Keywords}}']}", "filter-regex-invalid"},
		{"long argument", "{name: regexp, args: '" + strings.Repeat("a", maxFilterRegexArgBytes+1) + "'}", "filter-regex-limit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			search := fixtureSearch(t, "\n        - "+tc.filter)
			// Definition failures are visible even when the response has no rows.
			_, kind := extractReleases(search, goldenCase{ResponseURL: "https://fixture.invalid", Body: json.RawMessage("[]")}, "json")
			if kind != tc.kind {
				t.Fatalf("failure = %q, want %q", kind, tc.kind)
			}
		})
	}
}

func TestReleaseFilterLimits(t *testing.T) {
	list := "\n        - {name: regexp, args: '(.+)'}"
	search := fixtureSearch(t, strings.Repeat(list, maxReleaseFilters+1))
	_, kind := extractReleases(search, goldenCase{ResponseURL: "https://fixture.invalid", Body: json.RawMessage("[]")}, "json")
	if kind != "filter-regex-limit" {
		t.Fatalf("filter count failure = %q", kind)
	}

	capture, err := compileCapture("(.+)")
	if err != nil {
		t.Fatal(err)
	}
	replace, err := dotnetregex.CompileReplacement(".*", "$&$&")
	if err != nil {
		t.Fatal(err)
	}
	manyMatches, err := dotnetregex.CompileReplacement(".", "x")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		filter   releaseFilter
		value    string
		deadline time.Time
	}{
		{"input", releaseFilter{capture: capture}, strings.Repeat("é", maxFilterValueBytes/2+1), time.Now().Add(time.Minute)},
		{"output", releaseFilter{replacement: replace}, strings.Repeat("x", maxFilterValueBytes), time.Now().Add(time.Minute)},
		{"match calls", releaseFilter{replacement: manyMatches}, strings.Repeat("a", 2048), time.Now().Add(time.Minute)},
		{"deadline", releaseFilter{capture: capture}, "text", time.Time{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := applyReleaseFilters([]releaseFilter{tc.filter}, tc.value, tc.deadline, clock{})
			if !errors.Is(err, dotnetregex.ErrReplaceLimit) {
				t.Fatalf("limit error = %v", err)
			}
		})
	}
}

func TestReleaseRegexpCapture(t *testing.T) {
	for _, tc := range []struct {
		pattern, value, want string
	}{
		{"(?<=:)([^;]+)", "préfixe:Élan;:Linden", "Élan"},
		{"(optional)?x", "x;optionalx", ""},
		{"no capture", "no capture", ""},
		{"(absent)", "another value", ""},
	} {
		capture, err := compileCapture(tc.pattern)
		if err != nil {
			t.Fatal(err)
		}
		got, err := applyReleaseFilters([]releaseFilter{{capture: capture}}, tc.value, time.Now().Add(time.Minute), clock{})
		if err != nil || got != tc.want {
			t.Fatalf("pattern %q: got %q, %v, want %q", tc.pattern, got, err, tc.want)
		}
	}
}

func TestReleaseFilterTimeoutDropsRow(t *testing.T) {
	const pattern = "^(ok)|((?:a|aa)+)$"
	search := fixtureSearch(t, "\n        - {name: regexp, args: '"+pattern+"'}")
	input := strings.Repeat("a", 4096) + "!"
	capture, err := compileCapture(pattern)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := applyReleaseFilters([]releaseFilter{{capture: capture}}, input, time.Now().Add(time.Minute), clock{}); !errors.Is(err, dotnetregex.ErrTimeout) {
		t.Fatalf("capture error = %v, want timeout", err)
	}
	body, err := json.Marshal([]map[string]string{
		{"raw": input, "url": "/dropped"},
		{"raw": "ok", "url": "/kept"},
	})
	if err != nil {
		t.Fatal(err)
	}
	releases, kind := extractReleases(search, goldenCase{ResponseURL: "https://fixture.invalid", Body: body}, "json")
	if kind != "" || len(releases) != 1 || releases[0].Download != "https://fixture.invalid/kept" {
		t.Fatalf("released %d rows, failure %q", len(releases), kind)
	}
}

func fixtureSearch(t *testing.T, filters string) *yaml.Node {
	t.Helper()
	const definition = "search:\n  rows: {selector: ''}\n  fields:\n    title:\n      selector: raw\n      filters:"
	var root yaml.Node
	if err := yaml.Unmarshal([]byte(definition+filters+"\n    download: {selector: url}"), &root); err != nil {
		t.Fatal(err)
	}
	return field(root.Content[0], "search")
}

func TestTemplatedReplacement(t *testing.T) {
	const prefix = "search:\n  rows: {selector: r}\n  fields:\n    _y: {selector: y, optional: true}\n    download: {selector: d}\n    title: {selector: t, filters: [{name: re_replace, args: "
	body := `{"r":[{"t":"a MULTI b","y":"2026","d":"/1"},{"t":"c MULTI","d":"/2"}]}`
	for _, tc := range []struct{ name, args, want, kind string }{
		{"config value", "[MULTI, '{{ .Config.lang }}']", "a FR b [] 0 map[]|c FR [] 0 map[]", ""},
		{"rendered per row with groups", "['^(.*)$', '$1{{ if .Result._y }} {{ .Result._y }}{{ else }}{{ end }}']", "a MULTI b 2026 [] 0 map[]|c MULTI [] 0 map[]", ""},
		{"rendered value is a substitution", "[MULTI, '{{ .Config.group }}']", "a MULTI b [] 0 map[]|c MULTI [] 0 map[]", ""},
		{"pattern is not rendered", "['{{ .Config.lang }}', '{{ .Config.lang }}']", "a MULTI b [] 0 map[]|c MULTI [] 0 map[]", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			values := cardigann.SearchValues{Config: map[string]string{"lang": "FR", "group": "$0"}}
			got, kind := summarize(t, prefix+tc.args+"}]}\n", body, "json", values)
			if got != tc.want || kind != tc.kind {
				t.Fatalf("releases %q, failure %q", got, kind)
			}
		})
	}
}
