package engine

import (
	"encoding/json"
	"errors"
	"html"
	"strings"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/cardigann"
)

func TestTemplatedMarkupSelectors(t *testing.T) {
	const search = `
search:
  paths: [{path: browse}]
  rows:
    selector: 'item{{ if .Config.uploader }}:has(uploader:contains({{ .Config.uploader }})){{ end }}'
  fields:
    _tag: {selector: tag}
    title:
      selector: '{{ if .Keywords }}name[data-tag="{{ .Result._tag }}"]{{ else }}backup{{ end }}'
    download: {selector: entry, attribute: href}
`
	const special = `x'"], item, :contains("a)\b`
	item := func(tag, title, owner string) string {
		return `<item><tag>` + html.EscapeString(tag) + `</tag><name data-tag="` + html.EscapeString(tag) +
			`">` + title + `</name><backup>Backup</backup><uploader>` + html.EscapeString(owner) +
			`</uploader><entry href="/one"></entry></item>`
	}
	body := "<feed>" + item(special, "Match", special) + item("second", "Other", "someone") + "</feed>"
	for _, format := range []string{"html", "xml"} {
		t.Run(format, func(t *testing.T) {
			def := definition(t, plainCaps, search)
			req := SearchRequest{format: format, values: cardigann.SearchValues{
				Keywords: "search", Config: map[string]string{"uploader": special},
			}}
			got, err := def.Releases(req, "https://plover.invalid/browse", []byte(body), fixedNow)
			if err != nil || len(got) != 1 || got[0].Title != "Match" {
				t.Fatalf("filtered search: %+v, %v", got, err)
			}
			req.values = cardigann.SearchValues{}
			got, err = def.Releases(req, "https://plover.invalid/browse", []byte(body), fixedNow)
			if err != nil || len(got) != 2 || got[0].Title != "Backup" || got[1].Title != "Backup" {
				t.Fatalf("unfiltered RSS: %+v, %v", got, err)
			}
		})
	}
}

func TestTemplatedJSONSelectors(t *testing.T) {
	const search = `
search:
  paths: [{path: api, response: {type: json}}]
  rows:
    selector: 'items{{ if .Keywords }}:has(absent){{ end }}{{ if .Config.owner }}:has(owner:contains({{ .Config.owner }})){{ end }}'
  fields:
    title: {selector: '{{ if .Keywords }}name{{ else }}backup{{ end }}:contains({{ .Query.Q }})', optional: true}
    download: {selector: file}
`
	const special = `x):not(owner):contains('"],[\`
	body, err := json.Marshal(map[string]any{"items": []map[string]string{
		{"name": "Release " + special, "owner": special, "file": "/one"},
		{"name": "Release " + special, "owner": "other", "file": "/two"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	def := definition(t, plainCaps, search)
	req := SearchRequest{format: "json", values: cardigann.SearchValues{
		Keywords: special, Query: map[string]string{"Q": special}, Config: map[string]string{"owner": special},
	}}
	got, err := def.Releases(req, "https://plover.invalid/api", body, fixedNow)
	if err != nil || len(got) != 1 || got[0].Download != "https://plover.invalid/one" {
		t.Fatalf("releases %+v, %v", got, err)
	}
	// An empty contains argument is invalid, even when the field is optional.
	req.values.Query = nil
	_, err = def.Releases(req, "https://plover.invalid/api", body, fixedNow)
	var invalid *DefinitionError
	if !errors.As(err, &invalid) || invalid.Code != "invalid-rendered-selector" {
		t.Fatalf("empty argument: %v", err)
	}
}

func TestInvalidTemplatedFieldIsDefinitionError(t *testing.T) {
	const search = `
search:
  paths: [{path: browse}]
  rows: {selector: article}
  fields:
    title: {selector: h1}
    download: {selector: a, attribute: href}
    description:
      selector: '{{ if .Config.enabled }}p[{{ else }}p{{ end }}'
      optional: true
`
	def := definition(t, plainCaps, search)
	req := SearchRequest{format: "html", values: cardigann.SearchValues{Config: map[string]string{"enabled": "True"}}}
	_, err := def.Releases(req, "https://plover.invalid/browse",
		[]byte(`<article><h1>Film</h1><a href="/one">Download</a></article>`), fixedNow)
	var invalid *DefinitionError
	if !errors.As(err, &invalid) || invalid.Code != "invalid-rendered-selector" {
		t.Fatalf("invalid optional field: %v", err)
	}
}

func TestTemplatedDocumentSelector(t *testing.T) {
	const block = `search: {selector: 'a[href*="{{ .Config.host }}"]', attribute: href}`
	doc, ok := parseHTMLBounded(`<a href="/a">Wrong</a><a href="/here/[part],\&quot;">Right</a>`)
	if !ok {
		t.Fatal("fixture exceeds HTML limits")
	}
	values := cardigann.SearchValues{Config: map[string]string{"host": `[part],\"`}}
	got, err := selectValue(&cssMatcher{}, doc, htmlSearch(t, block), values, fixedNow)
	if err != nil || got != `/here/[part],\"` {
		t.Fatalf("download selector returned %q, %v", got, err)
	}
}

func TestSelectorTemplateLimits(t *testing.T) {
	for _, test := range []struct {
		name, source, value, want string
	}{
		{"at byte limit", `a:contains({{ .Keywords }})`, strings.Repeat("x", maxSelectorBytes-len("a:contains()")), ""},
		{"over byte limit", `a:contains({{ .Keywords }})`, strings.Repeat("x", maxSelectorBytes), "selector-limit"},
		{"large condition operand", `{{ if eq .Keywords .Config.value }}a{{ end }}`, strings.Repeat("x", 1<<20), "selector-template-limit"},
		{"empty branch", `{{ if .Keywords }}a{{ end }}`, "", "invalid-rendered-selector"},
		{"untrusted pseudo name", `a:{{ .Keywords }}`, "empty", "invalid-rendered-selector"},
		{"untrusted selector syntax", `{{ .Keywords }}`, "a,b", "invalid-rendered-selector"},
		{"escape before binding", `a:contains("\{{ .Keywords }}")`, "a", "invalid-rendered-selector"},
	} {
		t.Run(test.name, func(t *testing.T) {
			compiled, kind := compileCSSSelection(test.source, false)
			if kind != "" {
				t.Fatalf("compile: %q", kind)
			}
			_, kind = compiled.resolve(cardigann.SearchValues{
				Keywords: test.value, Config: map[string]string{"value": test.value},
			}, time.Time{})
			if kind != test.want {
				t.Errorf("resolve: %q, want %q", kind, test.want)
			}
		})
	}
	js, kind := compileJSONSelection(`result:has(name:contains({{ .Keywords }}))`, false)
	if kind != "" {
		t.Fatalf("compile: %q", kind)
	}
	if _, _, kind := js.resolve(cardigann.SearchValues{Keywords: strings.Repeat("x", maxJSONSelectorBytes)}, false, time.Time{}); kind != "selector-limit" {
		t.Errorf("long JSON binding: %q", kind)
	}
}
