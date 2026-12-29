package engine

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/cardigann"
	"github.com/gpdl49/bonnyread/internal/platform/dotnetregex"
	"go.yaml.in/yaml/v4"
)

// Generated independently with git hash-object and git mktree --missing on
// testdata/stringfilters/definitions.
const stringFiltersTree = "d242e6ac9abee959079ef8356d515d2e64b19d05"

const stringFiltersDefinitions = "testdata/stringfilters/definitions"

// stringFilterValues lists strings from the string filter fixtures that must
// never appear in a report.
var stringFilterValues = []string{"Dunlin", "Avocet", "dunlin.invalid", "avocet.invalid", "NOGRP", "private-fixture-value"}

func loadStringFilterCases(t *testing.T) *goldenManifest {
	t.Helper()
	manifest, err := loadCases("testdata/stringfilters/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	return manifest
}

func runStringFilterInventory(t *testing.T, manifest *goldenManifest) (report, string) {
	t.Helper()
	r, err := inventoryWithOptions(stringFiltersDefinitions, stringFiltersTree, true,
		scanOptions{validate: true, render: true, fixtures: manifest, blockers: true})
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range stringFilterValues {
		if strings.Contains(string(data), v) {
			t.Fatalf("report leaks %q: %s", v, data)
		}
	}
	return r, string(data)
}

func TestStringFilterFixtures(t *testing.T) {
	r, data := runStringFilterInventory(t, loadStringFilterCases(t))
	if len(r.Files) != 2 || r.failedFiles() != 0 {
		t.Fatalf("report %s", data)
	}
	for i, file := range []string{"avocet.yml", "dunlin.yml"} {
		f := r.Files[i]
		if f.File != file || f.Validation == nil || f.Validation.Errors+f.Validation.Warnings != 0 ||
			f.Fixtures.Cases != 2 || f.Fixtures.Passed != 2 || !f.Blockers.Ready {
			t.Fatalf("file %d report %s", i, data)
		}
	}
	if _, again := runStringFilterInventory(t, loadStringFilterCases(t)); again != data {
		t.Fatal("nondeterministic report")
	}
}

func TestStringFilterFixtureFailures(t *testing.T) {
	long := strings.Repeat("x", maxFilterValueBytes-3)
	for _, tc := range []struct {
		name, file string
		change     func(*goldenCase)
		kind       string
	}{
		{"replacement output is not rescanned", "dunlin.yml", func(c *goldenCase) {
			// Three spaces collapse to two, not one.
			c.Body = jsonString(strings.Replace(mustString(t, c.Body), "Dunlin..Beta", "Dunlin. .Beta", 1))
		}, "releases-mismatch"},
		{"append past the value limit", "avocet.yml", func(c *goldenCase) {
			c.Body = json.RawMessage(`{"items":[{"id":1,"name":"` + long + `","group":"GRP"}]}`)
		}, "filter-regex-limit"},
		{"templated group read from .Result", "avocet.yml", func(c *goldenCase) {
			c.Body = json.RawMessage(strings.Replace(string(c.Body), `"group": "GRP"`, `"group": "GRP2"`, 1))
		}, "releases-mismatch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			manifest := loadStringFilterCases(t)
			cases := manifest.Definitions[tc.file]
			tc.change(&cases[0])
			r, data := runStringFilterInventory(t, manifest)
			index := 0
			if tc.file == "dunlin.yml" {
				index = 1
			}
			f := r.Files[index].Fixtures
			if r.failedFiles() != 1 || f.Passed != len(cases)-1 || len(f.Failures) != 1 || f.Failures[0] != (fixtureFailure{1, tc.kind}) {
				t.Fatalf("report %s", data)
			}
		})
	}
}

func TestStringFilterRecordedFixtures(t *testing.T) {
	manifest := loadStringFilterCases(t)
	dir := t.TempDir()
	for name, cases := range manifest.Definitions {
		def, err := os.ReadFile(filepath.Join(stringFiltersDefinitions, name))
		if err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(recordedFixture{Tree: stringFiltersTree, Definition: name, Blob: hex.EncodeToString(objectID("blob", def)), Cases: cases})
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(dir, name+".json"), data)
	}
	r, data := runRecordedInventory(t, stringFiltersDefinitions, stringFiltersTree, dir, testTreeID(t, dir))
	if s := r.Recorded; r.failedFiles() != 0 || s == nil || s.Passed != 2 || s.CasesPassed != 4 || s.Templates != s.TemplatesRendered {
		t.Fatalf("report %s", data)
	}
	for _, v := range stringFilterValues {
		if strings.Contains(data, v) {
			t.Fatalf("report leaks %q: %s", v, data)
		}
	}
}

func TestStringFilterDefinitions(t *testing.T) {
	const prefix = "search:\n  rows: {selector: r}\n  fields:\n    download: {selector: d}\n"
	big := strings.Repeat("y", maxFilterRegexArgBytes+1)
	for _, tc := range []struct {
		name, title, body, want, kind string
	}{
		{"numbers and booleans are verbatim", "{selector: t, filters: [{name: replace, args: [1, 2.50]}, {name: append, args: true}]}",
			`{"r":[{"t":"a1","d":"/1"}]}`, "a2.50true [] 0 map[]", ""},
		{"empty append is a no-op", "{selector: t, filters: [{name: append, args: ''}]}", `{"r":[{"t":"a","d":"/1"}]}`, "a [] 0 map[]", ""},
		{"empty replacement removes", "{selector: t, filters: [{name: replace, args: ['-', '']}]}", `{"r":[{"t":"a-b-","d":"/1"}]}`, "ab [] 0 map[]", ""},
		{"replace is ordinal and case-sensitive", "{selector: t, filters: [{name: replace, args: ['A', 'z']}]}", `{"r":[{"t":"aAÀ","d":"/1"}]}`, "azÀ [] 0 map[]", ""},
		{"replace is non-overlapping left to right", "{selector: t, filters: [{name: replace, args: ['aa', 'b']}]}", `{"r":[{"t":"aaa","d":"/1"}]}`, "ba [] 0 map[]", ""},
		{"replacement is not rescanned", "{selector: t, filters: [{name: replace, args: ['a', 'aa']}]}", `{"r":[{"t":"aba","d":"/1"}]}`, "aabaa [] 0 map[]", ""},
		{"literal closing braces stay literal", "{selector: t, filters: [{name: append, args: ' }}'}]}", `{"r":[{"t":"a","d":"/1"}]}`, "a }} [] 0 map[]", ""},
		{"whitespace-only template text is literal", "{selector: t, filters: [{name: append, args: ' '}, {name: append, args: b}]}", `{"r":[{"t":"a","d":"/1"}]}`, "a b [] 0 map[]", ""},
		{"replacement reads keywords", "{selector: t, filters: [{name: replace, args: ['?', '{{ .Keywords }}']}]}", `{"r":[{"t":"a?","d":"/1"}]}`, "akw [] 0 map[]", ""},
		{"empty oldValue throws for a required JSON field", "{selector: t, filters: [{name: replace, args: ['', 'x']}]}", `{"r":[{"t":"a","d":"/1"}]}`, "", "invalid-field"},
		{"empty oldValue throws only when applied", "{selector: t, optional: true, filters: [{name: replace, args: ['', 'x']}]}", `{"r":[{"d":"/1"}]}`, "", "invalid-release"},
		{"append list", "{selector: t, filters: [{name: append, args: [a]}]}", `{"r":[]}`, "", "unsupported-filter"},
		{"append map", "{selector: t, filters: [{name: append, args: {a: b}}]}", `{"r":[]}`, "", "unsupported-filter"},
		{"append without arguments", "{selector: t, filters: [{name: append}]}", `{"r":[]}`, "", "unsupported-filter"},
		{"append null", "{selector: t, filters: [{name: append, args: ~}]}", `{"r":[]}`, "", "unsupported-filter"},
		{"replace with one argument", "{selector: t, filters: [{name: replace, args: [a]}]}", `{"r":[]}`, "", "unsupported-filter"},
		{"replace with three arguments", "{selector: t, filters: [{name: replace, args: [a, b, c]}]}", `{"r":[]}`, "", "unsupported-filter"},
		{"replace with a scalar", "{selector: t, filters: [{name: replace, args: a}]}", `{"r":[]}`, "", "unsupported-filter"},
		{"replace with a null item", "{selector: t, filters: [{name: replace, args: [~, b]}]}", `{"r":[]}`, "", "unsupported-filter"},
		{"oversized argument", "{selector: t, filters: [{name: append, args: " + big + "}]}", `{"r":[]}`, "", "unsupported-filter"},
		{"malformed template argument", "{selector: t, filters: [{name: append, args: '{{ .Result.a '}]}", `{"r":[]}`, "", "field-syntax"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, kind := summarize(t, prefix+"    title: "+tc.title+"\n", tc.body, "json", cardigann.SearchValues{Keywords: "kw"})
			if got != tc.want || kind != tc.kind {
				t.Fatalf("releases %q, failure %q", got, kind)
			}
		})
	}
	// HTML: a templated append reads an earlier field, and filters run in
	// YAML order on the selected text.
	search := "search:\n  rows: {selector: li}\n  fields:\n    _n: {selector: i}\n    title: {selector: b, filters: [{name: append, args: '#{{ .Result._n }}'}, {name: replace, args: ['#', ' no. ']}]}\n    download: {selector: a, attribute: href}\n"
	if got, kind := summarize(t, search, `<ul><li><b>x</b><i>4</i><a href="/1">d</a></li></ul>`, "html", cardigann.SearchValues{}); got != "x no. 4 [] 0 map[]" || kind != "" {
		t.Fatalf("html releases %q, failure %q", got, kind)
	}
}

func compileOneStringFilter(t *testing.T, source string) *stringFilter {
	t.Helper()
	var node yaml.Node
	if err := yaml.Unmarshal([]byte(source), &node); err != nil {
		t.Fatal(err)
	}
	filter := node.Content[0]
	f, kind := compileStringFilter(stringValue(field(filter, "name")), field(filter, "args"))
	if kind != "" {
		t.Fatalf("compile %q: %s", source, kind)
	}
	return f.str
}

func TestStringFilterLimits(t *testing.T) {
	values := cardigann.SearchValues{}
	appendX := compileOneStringFilter(t, "{name: append, args: x}")
	atLimit := strings.Repeat("a", maxFilterValueBytes-1)
	if got, err := appendX.apply(atLimit, values); err != nil || len(got) != maxFilterValueBytes {
		t.Fatalf("append to the limit: %d, %v", len(got), err)
	}
	if _, err := appendX.apply(atLimit+"a", values); !errors.Is(err, dotnetregex.ErrReplaceLimit) {
		t.Fatalf("append past the limit: %v", err)
	}
	// Chained appends are checked at every step, so repeated growth stops at
	// the limit instead of compounding.
	chain := []releaseFilter{{str: appendX}, {str: appendX}}
	if _, err := applyFieldFilters(chain, strings.Repeat("a", maxFilterValueBytes-1), values, time.Now().Add(time.Minute), clock{}); !errors.Is(err, dotnetregex.ErrReplaceLimit) {
		t.Fatalf("chained append: %v", err)
	}
	// A rendered argument counts toward the same limit.
	templated := compileOneStringFilter(t, "{name: append, args: '{{ .Keywords }}{{ .Keywords }}'}")
	half := strings.Repeat("k", maxFilterValueBytes/4)
	if _, err := templated.apply(strings.Repeat("a", maxFilterValueBytes/2+1), cardigann.SearchValues{Keywords: half}); !errors.Is(err, dotnetregex.ErrReplaceLimit) {
		t.Fatalf("templated append: %v", err)
	}
	// Replacement growth is computed before allocating the result.
	grow := compileOneStringFilter(t, "{name: replace, args: [a, '"+strings.Repeat("b", 64)+"']}")
	many := strings.Repeat("a", 1024)
	if _, err := grow.apply(many, values); !errors.Is(err, dotnetregex.ErrReplaceLimit) {
		t.Fatalf("replace growth: %v", err)
	}
	if allocs := testing.AllocsPerRun(20, func() { _, _ = grow.apply(many, values) }); allocs > 1 {
		t.Fatalf("over-limit replace allocated %v times", allocs)
	}
	fits := strings.Repeat("a", 512)
	if got, err := grow.apply(fits, values); err != nil || len(got) != maxFilterValueBytes {
		t.Fatalf("replace to the limit: %d, %v", len(got), err)
	}
	if got, err := grow.apply(fits+"a", values); err == nil {
		t.Fatalf("replace past the limit: %d", len(got))
	}
	// Shrinking or same-length replacements never hit the limit.
	shrink := compileOneStringFilter(t, "{name: replace, args: [aa, b]}")
	if got, err := shrink.apply(strings.Repeat("a", maxFilterValueBytes), values); err != nil || len(got) != maxFilterValueBytes/2 {
		t.Fatalf("shrinking replace: %d, %v", len(got), err)
	}
	// A failing template render is a fixed template code.
	bad := compileOneStringFilter(t, "{name: replace, args: [a, '{{ re_replace .Keywords \"a\" \""+strings.Repeat("z", 8000)+"\" }}']}")
	if _, err := bad.apply("a", cardigann.SearchValues{Keywords: strings.Repeat("a", 64)}); err == nil {
		t.Fatal("render past the template output limit succeeded")
	} else if kind, ok := isFilterTemplateError(err); !ok || kind != "field-limit" {
		t.Fatalf("render failure %v %q", err, kind)
	}
}

func TestMoreStringFilters(t *testing.T) {
	values := cardigann.SearchValues{Keywords: "kw", Result: map[string]string{"x": "X"}}
	for _, tc := range []struct {
		filter, in, want string
		err              error
	}{
		{"{name: prepend, args: 'p-'}", "v", "p-v", nil},
		{"{name: prepend, args: '{{ .Result.x }} {{ .Keywords }} '}", "v", "X kw v", nil},
		{"{name: split, args: ['|', 1]}", "a|b|c", "b", nil},
		{"{name: split, args: [/, -1]}", "a/b/", "", nil},
		{"{name: split, args: [ab, ' +1 ']}", "xaybz", "ybz", nil},
		{"{name: split, args: ['|', 3]}", "a|b|c", "", errConversionThrows},
		{"{name: split, args: ['|', -4]}", "a|b|c", "", errConversionThrows},
		{"{name: split, args: ['', 0]}", "a", "", errConversionThrows},
		{"{name: trim}", " \u00a0\ta b\r\n", "a b", nil},
		{"{name: trim, args: ~}", " a ", "a", nil},
		{"{name: trim, args: xy}", "xxaxyxx", "axy", nil},
		{"{name: trim, args: ''}", "a", "", errConversionThrows},
		{"{name: tolower}", "AbÀİ", "abàİ", nil},
		{"{name: toupper, args: ignored}", "abàıß", "ABÀıß", nil},
		{"{name: urlencode}", "a b+c&d=é-_.!*()'~", "a+b%2Bc%26d%3D%C3%A9-_.!*()%27%7E", nil},
		{"{name: urldecode}", "a+b%2Bc%C3%A9%zz%4", "a b+cé%zz%4", nil},
		{"{name: urldecode}", "%E9", "", errEncodingUnsupported},
		{"{name: htmldecode}", "&lt;&amp;amp;&eacute;&apos;&#65;&#x42;&hellip;", "<&amp;é'AB…", nil},
		{"{name: htmldecode}", "&amp &colon; &#xD800; &#1114112; &nope;", "&amp &colon; &#xD800; &#1114112; &nope;", nil},
		{"{name: diacritics, args: replace}", "ŠĐĆŽ - šđčćž é", "SĐCZ - sđccz e", nil},
		{"{name: validate, args: 'Drama, Sci-Fi, War, Drama'}", "war / DRAMA (drama); Other", "drama, war", nil},
		{"{name: validate, args: '(.*)'}", "anything", "", nil},
		{"{name: validate, args: ''}", "x", "", nil},
	} {
		got, err := compileOneStringFilter(t, tc.filter).apply(tc.in, values)
		if got != tc.want || !errors.Is(err, tc.err) {
			t.Errorf("%s %q: got %q, %v", tc.filter, tc.in, got, err)
		}
	}
	for _, filter := range []string{
		"{name: prepend}", "{name: prepend, args: [a]}", "{name: split, args: '|'}", "{name: split, args: ['|']}",
		"{name: split, args: ['|', x]}", "{name: split, args: ['|', 1, 2]}", "{name: split, args: ['😀', 0]}",
		"{name: trim, args: [a]}", "{name: tolower, args: {a: b}}", "{name: diacritics, args: strip}", "{name: validate, args: [a]}",
	} {
		var node yaml.Node
		if err := yaml.Unmarshal([]byte("["+filter+"]"), &node); err != nil {
			t.Fatal(err)
		}
		if _, kind := compileReleaseFilters(node.Content[0], maxReleaseFilters); kind != "unsupported-filter" {
			t.Errorf("%s: kind %q", filter, kind)
		}
	}
	// Expanding filters stop at the value limit.
	for _, filter := range []string{"{name: prepend, args: x}", "{name: urlencode}"} {
		if _, err := compileOneStringFilter(t, filter).apply(strings.Repeat("&", maxFilterValueBytes), values); !errors.Is(err, dotnetregex.ErrReplaceLimit) {
			t.Errorf("%s: %v", filter, err)
		}
	}
}

func TestURLFiltersOutsideUTF8(t *testing.T) {
	const search = "search:\n  rows: {selector: r}\n  fields:\n    title: {selector: t, filters: [{name: urlencode}]}\n    download: {selector: d}\n"
	for _, tc := range []struct{ encoding, title, kind string }{
		{"windows-1251", "a b", ""},
		{"windows-1251", "ж", "unsupported-encoding"},
		{"UTF-8", "ж", ""},
	} {
		c := goldenCase{ResponseURL: "https://fixture.invalid", Body: json.RawMessage(`{"r":[{"t":"` + tc.title + `","d":"/1"}]}`), encoding: tc.encoding}
		if _, kind := extractReleases(htmlSearch(t, search), c, "json"); kind != tc.kind {
			t.Errorf("%s %q: %q", tc.encoding, tc.title, kind)
		}
	}
}
