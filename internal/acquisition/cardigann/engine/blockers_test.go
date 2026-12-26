package engine

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// blockerDefinition exercises one blocker of each static stage. Every value
// that could be definition text must stay out of the report.
const blockerDefinition = `id: private-fixture-value
name: Blocker Fixture
search:
  inputs:
    page: ~
    "{{ .Config.k }}": x
  paths:
    - path: api
      response:
        type: xml
    - path: list
  preprocessingfilters:
    - name: replace
  rows:
    selector: 'tr:eq(1):contains(private-fixture-value)'
  fields:
    title:
      selector: 'a:only-of-type'
    title|append:
      text: x
    magnet:
      text: 0
    comments:
      text: x
    download:
      selector: a
      attribute: href
      filters:
        - name: jsonjoinarray
          args: private-fixture-value
    details:
      selector: a
      filters:
        - name: dateparse
          args: '{{ .Config.private }}'
    size:
      selector: td
      unknown: 1
    date:
      text: '{{ if }}'
`

const readyDefinition = `id: ready
name: Ready
search:
  paths:
    - path: list
  rows:
    selector: tr
  fields:
    title:
      selector: a
    download:
      selector: a
      attribute: href
      filters:
        - name: querystring
          args: id
`

const jsonBlockerDefinition = `id: json-blocker
name: JSON Blocker
search:
  paths:
    - path: api
      response:
        type: json
  rows:
    selector: 'data[*]'
  fields:
    title:
      selector: 'items[*].name'
    download:
      selector: link
      filters:
        - name: querystring
          args: [id]
`

func runBlockerInventory(t *testing.T, files map[string]string) (report, string) {
	t.Helper()
	dir := t.TempDir()
	for name, data := range files {
		writeFile(t, filepath.Join(dir, name), []byte(data))
	}
	r, err := inventoryWithOptions(dir, testTreeID(t, dir), true, scanOptions{blockers: true})
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "private") || strings.Contains(string(data), "Config") {
		t.Fatalf("report leaks definition text: %s", data)
	}
	return r, string(data)
}

func TestBlockerInventory(t *testing.T) {
	r, data := runBlockerInventory(t, map[string]string{
		"a-blocked.yml": blockerDefinition,
		"b-ready.yml":   readyDefinition,
		"c-json.yml":    jsonBlockerDefinition,
		"d-broken.yml":  "a: [",
	})
	if len(r.Files) != 3 || r.RejectedYAML[0] != "d-broken.yml" {
		t.Fatalf("report %s", data)
	}
	got := r.Files[0].Blockers
	want := []blocker{
		{5, 11, "unsupported-input", "null"},
		{6, 5, "unsupported-input", "templated-key"},
		{10, 9, "unsupported-response", "xml"},
		{13, 5, "unsupported-preprocessing", ""},
		{15, 15, "unsupported-selector", ":eq"},
		{18, 17, "unsupported-selector", ":only-of-type"},
		{19, 5, "unsupported-field-modifier", "append"},
		{21, 5, "unsupported-fields", "magnet"},
		{23, 5, "unsupported-fields", "comments"},
		{29, 11, "unsupported-filter", "jsonjoinarray"},
		{34, 11, "unsupported-filter", "dateparse-templated"},
		{38, 7, "unsupported-field", "other"},
		{40, 13, "template-compile", "unsupported"},
	}
	if got == nil || got.Ready || got.Paths != 2 || got.HTML != 1 || got.JSON != 0 || got.Count != len(want) || !reflect.DeepEqual(got.Blockers, want) {
		t.Fatalf("blockers %s", data)
	}
	if ready := r.Files[1].Blockers; !ready.Ready || ready.Count != 0 || ready.HTML != 1 {
		t.Fatalf("ready definition %s", data)
	}
	wantJSON := []blocker{
		{9, 15, "unsupported-rows", "json-index"},
		{12, 17, "unsupported-field", "json-index"},
		{16, 11, "unsupported-filter", "querystring"},
	}
	if j := r.Files[2].Blockers; j.Ready || j.JSON != 1 || !reflect.DeepEqual(j.Blockers, wantJSON) {
		t.Fatalf("json definition %s", data)
	}
	s := r.Blockers
	if s.Definitions != 3 || s.Ready != 1 || s.Rejected != 1 ||
		s.DefinitionsByKind["unsupported-filter"] != 2 || s.DefinitionsByKind["unsupported-field"] != 2 ||
		s.DefinitionsByDetail["unsupported-filter:querystring"] != 1 || s.DefinitionsByDetail["unsupported-filter:jsonjoinarray"] != 1 ||
		len(s.SoleKind) != 0 || len(s.SoleDetail) != 0 {
		t.Fatalf("summary %s", data)
	}
	if _, again := runBlockerInventory(t, map[string]string{
		"a-blocked.yml": blockerDefinition, "b-ready.yml": readyDefinition, "c-json.yml": jsonBlockerDefinition, "d-broken.yml": "a: [",
	}); again != data {
		t.Fatal("nondeterministic report")
	}
}

func TestBlockerSoleKinds(t *testing.T) {
	const prefix = "id: x\nname: x\nsearch:\n  paths:\n    - path: list\n  rows:\n    selector: tr\n  fields:\n    title:\n      selector: a\n"
	r, data := runBlockerInventory(t, map[string]string{
		"a.yml": prefix + "    download:\n      selector: a\n      filters:\n        - name: jsonjoinarray\n          args: x\n",
		"b.yml": prefix + "    download:\n      selector: a\n      filters:\n        - name: jsonjoinarray\n          args: y\n    magnet:\n      selector: b\n",
		"c.yml": prefix + "    download:\n      selector: a\n    magnet:\n      selector: b\n    comments:\n      selector: c\n",
		"d.yml": prefix + "    download:\n      selector: 'a:eq(1)'\n",
	})
	s := r.Blockers
	want := map[string]int{"unsupported-filter": 1, "unsupported-fields": 1, "unsupported-selector": 1}
	wantDetail := map[string]int{"unsupported-filter:jsonjoinarray": 1, "unsupported-selector::eq": 1}
	if s.Ready != 0 || !reflect.DeepEqual(s.SoleKind, want) || !reflect.DeepEqual(s.SoleDetail, wantDetail) ||
		s.DefinitionsByKind["unsupported-fields"] != 2 || s.DefinitionsByDetail["unsupported-fields:magnet"] != 2 {
		t.Fatalf("summary %s", data)
	}
}

func TestSupportedConstructsAreReady(t *testing.T) {
	const definition = `id: x
name: x
search:
  paths:
    - path: api
      response:
        type: json
  rows:
    selector: 'data{{ if .Config.free }}:not(d:contains(1)){{ else }}{{ end }}'
    count:
      selector: $[0].total
  fields:
    title:
      selector: files[0].name
      filters:
        - name: prepend
          args: '{{ .Result.x }} '
        - name: re_replace
          args: [a, '{{ .Config.b }}']
        - name: split
          args: [/, 0]
        - name: trim
        - name: validate
          args: drama
        - name: tolower
        - name: toupper
        - name: urlencode
        - name: urldecode
        - name: htmldecode
        - name: diacritics
          args: replace
    download:
      selector: link:has(:contains(http))
`
	if r, data := runBlockerInventory(t, map[string]string{"a.yml": definition}); r.Blockers.Ready != 1 {
		t.Fatalf("report %s", data)
	}
}

func TestBlockerDetailCap(t *testing.T) {
	var b strings.Builder
	b.WriteString("id: x\nname: x\nsearch:\n  paths:\n    - path: list\n  rows:\n    selector: tr\n  fields:\n    title:\n      selector: a\n    download:\n      selector: a\n")
	for i := range maxBlockerDetails + 8 {
		b.WriteString("    _f" + strings.Repeat("x", i) + ":\n      selector: a\n      filters:\n        - name: jsonjoinarray\n")
	}
	r, data := runBlockerInventory(t, map[string]string{"a.yml": b.String()})
	if f := r.Files[0].Blockers; f.Count != maxBlockerDetails+8 || len(f.Blockers) != maxBlockerDetails {
		t.Fatalf("report %s", data)
	}
}

func TestSelectorLabel(t *testing.T) {
	for _, tc := range []struct{ selector, want string }{
		{"td:has(a):nth-last-child(2):NTH-OF-TYPE(2)", ""},
		{"td:ONLY-CHILD", ":only-child"},
		{"td:has(> a:eq(1))", "has-:eq"},
		{"td:has(a::before)", "has-pseudo-element"},
		{"td:not(:has(:not(:has(:not(a)))))", "not-complex"},
		{"td:nth-last-of-type(n of a)", "nth-last-of-type-formula"},
		{"td:has(a):eq(1)", ":eq"},
		{"td:frobnicate", "pseudo-other"},
		{"td::before", "pseudo-element"},
		{"td:not(:has(a:gt(1)))", "not-has-:gt"},
		{"td:not(a:eq(1))", "not-:eq"},
		{"td:nth-child(2n+)", "nth-child-formula"},
		{`td[title="a:has(b)"]:eq(1)`, ":eq"},
		{"a[href|=x]", "attribute-dash"},
		{"a[href!=x]", ""},
		{"a[href=x i]", "attribute-flag"},
		{"a.{{ .Config.x }}", "templated"},
		{`a\:b`, ""},
		{`a\:b:eq(1)`, ":eq"},
		{"", "empty"},
		{"a >", "syntax"},
		{"td:first-child > a", ""},
	} {
		if got := selectorLabel(tc.selector); got != tc.want {
			t.Errorf("%q: got %q, want %q", tc.selector, got, tc.want)
		}
	}
}
