package engine

import (
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/cardigann"
)

// Generated independently with git hash-object and git mktree --missing on
// testdata/jsonarrays/definitions.
const jsonArraysTree = "39182a4c2ae6576c0385c907d2a615cd78862b04"

const jsonArraysDefinitions = "testdata/jsonarrays/definitions"

// jsonArrayValues lists strings from the JSON array fixtures that must never
// appear in a report.
var jsonArrayValues = []string{"Sedge Alpha", "Tern Alpha", "sedge.invalid", "tern.invalid", "freeleech", "private-fixture-value"}

func loadJSONArrayCases(t *testing.T) *goldenManifest {
	t.Helper()
	manifest, err := loadCases("testdata/jsonarrays/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	return manifest
}

func runJSONArrayInventory(t *testing.T, manifest *goldenManifest) (report, string) {
	t.Helper()
	r, err := inventoryWithOptions(jsonArraysDefinitions, jsonArraysTree, true, scanOptions{validate: true, render: true, fixtures: manifest})
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range jsonArrayValues {
		if strings.Contains(string(data), v) {
			t.Fatalf("report leaks %q: %s", v, data)
		}
	}
	return r, string(data)
}

func TestJSONArrayFixtures(t *testing.T) {
	r, data := runJSONArrayInventory(t, loadJSONArrayCases(t))
	if len(r.Files) != 2 || r.failedFiles() != 0 {
		t.Fatalf("report %s", data)
	}
	for i, want := range []struct {
		file              string
		candidates, cases int
	}{
		{"sedge.yml", 2, 2},
		{"tern.yml", 2, 2},
	} {
		f := r.Files[i]
		if f.File != want.file || f.Validation == nil || f.Validation.Errors+f.Validation.Warnings != 0 ||
			f.Candidates != want.candidates || f.Compiled != want.candidates || f.Render.Rendered != want.candidates ||
			f.Fixtures.Cases != want.cases || f.Fixtures.Passed != want.cases {
			t.Fatalf("file %d report %s", i, data)
		}
	}
	if _, again := runJSONArrayInventory(t, loadJSONArrayCases(t)); again != data {
		t.Fatal("nondeterministic report")
	}
}

func TestJSONArrayFixtureFailures(t *testing.T) {
	for _, tc := range []struct {
		name, file string
		index      int
		change     func(*goldenCase)
		kind       string
	}{
		{"parent value differs", "sedge.yml", 0, func(c *goldenCase) {
			c.Body = json.RawMessage(strings.Replace(string(c.Body), `"year": 2026`, `"year": 2027`, 1))
		}, "releases-mismatch"},
		{"multiple over a scalar", "sedge.yml", 1, func(c *goldenCase) {
			c.Body = json.RawMessage(`{"data":{"items":[{"files":"private-fixture-value"}]}}`)
		}, "invalid-row"},
		{"multiple over a non-empty object", "sedge.yml", 1, func(c *goldenCase) {
			c.Body = json.RawMessage(`{"data":{"items":[{"files":{"a":{}}}]}}`)
		}, "invalid-row"},
		{"null multiple item", "sedge.yml", 1, func(c *goldenCase) {
			c.Body = json.RawMessage(`{"data":{"items":[{"files":[null]}]}}`)
		}, "unsupported-json-row"},
		{"date-like array item", "sedge.yml", 1, func(c *goldenCase) {
			c.Body = json.RawMessage(`{"data":{"items":[{"name":"n","year":1,"kind":"k","added":"1","tags":["2026-12-24T07:05:00"],` +
				`"files":[{"quality":"q","url":"/u","size":"1","seeds":1}]}]}}`)
		}, "unsupported-json-array"},
		{"missing attribute fails without missingAttributeEqualsNoResults", "tern.yml", 1, func(c *goldenCase) {
			c.Body = json.RawMessage(`{"meta":{"total":1},"results":[{"title":"private-fixture-value"}]}`)
		}, "rows-attribute"},
		{"null attribute", "tern.yml", 1, func(c *goldenCase) {
			c.Body = json.RawMessage(`{"meta":{"total":1},"results":[{"torrent":null}]}`)
		}, "unsupported-json-row"},
		{"array attribute without multiple", "tern.yml", 1, func(c *goldenCase) {
			c.Body = json.RawMessage(`{"meta":{"total":1},"results":[{"torrent":[{}]}]}`)
		}, "invalid-row"},
		{"float array item", "tern.yml", 1, func(c *goldenCase) {
			c.Body = json.RawMessage(`{"meta":{"total":1},"results":[{"title":"t","cats":[1.5],"torrent":{"link":"/l","peers":{"seed":1,"leech":1},"bytes":1}}]}`)
		}, "unsupported-json-array"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			manifest := loadJSONArrayCases(t)
			cases := manifest.Definitions[tc.file]
			tc.change(&cases[tc.index])
			r, data := runJSONArrayInventory(t, manifest)
			index := 0
			if tc.file == "tern.yml" {
				index = 1
			}
			f := r.Files[index].Fixtures
			if r.failedFiles() != 1 || f.Passed != len(cases)-1 || len(f.Failures) != 1 || f.Failures[0] != (fixtureFailure{tc.index + 1, tc.kind}) {
				t.Fatalf("report %s", data)
			}
		})
	}
}

func TestJSONArrayRecordedFixtures(t *testing.T) {
	manifest := loadJSONArrayCases(t)
	dir := t.TempDir()
	for name, cases := range manifest.Definitions {
		def, err := os.ReadFile(filepath.Join(jsonArraysDefinitions, name))
		if err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(recordedFixture{Tree: jsonArraysTree, Definition: name, Blob: hex.EncodeToString(objectID("blob", def)), Cases: cases})
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(dir, name+".json"), data)
	}
	r, data := runRecordedInventory(t, jsonArraysDefinitions, jsonArraysTree, dir, testTreeID(t, dir))
	s := r.Recorded
	if r.failedFiles() != 0 || s == nil || s.Covered != 2 || s.Passed != 2 || s.Cases != 4 || s.CasesPassed != 4 ||
		s.Templates != 4 || s.TemplatesRendered != 4 {
		t.Fatalf("report %s", data)
	}
	for _, v := range jsonArrayValues {
		if strings.Contains(data, v) {
			t.Fatalf("report leaks %q: %s", v, data)
		}
	}
}

func TestJoinJSONArray(t *testing.T) {
	decode := func(s string) []any {
		var list []any
		dec := json.NewDecoder(strings.NewReader(s))
		dec.UseNumber()
		if err := dec.Decode(&list); err != nil {
			t.Fatal(err)
		}
		return list
	}
	for _, tc := range []struct{ body, want, kind string }{
		{`[]`, "", ""},
		{`["a"," b ",null,true,false,-0,9223372036854775807]`, "a, b ,,True,False,0,9223372036854775807", ""},
		{`["2026-12-24 07:05:00","2026-12-24"]`, "2026-12-24 07:05:00,2026-12-24", ""},
		{`["2026-12-24T07:05:00Z"]`, "", "unsupported-json-array"},
		{`["/Date(0)/"]`, "", "unsupported-json-array"},
		{`[1.0]`, "", "unsupported-json-array"},
		{`[1e2]`, "", "unsupported-json-array"},
		{`[9223372036854775808]`, "", "unsupported-json-array"},
		{`[[1]]`, "", "unsupported-json-array"},
		{`[{}]`, "", "unsupported-json-array"},
		{"[" + strings.Repeat(`1,`, maxJSONArrayItems) + "1]", "", "response-limit"},
		{`["` + strings.Repeat("x", maxFilterValueBytes) + `","y"]`, "", "response-limit"},
	} {
		got, kind := joinJSONArray(decode(tc.body))
		if got != tc.want || kind != tc.kind {
			t.Errorf("%.40s: got %q, %q", tc.body, got, kind)
		}
	}
	if _, kind := joinJSONArray(decode(`["` + strings.Repeat("x", maxFilterValueBytes) + `"]`)); kind != "" {
		t.Errorf("value at the limit: %q", kind)
	}
}

func TestJSONParentSelectors(t *testing.T) {
	const fields = "\n  fields:\n    title: {selector: ..t}\n    download: {selector: .d}\n"
	for _, tc := range []struct {
		name, rows, extra, body, want, kind string
	}{
		{"parent without attribute reads the row", "{selector: r}", "", `{"r":[{"t":"a","d":"/1"}]}`, "a [] 0 map[]", ""},
		{"attribute object", "{selector: r, attribute: x.y}", "", `{"r":[{"t":"a","x":{"y":{"d":"/1","t":"inner"}}}]}`, "a [] 0 map[]", ""},
		{"missing attribute skipped", "{selector: r, attribute: x, missingAttributeEqualsNoResults: true}", "",
			`{"r":[{"t":"a"},{"t":"b","x":{"d":"/2"}}]}`, "b [] 0 map[]", ""},
		{"attribute through a scalar is missing", "{selector: r, attribute: x.y, missingAttributeEqualsNoResults: true}", "",
			`{"r":[{"t":"a","x":"s"}]}`, "", ""},
		{"null attribute is not skipped", "{selector: r, attribute: x, missingAttributeEqualsNoResults: true}", "",
			`{"r":[{"t":"a","x":null}]}`, "", "unsupported-json-row"},
		{"multiple without attribute over an empty row", "{selector: r, multiple: true}", "", `{"r":[{}]}`, "", ""},
		{"multiple without attribute over a row", "{selector: r, multiple: true}", "", `{"r":[{"t":"a"}]}`, "", "invalid-row"},
		{"array value", "{selector: r}", "    seeders: {selector: s, filters: [{name: regexp, args: '(\\d+)$'}]}\n",
			`{"r":[{"t":"a","d":"/1","s":[" 1",2," 3 "]}]}`, "a [] 0 map[seeders:3]", ""},
		{"empty array leaves an optional field to its default", "{selector: r}", "    seeders: {selector: s, optional: true, default: 4}\n",
			`{"r":[{"t":"a","d":"/1","s":[]}]}`, "a [] 0 map[seeders:4]", ""},
		{"array case", "{selector: r}", "    category: {selector: ..c, case: {'1,2': 2000, '*': 8000}}\n",
			`{"r":[{"t":"a","d":"/1","c":[1,2]},{"t":"b","d":"/2","c":[2,1]}]}`, "a [2000] 0 map[]|b [8000] 0 map[]", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			search := "search:\n  rows: " + tc.rows + fields + tc.extra
			got, kind := summarize(t, search, tc.body, "json", cardigann.SearchValues{})
			if got != tc.want || kind != tc.kind {
				t.Fatalf("releases %q, failure %q", got, kind)
			}
		})
	}
	// Expansion past the row limit fails the response.
	files := strings.Repeat(`{"t":"a","d":"/1"},`, maxResponseRows) + `{"t":"a","d":"/1"}`
	search := "search:\n  rows: {selector: r, attribute: f, multiple: true}" + fields
	if _, kind := summarize(t, search, `{"r":[{"f":[`+files+`]}]}`, "json", cardigann.SearchValues{}); kind != "response-limit" {
		t.Fatalf("failure %q", kind)
	}
}

func TestJSONSelectorSyntax(t *testing.T) {
	for _, tc := range []struct {
		selector string
		path     []string
		parent   bool
		ok       bool
	}{
		{"a.b", []string{"a", "b"}, false, true},
		{".a", []string{"a"}, false, true},
		{"..a.b", []string{"a", "b"}, true, true},
		{"...a", []string{"a"}, true, true},
		{"", nil, false, false},
		{"..", nil, true, false},
		{"a..b", nil, false, false},
		{"..a[0]", []string{"a", "[0]"}, true, true},
		{"files[0].name", []string{"files", "[0]", "name"}, false, true},
		{"$[0].id", []string{"[0]", "id"}, false, true},
		{"$.a[1][2]", []string{"a", "[1]", "[2]"}, false, true},
		{":has(a)", []string{}, false, true},
		{"a[-1]", nil, false, false},
		{"a[*]", nil, false, false},
		{"a['b']", nil, false, false},
		{"a.[0]", nil, false, false},
		{"$[0]a", nil, false, false},
		{"a:first(b)", nil, false, false},
		{"a:has()", nil, false, false},
		{"a:has(b) c", nil, false, false},
	} {
		selection, parent, kind := compileJSONFieldSelection(tc.selector)
		path, ok := selection.path, kind == ""
		if ok != tc.ok || ok && (strings.Join(path, "/") != strings.Join(tc.path, "/") || parent != tc.parent) {
			t.Errorf("%q: %q %v %v", tc.selector, path, parent, ok)
		}
	}
}

func TestHTMLRowsAttributeStaysUnsupported(t *testing.T) {
	const fields = "\n  fields:\n    title: {selector: td}\n    download: {selector: a, attribute: href}"
	for _, tc := range []struct{ rows, kind string }{
		{"{selector: tr, attribute: x}", "unsupported-rows-attribute"},
		{"{selector: tr, multiple: true}", "unsupported-rows-multiple"},
	} {
		_, kind := extractReleases(htmlSearch(t, "search:\n  rows: "+tc.rows+fields), goldenCase{ResponseURL: "https://fixture.invalid", Body: jsonString("<table></table>")}, "html")
		if kind != tc.kind {
			t.Errorf("%s: failure %q, want %q", tc.rows, kind, tc.kind)
		}
	}
}

func TestJSONIndexAndPseudoSelectors(t *testing.T) {
	const tail = "\n    download: {selector: d}\n"
	for _, tc := range []struct{ name, rows, title, body, want, kind string }{
		{"index", "{selector: 'r[0].list'}", "{selector: 'f[1].n'}", `{"r":[{"list":[{"f":[{},{"n":"a"}],"d":"/1"}]}]}`, "a [] 0 map[]", ""},
		{"index out of range is missing", "{selector: r}", "{selector: 'f[1]'}", `{"r":[{"f":["a"],"d":"/1"}]}`, "", "invalid-field"},
		{"index into an object is missing", "{selector: r}", "{selector: 'f[0]'}", `{"r":[{"f":{"0":"a"},"d":"/1"}]}`, "", "invalid-field"},
		{"contains", "{selector: r}", "{selector: 'n:contains(Only Upload)', optional: true, default: none}",
			`{"r":[{"n":"Only Upload x","d":"/1"},{"n":"only upload","d":"/2"}]}`, "Only Upload x [] 0 map[]|none [] 0 map[]", ""},
		{"contains quotes are literal", "{selector: r}", `{selector: 'n:not(:contains("a"))'}`, `{"r":[{"n":"a","d":"/1"}]}`, "a [] 0 map[]", ""},
		{"has contains", "{selector: r}", "{selector: 'm.p:has(:contains(http))', optional: true, default: none}",
			`{"r":[{"m":{"p":"http://x"},"d":"/1"},{"m":{},"d":"/2"}]}`, "http://x [] 0 map[]|none [] 0 map[]", ""},
		{"rows filters", "{selector: 'r:has(k):not(n:contains(1)):not(n:contains(.))'}", "{selector: t}",
			`{"r":[{"t":"a","k":null,"n":0,"d":"/1"},{"t":"b","n":0},{"t":"c","k":1,"n":12},{"t":"d","k":1,"n":0.5},{"t":"e","k":1,"n":2.0,"d":"/5"},{"t":"f","k":1,"d":"/6"}]}`,
			"a [] 0 map[]|e [] 0 map[]|f [] 0 map[]", ""},
		{"rows root", "{selector: '$'}", "{selector: t}", `[{"t":"a","d":"/1"}]`, "a [] 0 map[]", ""},
		{"rows count with index", "{selector: '$', count: {selector: '$[0].t'}}", "{selector: t}", `[{"t":"0","d":"/1"}]`, "", ""},
		{"templated rows", "{selector: 'r{{ if .Config.user }}:has(u:contains({{ .Config.user }})){{ else }}{{ end }}'}", "{selector: u}",
			`{"r":[{"u":"bob","d":"/1"},{"u":"ann","d":"/2"}]}`, "ann [] 0 map[]", ""},
		{"contains over an object", "{selector: 'r:contains(a)'}", "{selector: t}", `{"r":[{}]}`, "", "unsupported-json-selector"},
		{"rendered selector outside the subset", "{selector: '{{ .Config.sel }}'}", "{selector: t}", `{"r":[]}`, "", "invalid-rendered-selector"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			search := "search:\n  rows: " + tc.rows + "\n  fields:\n    title: " + tc.title + tail
			values := cardigann.SearchValues{Config: map[string]string{"user": "ann", "sel": "r[*]"}}
			got, kind := summarize(t, search, tc.body, "json", values)
			if got != tc.want || kind != tc.kind {
				t.Fatalf("releases %q, failure %q", got, kind)
			}
		})
	}
}
