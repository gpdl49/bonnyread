package engine

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/cardigann"
)

// Generated independently with git hash-object and git mktree --missing on
// testdata/modifiers/definitions.
const modifiersTree = "8d606bb3910bba4da624c9efce25fec05ecd87b7"

const modifiersDefinitions = "testdata/modifiers/definitions"

// modifierValues lists strings from the modifier fixtures that must never
// appear in a report.
var modifierValues = []string{"Plover Beta", "Wren Alpha", "plover.invalid", "wren.invalid", "tt0000001", "private-fixture-value"}

func loadModifierCases(t *testing.T) *goldenManifest {
	t.Helper()
	manifest, err := loadCases("testdata/modifiers/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	return manifest
}

func runModifierInventory(t *testing.T, manifest *goldenManifest) (report, string) {
	t.Helper()
	r, err := inventoryWithOptions(modifiersDefinitions, modifiersTree, true, scanOptions{validate: true, render: true, fixtures: manifest})
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range modifierValues {
		if strings.Contains(string(data), v) {
			t.Fatalf("report leaks %q: %s", v, data)
		}
	}
	return r, string(data)
}

func TestModifierFixtures(t *testing.T) {
	r, data := runModifierInventory(t, loadModifierCases(t))
	if len(r.Files) != 2 || r.failedFiles() != 0 {
		t.Fatalf("report %s", data)
	}
	for i, want := range []struct {
		file              string
		candidates, cases int
	}{
		{"plover.yml", 3, 4},
		{"wren.yml", 3, 3},
	} {
		f := r.Files[i]
		if f.File != want.file || f.Validation == nil || f.Validation.Errors+f.Validation.Warnings != 0 ||
			f.Candidates != want.candidates || f.Compiled != want.candidates || f.Render.Rendered != want.candidates ||
			f.Fixtures.Cases != want.cases || f.Fixtures.Passed != want.cases {
			t.Fatalf("file %d report %s", i, data)
		}
	}
	if _, again := runModifierInventory(t, loadModifierCases(t)); again != data {
		t.Fatal("nondeterministic report")
	}
}

func TestModifierFixtureFailures(t *testing.T) {
	for _, tc := range []struct {
		name, file string
		index      int
		change     func(*goldenCase)
		kind       string
	}{
		{"andmatch inactive for an ID search", "plover.yml", 0, func(c *goldenCase) { c.Values.Query = map[string]string{"IMDBID": "x"} }, "releases-mismatch"},
		{"andmatch keeps every row for an ID search only", "plover.yml", 2, func(c *goldenCase) { c.Values.Query = nil }, "releases-mismatch"},
		{"count above zero", "plover.yml", 1, func(c *goldenCase) {
			c.Body = json.RawMessage(`{"data":{"total":1,"results":[{"bogus":1}]}}`)
		}, "invalid-field"},
		{"missing rows without count", "plover.yml", 3, func(c *goldenCase) { c.Body = json.RawMessage(`{"data":{"results":{}}}`) }, "rows-missing"},
		{"required case without match", "plover.yml", 2, func(c *goldenCase) {
			c.Body = json.RawMessage(`{"data":{"results":[{"name":"x","kind":"y","links":{"torrent":"/1"},"freeleech":"private-fixture-value"}]}}`)
		}, "invalid-field"},
		{"incomplete after group", "wren.yml", 2, func(c *goldenCase) {
			c.Body = jsonString(`<table class="list"><tbody><tr><td><a class="name">private-fixture-value</a></td></tr></tbody></table>`)
		}, "rows-after"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			manifest := loadModifierCases(t)
			cases := manifest.Definitions[tc.file]
			tc.change(&cases[tc.index])
			r, data := runModifierInventory(t, manifest)
			index := 0
			if tc.file == "wren.yml" {
				index = 1
			}
			f := r.Files[index].Fixtures
			if r.failedFiles() != 1 || f.Passed != len(cases)-1 || len(f.Failures) != 1 || f.Failures[0] != (fixtureFailure{tc.index + 1, tc.kind}) {
				t.Fatalf("report %s", data)
			}
		})
	}
}

func TestModifierRecordedFixtures(t *testing.T) {
	manifest := loadModifierCases(t)
	dir := t.TempDir()
	for name, cases := range manifest.Definitions {
		def, err := os.ReadFile(filepath.Join(modifiersDefinitions, name))
		if err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(recordedFixture{Tree: modifiersTree, Definition: name, Blob: hex.EncodeToString(objectID("blob", def)), Cases: cases})
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(dir, name+".json"), data)
	}
	r, data := runRecordedInventory(t, modifiersDefinitions, modifiersTree, dir, testTreeID(t, dir))
	s := r.Recorded
	if r.failedFiles() != 0 || s == nil || s.Covered != 2 || s.Passed != 2 || s.Cases != 7 || s.CasesPassed != 7 ||
		s.Templates != 6 || s.TemplatesRendered != 6 {
		t.Fatalf("report %s", data)
	}
	for _, v := range modifierValues {
		if strings.Contains(data, v) {
			t.Fatalf("report leaks %q: %s", v, data)
		}
	}
}

// summarize renders releases compactly for semantic assertions.
func summarize(t *testing.T, search, body, format string, values cardigann.SearchValues) (string, string) {
	t.Helper()
	c := goldenCase{ResponseURL: "https://fixture.invalid/x/", Body: json.RawMessage(body), Values: values}
	if format == "html" {
		c.Body = jsonString(body)
	}
	releases, kind := extractReleases(htmlSearch(t, search), c, format)
	var got []string
	for _, r := range releases {
		got = append(got, fmt.Sprint(r.Title, " ", r.Categories, " ", r.Size, " ", r.Attributes))
	}
	return strings.Join(got, "|"), kind
}

func TestHTMLSelectorModifiers(t *testing.T) {
	// Cases are tried in YAML order against the selection and its
	// descendants and take precedence over attribute; a case without a match
	// leaves the field unset; the default is rendered, not filtered.
	search := `search:
  rows: {selector: li}
  fields:
    title: {selector: span}
    download: {selector: a, attribute: href}
    category:
      selector: a
      attribute: href
      case: {'a.hd': 2000, 'b': 5000, 'li': 9999}
    size:
      selector: i
      optional: true
      default: '{{ .Result.category }}0'
      filters: [{name: regexp, args: 'size (\d+)'}]
    seeders: {selector: 'a.missing', optional: true}
    leechers: {selector: a, case: {u: 1}}
`
	body := `<ul><li><span>One</span><a class=hd href=/1><b>x</b></a><i>size 12</i></li>` +
		`<li><span>Two</span><a href=/2><b>x</b></a><i>none</i></li>` +
		`<li><span>Three</span><a href=/3>x</a></li></ul>`
	got, kind := summarize(t, search, body, "html", cardigann.SearchValues{})
	if want := "One [2000] 12 map[]|Two [5000] 50000 map[]|Three [] 0 map[]"; kind != "" || got != want {
		t.Fatalf("releases %q, failure %q", got, kind)
	}
}

func TestJSONSelectorModifiers(t *testing.T) {
	const fields = `
  fields:
    title: {selector: t}
    download: {selector: d}
`
	for _, tc := range []struct {
		name, search, body, want, kind string
	}{
		{"boolean case", "category: {selector: b, case: {True: 1, False: 2}}", `[{"b":true},{"b":false}]`, "t [1] 0 map[]|t [2] 0 map[]", ""},
		{"case compares untrimmed value", "category: {selector: c, case: {' 7': 3, '7': 4}}", `[{"c":" 7"},{"c":"7"}]`, "t [3] 0 map[]|t [4] 0 map[]", ""},
		{"wildcard case for missing value", "category: {selector: c, optional: true, case: {'*': 6}}", `[{}]`, "t [6] 0 map[]", ""},
		{"optional case without match", "category: {selector: c, optional: true, case: {x: 1}, default: 8}", `[{"c":"y"}]`, "t [8] 0 map[]", ""},
		{"required case without match", "category: {selector: c, case: {x: 1}}", `[{"c":"y"}]`, "", "invalid-field"},
		{"required missing value", "seeders: {selector: s}", `[{}]`, "", "invalid-field"},
		{"optional null value", "seeders: {selector: s, optional: true}", `[{"s":null}]`, "t [] 0 map[]", ""},
		{"blank default unsets", "seeders: {selector: s, optional: true, default: ' '}", `[{"s":" "}]`, "t [] 0 map[]", ""},
		{"selected value trimmed", "seeders: {selector: s}", `[{"s":" 4\n"}]`, "t [] 0 map[seeders:4]", ""},
		{"object value", "seeders: {selector: s, optional: true}", `[{"s":{"a":1}}]`, "", "invalid-field"},
		{"count below one", "", `{"n":" -1 ","r":[{}]}`, "", ""},
		{"count text", "", `{"r":[]}`, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := "  rows: {selector: ''}"
			body := strings.ReplaceAll(tc.body, `{"`, `{"t":"t","d":"/d","`)
			body = strings.ReplaceAll(body, `{}`, `{"t":"t","d":"/d"}`)
			search := "search:\n" + rows + fields + "    " + tc.search + "\n"
			if strings.HasPrefix(tc.name, "count") {
				count := "{selector: n}"
				if tc.name == "count text" {
					count = "{text: '0'}"
				}
				search = "search:\n  rows: {selector: r, count: " + count + "}" + fields
				body = tc.body
			}
			got, kind := summarize(t, search, body, "json", cardigann.SearchValues{})
			if got != tc.want || kind != tc.kind {
				t.Fatalf("releases %q, failure %q", got, kind)
			}
		})
	}
	// A count that is absent, not an integer or at least one leaves the rows.
	for _, count := range []string{`{"r":[{}]}`, `{"n":"1.0","r":[{}]}`, `{"n":{"a":1},"r":[{}]}`, `{"n":1,"r":[{}]}`} {
		search := "search:\n  rows: {selector: r, count: {selector: n}}" + fields
		body := strings.ReplaceAll(count, `[{}]`, `[{"t":"t","d":"/d"}]`)
		if got, kind := summarize(t, search, body, "json", cardigann.SearchValues{}); got != "t [] 0 map[]" || kind != "" {
			t.Errorf("count %s: releases %q, failure %q", count, got, kind)
		}
	}
}

func TestJSONUnsupportedRows(t *testing.T) {
	const fields = "\n  fields:\n    title: {selector: t}\n    download: {selector: d}"
	for _, tc := range []struct{ name, search, kind string }{
		{"json after", "search:\n  rows: {selector: r, after: 1}" + fields, "unsupported-rows-after"},
		{"rows attribute path", "search:\n  rows: {selector: r, attribute: 'x[*]'}" + fields, "unsupported-rows-attribute"},
		{"rows attribute number", "search:\n  rows: {selector: r, attribute: 1}" + fields, "unsupported-rows-attribute"},
		{"multiple string", "search:\n  rows: {selector: r, multiple: 'true'}" + fields, "unsupported-rows"},
		{"rows case", "search:\n  rows: {selector: r, case: {a: b}}" + fields, "unsupported-rows-case"},
		{"count modifier", "search:\n  rows: {selector: r, count: {selector: n, remove: x}}" + fields, "unsupported-field"},
		{"count without selector", "search:\n  rows: {selector: r, count: {optional: true}}" + fields, "unsupported-field"},
		{"missing rows string", "search:\n  rows: {selector: r, missingAttributeEqualsNoResults: 'true'}" + fields, "unsupported-rows"},
		{"json remove", "search:\n  rows: {selector: r}\n  fields:\n    title: {selector: t, remove: x}", "unsupported-field"},
		{"duplicate case key", "search:\n  rows: {selector: r}\n  fields:\n    title: {selector: t, case: {1: a, '1': b}}", "unsupported-field"},
		{"null case key", "search:\n  rows: {selector: r}\n  fields:\n    title: {selector: t, case: {~: a}}", "unsupported-field"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, kind := extractReleases(htmlSearch(t, tc.search), goldenCase{ResponseURL: "https://fixture.invalid", Body: json.RawMessage(`{}`)}, "json")
			if kind != tc.kind {
				t.Fatalf("failure = %q, want %q", kind, tc.kind)
			}
		})
	}
}

func TestRowsAfterMerge(t *testing.T) {
	search := "search:\n  rows: {selector: tr, after: 2}\n  fields:\n    title: {selector: td.n}\n    download: {selector: a, attribute: href}\n    size: {selector: td.s}"
	body := `<table><tr><td class=n>A</td></tr><tr><td class=s>1</td></tr><tr><td><a href=/a>x</a></td></tr>` +
		`<tr><td class=n>B</td></tr><tr><td><a href=/b>x</a></td></tr><tr><td class=s>2</td></tr></table>`
	if got, kind := summarize(t, search, body, "html", cardigann.SearchValues{}); got != "A [] 1 map[]|B [] 2 map[]" || kind != "" {
		t.Fatalf("releases %q, failure %q", got, kind)
	}
	if _, kind := summarize(t, search, body+`<table><tr><td>C</td></tr></table>`, "html", cardigann.SearchValues{}); kind != "rows-after" {
		t.Fatalf("failure %q", kind)
	}
	zero := strings.Replace(search, "after: 2", "after: -1", 1)
	if got, kind := summarize(t, zero, `<table><tr><td class=n>A</td><td><a href=/a>x</a></td></tr></table>`, "html", cardigann.SearchValues{}); got != "A [] 0 map[]" || kind != "" {
		t.Fatalf("negative after: releases %q, failure %q", got, kind)
	}
}

func TestAndmatch(t *testing.T) {
	for _, tc := range []struct {
		keywords string
		query    map[string]string
		title    string
		keep     bool
	}{
		{"alpha", nil, "The ALPHA", true},
		{"alpha", nil, "Beta", false},
		{"alpha beta gamma", nil, "beta.gamma", true},
		{"alpha beta gamma", nil, "alpha only", false},
		{"the alpha of", nil, "alpha", true},
		{"a b", nil, "a b", false}, // no terms remain, so nothing is kept
		{"élan_x", nil, "ÉLAN_X", true},
		{"", nil, "anything", true},
		{"zzz", map[string]string{"TVDBID": "1"}, "anything", true},
		{"zzz", map[string]string{"TVDBID": " "}, "anything", false},
	} {
		terms, active := andmatchTerms(true, cardigann.SearchValues{Keywords: tc.keywords, Query: tc.query})
		if keep := !active || matchesTerms(tc.title, terms); keep != tc.keep {
			t.Errorf("keywords %q query %v title %q: keep %v (terms %q)", tc.keywords, tc.query, tc.title, keep, terms)
		}
	}
	if _, active := andmatchTerms(false, cardigann.SearchValues{Keywords: "alpha"}); active {
		t.Error("andmatch active without the row filter")
	}
}
