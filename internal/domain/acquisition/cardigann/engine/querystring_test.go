package engine

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/cardigann"
)

// Generated independently with git hash-object and git mktree --missing on
// testdata/querystring/definitions.
const queryStringTree = "4450327f67ae4dcbb8a5e2c95987c4d99a67330d"

const queryStringDefinitions = "testdata/querystring/definitions"

// queryStringValues lists strings from the querystring fixtures that must
// never appear in a report.
var queryStringValues = []string{"Ouzel Alpha", "Pipit One", "ouzel.invalid", "pipit.invalid", "AA11", "private-fixture-value"}

func loadQueryStringCases(t *testing.T) *goldenManifest {
	t.Helper()
	manifest, err := loadCases("testdata/querystring/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	return manifest
}

func runQueryStringInventory(t *testing.T, manifest *goldenManifest) (report, string) {
	t.Helper()
	r, err := inventoryWithOptions(queryStringDefinitions, queryStringTree, true,
		scanOptions{validate: true, render: true, fixtures: manifest, blockers: true})
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range queryStringValues {
		if strings.Contains(string(data), v) {
			t.Fatalf("report leaks %q: %s", v, data)
		}
	}
	return r, string(data)
}

func TestQueryStringFixtures(t *testing.T) {
	r, data := runQueryStringInventory(t, loadQueryStringCases(t))
	if len(r.Files) != 2 || r.failedFiles() != 0 {
		t.Fatalf("report %s", data)
	}
	for i, want := range []struct {
		file              string
		candidates, cases int
	}{
		{"ouzel.yml", 2, 2},
		{"pipit.yml", 2, 2},
	} {
		f := r.Files[i]
		if f.File != want.file || f.Validation == nil || f.Validation.Errors+f.Validation.Warnings != 0 ||
			f.Candidates != want.candidates || f.Compiled != want.candidates || f.Render.Rendered != want.candidates ||
			f.Fixtures.Cases != want.cases || f.Fixtures.Passed != want.cases || f.Blockers == nil || !f.Blockers.Ready {
			t.Fatalf("file %d report %s", i, data)
		}
	}
	if s := r.Blockers; s == nil || s.Definitions != 2 || s.Ready != 2 || len(s.DefinitionsByKind) != 0 {
		t.Fatalf("blocker summary %s", data)
	}
	if _, again := runQueryStringInventory(t, loadQueryStringCases(t)); again != data {
		t.Fatal("nondeterministic report")
	}
}

func TestQueryStringFixtureFailures(t *testing.T) {
	for _, tc := range []struct {
		name, file string
		index      int
		change     func(*goldenCase)
		kind       string
	}{
		{"required JSON value without a query", "pipit.yml", 0, func(c *goldenCase) {
			c.Body = json.RawMessage(`{"results":[{"name":"private-fixture-value","link":"/dl/1.torrent"}]}`)
		}, "invalid-field"},
		{"required JSON value without the parameter", "pipit.yml", 0, func(c *goldenCase) {
			c.Body = json.RawMessage(`{"results":[{"name":"private-fixture-value","link":"/dl?category=1"}]}`)
		}, "invalid-field"},
		{"escape that is not UTF-8", "pipit.yml", 0, func(c *goldenCase) {
			c.Body = json.RawMessage(`{"results":[{"name":"n","link":"/dl?category[0]=1","magnet":"magnet:?xt=%FF"}]}`)
		}, "unsupported-querystring"},
		{"undecodable later segment", "pipit.yml", 0, func(c *goldenCase) {
			c.Body = json.RawMessage(`{"results":[{"name":"n","link":"/dl?category[0]=1&x=%C3"}]}`)
		}, "unsupported-querystring"},
		{"first parameter value wins", "pipit.yml", 0, func(c *goldenCase) {
			c.Body = json.RawMessage(strings.Replace(string(c.Body), "category%5B0%5D=4000&", "", 1))
		}, "releases-mismatch"},
		{"seeds decoded from a percent escape", "ouzel.yml", 0, func(c *goldenCase) {
			c.Body = jsonString(strings.Replace(mustString(t, c.Body), "seeds=%37", "seeds=%38", 1))
		}, "releases-mismatch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			manifest := loadQueryStringCases(t)
			cases := manifest.Definitions[tc.file]
			tc.change(&cases[tc.index])
			r, data := runQueryStringInventory(t, manifest)
			index := 0
			if tc.file == "pipit.yml" {
				index = 1
			}
			f := r.Files[index].Fixtures
			if r.failedFiles() != 1 || f.Passed != len(cases)-1 || len(f.Failures) != 1 || f.Failures[0] != (fixtureFailure{tc.index + 1, tc.kind}) {
				t.Fatalf("report %s", data)
			}
		})
	}
}

func mustString(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestQueryStringRecordedFixtures(t *testing.T) {
	manifest := loadQueryStringCases(t)
	dir := t.TempDir()
	for name, cases := range manifest.Definitions {
		def, err := os.ReadFile(filepath.Join(queryStringDefinitions, name))
		if err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(recordedFixture{Tree: queryStringTree, Definition: name, Blob: hex.EncodeToString(objectID("blob", def)), Cases: cases})
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(dir, name+".json"), data)
	}
	r, data := runRecordedInventory(t, queryStringDefinitions, queryStringTree, dir, testTreeID(t, dir))
	s := r.Recorded
	if r.failedFiles() != 0 || s == nil || s.Covered != 2 || s.Passed != 2 || s.Cases != 4 || s.CasesPassed != 4 ||
		s.Templates != 4 || s.TemplatesRendered != 4 {
		t.Fatalf("report %s", data)
	}
	for _, v := range queryStringValues {
		if strings.Contains(data, v) {
			t.Fatalf("report leaks %q: %s", v, data)
		}
	}
}

func TestQueryArgument(t *testing.T) {
	for _, tc := range []struct {
		value, name, want string
		err               error
	}{
		{"/b?cat=1&cat=2", "cat", "1", nil},
		{"/b?CAT=1&cat=2", "cat", "1", nil},
		{"/b?cat=1", "CAT", "1", nil},
		{"/b?x=1#cat=2", "cat", "", errFilterThrows},
		{"/b?cat=3#frag", "cat", "3", nil},
		{"?cat=4", "cat", "4", nil},
		{"/b??cat=5", "cat", "5", nil},
		{"/b?a?cat=6", "cat", "", errFilterThrows},
		{"/b?a=1?&cat=6", "cat", "6", nil},
		{"/b?&&cat=7&", "cat", "7", nil},
		{"/b?cat", "cat", "", nil},
		{"/b?cat=", "cat", "", nil},
		{"/b?cat==8", "cat", "=8", nil},
		{"/b?=9", "", "9", nil},
		{"/b?q=a+b%2Bc", "q", "a b+c", nil},
		{"/b?q=%zz%4", "q", "%zz%4", nil},
		{"/b?q=%25%34%31", "q", "%41", nil},
		{"/b?q=%E2%9C%93", "q", "\u2713", nil},
		{"/b?category%5B0%5D=10", "category[0]", "10", nil},
		{"/b?categories[]=11", "categories[]", "11", nil},
		{"/b?\u0131d=12", "ID", "", errQueryUnsupported},
		{"/b?\u00e9=13", "\u00c9", "", errQueryUnsupported},
		{"/b?\u00e9X=14", "\u00e9x", "14", nil},
		{"/b?\u00e9=1&cat=15", "cat", "15", nil},
		{"/b", "cat", "", errFilterThrows},
		{"", "cat", "", errFilterThrows},
		{"/b?dog=1", "cat", "", errFilterThrows},
		{"/b?", "cat", "", errFilterThrows},
		{"/b?q=%FF", "q", "", errQueryUnsupported},
		{"/b?cat=1&q=%C3", "cat", "", errQueryUnsupported},
		{"/b?%C3=1&cat=2", "cat", "", errQueryUnsupported},
	} {
		got, err := queryArgument(tc.value, tc.name)
		if got != tc.want || !errors.Is(err, tc.err) || (tc.err == nil) != (err == nil) {
			t.Errorf("%q %q: got %q, %v", tc.value, tc.name, got, err)
		}
	}
}

func TestQueryStringFilterDefinitions(t *testing.T) {
	const prefix = "search:\n  rows: {selector: r}\n  fields:\n    title: {selector: t}\n    download: {selector: d}\n"
	for _, tc := range []struct {
		name, field, body, want, kind string
	}{
		{"list arguments", "    seeders: {selector: d, filters: [{name: querystring, args: [s]}]}\n", `{"r":[]}`, "", "unsupported-filter"},
		{"missing arguments", "    seeders: {selector: d, filters: [{name: querystring}]}\n", `{"r":[]}`, "", "unsupported-filter"},
		{"number argument", "    seeders: {selector: d, filters: [{name: querystring, args: 1}]}\n", `{"r":[]}`, "", "unsupported-filter"},
		{"long argument", "    seeders: {selector: d, filters: [{name: querystring, args: " + strings.Repeat("s", maxQueryParamBytes+1) + "}]}\n",
			`{"r":[]}`, "", "unsupported-filter"},
		{"template text in the argument is literal", "    seeders: {selector: d, filters: [{name: querystring, args: '{{.X}}'}]}\n",
			`{"r":[{"t":"a","d":"/1?%7B%7B.X%7D%7D=4"}]}`, "a [] 0 map[seeders:4]", ""},
		{"chained with regexp", "    seeders: {selector: d, filters: [{name: querystring, args: s}, {name: regexp, args: '(\\d+)'}]}\n",
			`{"r":[{"t":"a","d":"/1?s=x5y"}]}`, "a [] 0 map[seeders:5]", ""},
		{"optional throw ignores the default", "    seeders: {selector: d, optional: true, default: 3, filters: [{name: querystring, args: s}]}\n",
			`{"r":[{"t":"a","d":"/1"}]}`, "a [] 0 map[]", ""},
		{"optional blank uses the default", "    seeders: {selector: d, optional: true, default: 3, filters: [{name: querystring, args: s}]}\n",
			`{"r":[{"t":"a","d":"/1?s="}]}`, "a [] 0 map[seeders:3]", ""},
		{"blank download drops the row", "    _x: {selector: t}\n", `{"r":[]}`, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, kind := summarize(t, prefix+tc.field, tc.body, "json", cardigann.SearchValues{})
			if got != tc.want || kind != tc.kind {
				t.Fatalf("releases %q, failure %q", got, kind)
			}
		})
	}
	// A querystring filter that leaves the title blank drops the row.
	search := "search:\n  rows: {selector: r}\n  fields:\n    title: {selector: d, filters: [{name: querystring, args: n}]}\n    download: {selector: d}\n"
	if got, kind := summarize(t, search, `{"r":[{"d":"/1?n="},{"d":"/2?n=b"}]}`, "json", cardigann.SearchValues{}); got != "b [] 0 map[]" || kind != "" {
		t.Fatalf("releases %q, failure %q", got, kind)
	}
}
