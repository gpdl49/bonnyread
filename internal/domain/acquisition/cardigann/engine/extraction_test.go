package engine

// Ported from the closed duplicate PR #184: the extraction lane and
// selector/filter cases, adapted to this engine's names and error kinds.

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/cardigann"
)

// Generated independently with git write-tree on testdata/extraction/definitions.
const extractionTree = "19ec92b18703af94dcb05663cb095e802664ed99"

const extractionDefinitions = "testdata/extraction/definitions"

func TestExtractionFixtures(t *testing.T) {
	manifest, err := loadCases("testdata/extraction/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	r, err := inventoryWithOptions(extractionDefinitions, extractionTree, true,
		scanOptions{validate: true, render: true, blockers: true, fixtures: manifest})
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if r.failedFiles() != 0 || r.Blockers.Ready != 2 || len(r.Files) != 2 ||
		r.Files[0].Fixtures.Passed != 2 || r.Files[1].Fixtures.Passed != 2 {
		t.Fatalf("report %s", data)
	}
	for _, v := range []string{"Godwit", "Ruff Alpha", "godwit.invalid", "ruff.invalid"} {
		if strings.Contains(string(data), v) {
			t.Fatalf("report leaks %q: %s", v, data)
		}
	}
}

func TestJSONPseudoSelectors(t *testing.T) {
	const doc = `{"a":"Only Upload","b":{"c":null,"d":[{"e":0.5},{"e":1}]},"t":true,"n":1.0,"q":"say \"x\""}`
	var node any
	dec := json.NewDecoder(strings.NewReader(doc))
	dec.UseNumber()
	if err := dec.Decode(&node); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		selector string
		match    bool
		kind     string
	}{
		{"a:contains(Only Upload)", true, ""},
		{"a:contains(only)", false, ""},
		{"b:has(c)", true, ""}, // a null value is present
		{"b:has(x)", false, ""},
		{"b:not(x):has(d)", true, ""},
		{"b:has(d[0].e)", true, ""},
		{"b:has(d[2])", false, ""},
		{"b:has(d[1].e:has(:contains(1)))", true, ""},
		{"b:has(d[1].e:has(:contains(https)))", false, ""},
		{"b:has(d[0].e:contains(0.5))", true, ""},
		{"b:not(d[0].e:contains(.))", false, ""},
		{"b:not(d[1].e:contains(.))", true, ""},
		{":contains(x)", false, "unsupported-json-selector"},
		{"t:contains(True)", true, ""},
		{"n:contains(.)", false, ""}, // the double 1.0 prints as 1
		// Quotes are part of the text.
		{`q:contains("x")`, true, ""},
		{`a:not(:contains("O"))`, true, ""},
		{"b:contains(c)", false, "unsupported-json-selector"},
	} {
		path, pseudos, ok := compileJSONSelector(tc.selector, 0)
		if !ok {
			t.Errorf("%q rejected", tc.selector)
			continue
		}
		selected, found := lookupJSON(node, path)
		match, kind := matchJSONPseudos(selected, pseudos)
		if match = match && found; match != tc.match || kind != tc.kind {
			t.Errorf("%q: %v %q", tc.selector, match, kind)
		}
	}
	for _, selector := range []string{
		"a:", "a:has", "a:has()", "a:has(b", "a:has(b)c", "a:eq(1)", "a:not(b c)", "a:contains(x):", "a[", "a[]",
		"a[-1]", "a[*]", "a[0]b", "a:not(b:contains(1):has(c))",
		"a:has(b:has(c:has(d:has(e:has(f:has(g))))))", strings.Repeat("a", maxJSONSelectorBytes+1),
	} {
		if _, _, ok := compileJSONSelector(selector, 0); ok {
			t.Errorf("%q accepted", selector)
		}
	}
}

func TestSplitTrimPrependAndTemplatedReplacement(t *testing.T) {
	values := cardigann.SearchValues{Config: map[string]string{"with": "$0$0"}, Result: map[string]string{"p": "P-"}}
	for _, tc := range []struct{ filter, in, want, kind string }{
		{`{name: split, args: ["|", 1]}`, "a|b|c", "b", ""},
		{`{name: split, args: ["|x", -1]}`, "a|b|c", "c", ""},
		{`{name: split, args: ["|", 3]}`, "a|b|c", "", "throws"},
		{`{name: split, args: ["", 0]}`, "a", "", "throws"},
		{`{name: trim}`, " \u00a0a \t", "a", ""},
		{`{name: trim, args: "*x"}`, "**xa**", "xa", ""},
		{`{name: trim, args: ""}`, "a", "", "throws"},
		{`{name: prepend, args: "{{ .Result.p }}"}`, "v", "P-v", ""},
		{`{name: re_replace, args: ["b+", "{{ .Config.with }}"]}`, "abbc", "abbbbc", ""},
		{`{name: re_replace, args: ["b", "{{ .Config.absent }}"]}`, "abc", "ac", ""},
	} {
		filters, kind := compileReleaseFilters(htmlSearch(t, "search: ["+tc.filter+"]"), 1)
		if kind != "" {
			t.Errorf("%s: %s", tc.filter, kind)
			continue
		}
		got, err := applyFieldFilters(filters, tc.in, values, time.Now().Add(time.Second), newClock(nil))
		if tc.kind == "throws" {
			if err != errConversionThrows {
				t.Errorf("%s: %q %v", tc.filter, got, err)
			}
		} else if err != nil || got != tc.want {
			t.Errorf("%s: %q %v, want %q", tc.filter, got, err, tc.want)
		}
	}
	for filter, want := range map[string]string{
		`{name: split, args: x}`:                 "unsupported-filter",
		`{name: split, args: ["|", x]}`:          "unsupported-filter",
		`{name: trim, args: [x]}`:                "unsupported-filter",
		`{name: prepend, args: [x]}`:             "unsupported-filter",
		`{name: re_replace, args: ["(", "x"]}`:   "filter-regex-invalid",
		`{name: re_replace, args: ["a", "{{ "]}`: "field-syntax",
	} {
		if _, kind := compileReleaseFilters(htmlSearch(t, "search: ["+filter+"]"), 1); kind != want {
			t.Errorf("%s: %q, want %q", filter, kind, want)
		}
	}
}

func TestTemplatedRowSelectorBlockers(t *testing.T) {
	const prefix = "id: x\nname: x\nsearch:\n  paths:\n    - path: api\n      response: {type: json}\n  fields:\n    title: {selector: a}\n    download: {selector: b}\n  rows:\n    selector: "
	r, data := runBlockerInventory(t, map[string]string{
		"a.yml": prefix + `'data{{ if .Config.f }}:has(a){{ else }}{{ end }}'`,
		"b.yml": prefix + `'data{{ if .Config.f }}:eq(1){{ else }}{{ end }}'`,
	})
	if r.Blockers.Ready != 1 || r.Blockers.SoleDetail["unsupported-rows:json-templated"] != 1 {
		t.Fatalf("report %s", data)
	}
}
