package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/net/html"
	"gopkg.in/yaml.v3"
)

// Generated independently with git hash-object and git mktree on testdata/html/definitions.
const htmlTree = "5464bfd8b05496b39d66772f40bda3ba5d44e873"

const htmlDefinitions = "testdata/html/definitions"

func loadHTMLCases(t *testing.T) *goldenManifest {
	t.Helper()
	manifest, err := loadCases("testdata/html/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	return manifest
}

func runHTMLInventory(t *testing.T, manifest *goldenManifest) (report, string) {
	t.Helper()
	r, err := inventoryWithOptions(htmlDefinitions, htmlTree, true, scanOptions{validate: true, render: true, fixtures: manifest})
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	return r, string(data)
}

// fixtureValues lists strings from the HTML fixtures that must never appear in
// a report.
var fixtureValues = []string{"Heron Alpha", "Kestrel", "heron.invalid", "kestrel.invalid", "details.php", "private-fixture-value"}

func assertRedacted(t *testing.T, data string) {
	t.Helper()
	for _, v := range fixtureValues {
		if strings.Contains(data, v) {
			t.Fatalf("report leaks %q: %s", v, data)
		}
	}
}

func TestHTMLFixtures(t *testing.T) {
	r, data := runHTMLInventory(t, loadHTMLCases(t))
	if len(r.Files) != 2 || r.failedFiles() != 0 {
		t.Fatalf("report %s", data)
	}
	for i, want := range []struct {
		file                  string
		candidates, cases     int
		regexp, reReplace     int
		validationErrorsWarns int
	}{
		{"heron.yml", 1, 2, 1, 1, 0},
		{"kestrel.yml", 3, 2, 0, 1, 0},
	} {
		f := r.Files[i]
		if f.File != want.file || f.Validation == nil || f.Validation.Errors+f.Validation.Warnings != 0 ||
			f.Candidates != want.candidates || f.Compiled != want.candidates || f.Render.Rendered != want.candidates ||
			f.Fixtures.Cases != want.cases || f.Fixtures.Passed != want.cases || f.FilterRegex == nil ||
			f.FilterRegex.Regexp != want.regexp || f.FilterRegex.ReReplace != want.reReplace {
			t.Fatalf("file %d report %s", i, data)
		}
	}
	if _, again := runHTMLInventory(t, loadHTMLCases(t)); again != data {
		t.Fatal("nondeterministic report")
	}
	assertRedacted(t, data)
}

func TestHTMLFixtureFailures(t *testing.T) {
	const heronRow = `<table class="results"><tbody><tr><td class="cat"><a href="/browse?cat=2040">M</a></td>` +
		`<td class="name"><a class="title" href="details.php?id=1">Heron Alpha</a><a href="/dl/1.torrent">DL</a></td>` +
		`<td class="size" data-bytes="%s"></td><td class="added"><time datetime="2026-01-01 00:00:00"></time></td><td>1</td><td>2</td></tr></tbody></table>`
	for _, tc := range []struct {
		name   string
		change func(*goldenCase)
		kind   string
	}{
		{"incorrect release", func(c *goldenCase) { c.WantReleases[0].Title = "private-fixture-value" }, "releases-mismatch"},
		{"release order", func(c *goldenCase) { c.WantReleases[0], c.WantReleases[1] = c.WantReleases[1], c.WantReleases[0] }, "releases-mismatch"},
		{"body not a string", func(c *goldenCase) { c.Body = json.RawMessage(`{"html":"private-fixture-value"}`) }, "response-html"},
		{"trailing body data", func(c *goldenCase) { c.Body = json.RawMessage(`"<p></p>" "private-fixture-value"`) }, "response-html"},
		{"oversized body", func(c *goldenCase) { c.Body = jsonString(strings.Repeat("x", 1<<20)) }, "response-limit"},
		{"too deep", func(c *goldenCase) { c.Body = jsonString(strings.Repeat("<div>", maxHTMLDepth+1)) }, "response-limit"},
		{"too many nodes", func(c *goldenCase) { c.Body = jsonString(strings.Repeat("<b></b>", maxHTMLNodes)) }, "response-limit"},
		{"too many rows", func(c *goldenCase) {
			c.Body = jsonString(`<table class="results"><tbody>` + strings.Repeat("<tr></tr>", maxResponseRows+1) + `</tbody></table>`)
		}, "response-limit"},
		{"unsupported size", func(c *goldenCase) { c.Body = jsonString(fmt.Sprintf(heronRow, "private-fixture-value \u0661")) }, "unsupported-size"},
		{"response url", func(c *goldenCase) { c.ResponseURL = "ftp://private-fixture-value/" }, "response-url"},
		{"missing expectation", func(c *goldenCase) { c.WantReleases = nil }, "missing-expectation"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			manifest := loadHTMLCases(t)
			tc.change(&manifest.Definitions["heron.yml"][0])
			r, data := runHTMLInventory(t, manifest)
			f := r.Files[0].Fixtures
			if r.failedFiles() != 1 || f.Passed != 1 || len(f.Failures) != 1 || f.Failures[0] != (fixtureFailure{1, tc.kind}) {
				t.Fatalf("report %s", data)
			}
			assertRedacted(t, data)
		})
	}
}

func jsonString(s string) json.RawMessage {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return bytes.TrimSuffix(b.Bytes(), []byte("\n"))
}

// TestHTMLMalformedMarkup checks that extraction follows HTML parsing rules
// for unclosed and stray tags instead of failing.
func TestHTMLMalformedMarkup(t *testing.T) {
	manifest := loadHTMLCases(t)
	c := &manifest.Definitions["heron.yml"][0]
	c.Body = jsonString(`<table class=results><tbody><tr class=header><td>Cat` +
		`<tr><td class=cat><a href="/browse?cat=2040">Movies</a></span>` +
		`<td class=name><a class=title href="details.php?id=11">Heron Alpha 2026 <span class=badge>NEW</a> <a href=/dl/11/Heron.Alpha.torrent>DL</a>` +
		`<td class=size data-bytes=734003200>700 MB<td class=added><time datetime="2026-11-30 02:45:00">yesterday</time>` +
		`<td>12<td>1,204</div>`)
	c.WantReleases = c.WantReleases[:1]
	if r, data := runHTMLInventory(t, manifest); r.failedFiles() != 0 {
		t.Fatalf("report %s", data)
	}
}

func htmlSearch(t *testing.T, source string) *yaml.Node {
	t.Helper()
	var root yaml.Node
	if err := yaml.Unmarshal([]byte(source), &root); err != nil {
		t.Fatal(err)
	}
	return field(root.Content[0], "search")
}

func TestHTMLUnsupportedDefinitions(t *testing.T) {
	const fields = "\n  fields:\n    title: {selector: a}\n    download: {selector: a, attribute: href}"
	for _, tc := range []struct{ name, search, kind string }{
		{"date headers", "search:\n  rows: {selector: tr, dateheaders: {selector: td}}" + fields, "unsupported-rows-dateheaders"},
		{"html row count", "search:\n  rows: {selector: tr, count: {selector: b}}" + fields, "unsupported-rows-count"},
		{"html missing rows", "search:\n  rows: {selector: tr, missingAttributeEqualsNoResults: true}" + fields, "unsupported-rows-missingattributeequalsnoresults"},
		{"unknown row key", "search:\n  rows: {selector: tr, group: 1}" + fields, "unsupported-rows"},
		{"row after string", "search:\n  rows: {selector: tr, after: '1'}" + fields, "unsupported-rows"},
		{"row after limit", "search:\n  rows: {selector: tr, after: 17}" + fields, "unsupported-rows"},
		{"unknown row filter", "search:\n  rows: {selector: tr, filters: [{name: validate}]}" + fields, "unsupported-row-filter"},
		{"row filter args", "search:\n  rows: {selector: tr, filters: [{name: andmatch, args: {a: 1}}]}" + fields, "unsupported-row-filter"},
		{"row filter list", "search:\n  rows: {selector: tr, filters: {name: andmatch}}" + fields, "unsupported-row-filter"},
		{"row selector syntax", "search:\n  rows: {selector: 'tr:eq(1)'}" + fields, "unsupported-selector"},
		{"empty row selector", "search:\n  rows: {selector: ''}" + fields, "unsupported-selector"},
		{"templated row selector", "search:\n  rows: {selector: 'tr.{{.Config.x}}'}" + fields, "unsupported-selector"},
		{"preprocessing", "search:\n  preprocessingfilters: [{name: replace}]\n  rows: {selector: tr}" + fields, "unsupported-preprocessing"},
		{"optional string", "search:\n  rows: {selector: tr}\n  fields:\n    title: {selector: a, optional: 'true'}", "unsupported-field"},
		{"default mapping", "search:\n  rows: {selector: tr}\n  fields:\n    title: {selector: a, optional: true, default: {a: x}}", "unsupported-field"},
		{"default syntax", "search:\n  rows: {selector: tr}\n  fields:\n    title: {selector: a, optional: true, default: '{{'}", "field-syntax"},
		{"empty case", "search:\n  rows: {selector: tr}\n  fields:\n    title: {selector: a, case: {}}", "unsupported-field"},
		{"case list", "search:\n  rows: {selector: tr}\n  fields:\n    title: {selector: a, case: [a]}", "unsupported-field"},
		{"case with text", "search:\n  rows: {selector: tr}\n  fields:\n    title: {text: x, case: {a: x}}", "unsupported-field"},
		{"case selector syntax", "search:\n  rows: {selector: tr}\n  fields:\n    title: {selector: a, case: {'a:hover': x}}", "unsupported-selector"},
		{"case value mapping", "search:\n  rows: {selector: tr}\n  fields:\n    title: {selector: a, case: {a: {b: c}}}", "unsupported-field"},
		{"text with attribute", "search:\n  rows: {selector: tr}\n  fields:\n    title: {text: x, attribute: href}", "unsupported-field"},
		{"field modifier", "search:\n  rows: {selector: tr}\n  fields:\n    'title|append': {selector: a}", "unsupported-field-modifier"},
		{"unknown field", "search:\n  rows: {selector: tr}\n  fields:\n    magnet: {selector: a}", "unsupported-fields"},
		{"field selector syntax", "search:\n  rows: {selector: tr}\n  fields:\n    title: {selector: 'a::text'}", "unsupported-selector"},
		{"empty field selector", "search:\n  rows: {selector: tr}\n  fields:\n    title: {selector: ''}", "unsupported-selector"},
		{"remove selector syntax", "search:\n  rows: {selector: tr}\n  fields:\n    title: {selector: a, remove: 'b:hover'}", "unsupported-selector"},
		{"templated attribute", "search:\n  rows: {selector: tr}\n  fields:\n    title: {selector: a, attribute: '{{.Config.a}}'}", "unsupported-field"},
		{"date filter", "search:\n  rows: {selector: tr}\n  fields:\n    title: {selector: a, filters: [{name: urldecode}]}", "unsupported-filter"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, kind := extractReleases(htmlSearch(t, tc.search), goldenCase{ResponseURL: "https://fixture.invalid", Body: jsonString("")}, "html")
			if kind != tc.kind {
				t.Fatalf("failure = %q, want %q", kind, tc.kind)
			}
		})
	}
	for _, response := range []string{"{type: xml}", "{type: json, noResultsMessage: x}", "{}"} {
		path := htmlSearch(t, "search:\n  paths:\n    - path: x\n      response: "+response)
		if format := responseFormat(field(path, "paths").Content[0]); format != "" {
			t.Errorf("response %s parsed as %q", response, format)
		}
	}
}

func TestHTMLSelectorBudget(t *testing.T) {
	// A descendant chain that never matches its first compound forces the
	// matcher to backtrack through every ancestor combination.
	selector := "section" + strings.Repeat(" div", maxSelectorCompounds-2) + " p"
	body := strings.Repeat("<div>", 400) + "<p>x</p>"
	search := htmlSearch(t, "search:\n  rows: {selector: '"+selector+"'}\n  fields:\n    title: {selector: a}\n    download: {selector: a}")
	_, kind := extractReleases(search, goldenCase{ResponseURL: "https://fixture.invalid", Body: jsonString(body)}, "html")
	if kind != "selector-limit" {
		t.Fatalf("failure = %q", kind)
	}
}

func TestCSSSelectorSubset(t *testing.T) {
	doc, ok := parseHTMLBounded(`<div id="top" class="box main" lang="en-GB">
<ul><li class="x">one</li><li>two <b>bold</b></li><li class="x y">three</li><li>four</li></ul>
<p data-k="alpha beta">para</p><span>after p</span><em>later</em></div><div class="box">other</div>`)
	if !ok {
		t.Fatal("parse failed")
	}
	for _, tc := range []struct {
		selector string
		want     string // text of the matches, joined with |
	}{
		{"li", "one|two bold|three|four"},
		{"LI.x", "one|three"},
		{".x.y", "three"},
		{"#top > ul > li:first-child", "one"},
		{"li:last-child", "four"},
		{"li:nth-child(2)", "two bold"},
		{"li:nth-child(odd)", "one|three"},
		{"li:nth-child(even)", "two bold|four"},
		{"li:not(.x)", "two bold|four"},
		{"li:contains(\"bold\")", "two bold"},
		{"li:contains('Bold')", ""},
		{"div b", "bold"},
		{"div > b", ""},
		{"p + span", "after p"},
		{"p ~ em", "later"},
		{"ul ~ p, b", "bold|para"},
		{"[data-k~=beta]", "para"},
		{"div > p[data-k^=alp][data-k$=\"eta\"][data-k*='a b']", "para"},
		{"div[lang]:not([id=other]) > span", "after p"},
		{"[data-k=alpha]", ""},
		{"*.box:nth-child(2)", "other"},
		{"li:has(b)", "two bold"},
		{"li:has(> b)", "two bold"},
		{"ul:has(> b)", ""},
		{"ul:has(b) > li.y", "three"},
		{"li:has(+ li.y)", "two bold"},
		{"li:has(~ li.y)", "one|two bold"},
		{"li:has(+ li > b)", "one"},
		{"li:has(~ li b)", "one"},
		{"li:not(:has(b))", "one|three|four"},
		{"li:has(> b, + li.y)", "two bold"},
		// The relative selector is matched inside the element's scope.
		{"ul:has(div li)", ""},
		{"li:has(li b)", ""},
		{"div:has(ul li:has(> b)) > span", "after p"},
		{"div:has(> ul li:contains(\"bold\")) > p", "para"},
		{"li:nth-last-child(1)", "four"},
		{"li:nth-last-child(even)", "one|three"},
		{"div > :nth-of-type(1)", "onetwo boldthreefour|para|after p|later"},
		{"li:nth-last-of-type(2)", "three"},
		{"b:first-of-type, li:last-of-type", "bold|four"},
		{":root > body > div.box:nth-of-type(2)", "other"},
	} {
		s, ok := compileCSS(tc.selector)
		if !ok {
			t.Errorf("%q rejected", tc.selector)
			continue
		}
		m := &cssMatcher{}
		nodes, err := m.queryAll(doc, s, 100)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, n := range nodes {
			text, _ := m.textContent(n)
			got = append(got, text)
		}
		if strings.Join(got, "|") != tc.want {
			t.Errorf("%q matched %q, want %q", tc.selector, strings.Join(got, "|"), tc.want)
		}
	}
	for _, selector := range []string{
		"", " ", "a,", ",a", "a,,b", "a >", "> a", "a >> b", "a:eq(1)", "a:has()", "a:has(>)", "a:has(b,)", "a:has(b", "a:has(> > b)",
		"a:has(a:has(a:has(a:has(a:has(b)))))", "a:nth-of-type(n+1)", "a:nth-last-child()", "a:only-child", "a:root(b)", "a::before", "a:hover", `a\:b`, "ns|a",
		"a[href=x i]", "a[href|=x]", "a[href", "a[1x]", "a[href='x]", "#", ".", "#a#b", "1a", "--a", "-1",
		"li:nth-child(2n+1)", "li:nth-child(0)", "li:nth-child()", "a:not(:not(b))", "a:not(b c)", "a:contains(x y)",
		"{{.Config.row}}", strings.Repeat("a,", maxSelectorGroups) + "a", strings.Repeat("a ", maxSelectorCompounds) + "a",
		strings.Repeat("a", maxSelectorBytes+1), "a\xff",
	} {
		if _, ok := compileCSS(selector); ok {
			t.Errorf("%q accepted", selector)
		}
	}
}

func TestHTMLFieldSemantics(t *testing.T) {
	// The row matches its own selector, remove persists for later fields of
	// the row, attribute lookup is case-insensitive and a missing attribute
	// leaves the field unset.
	search := htmlSearch(t, `search:
  rows: {selector: 'li'}
  fields:
    _row: {selector: 'li', remove: 'i'}
    _name: {selector: 'span'}
    leechers: {selector: 'a.dl', attribute: data-missing}
    details: {selector: 'a.d', attribute: HREF}
    download: {selector: 'a.dl', attribute: href}
    title: {text: '{{.Result._name}}|{{.Result.leechers}}'}
`)
	body := `<ul><li><span>  Name<i>hidden</i> </span> <a class=d href=/d/1>d</a><a class=dl href=/1.torrent>dl</a></li>` +
		`<li><span>Second</span><a class=dl href=/2.torrent>dl</a><a class=d>no href</a></li></ul>`
	releases, kind := extractReleases(search, goldenCase{ResponseURL: "https://fixture.invalid/x/", Body: jsonString(body)}, "html")
	var got []string
	for _, r := range releases {
		got = append(got, fmt.Sprint(r.Title, " ", r.GUID, " ", r.Download, " ", r.Attributes))
	}
	if want := []string{
		"Name| https://fixture.invalid/d/1 https://fixture.invalid/1.torrent map[]",
		"Second| https://fixture.invalid/2.torrent https://fixture.invalid/2.torrent map[]",
	}; kind != "" || fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("releases %q, failure %q", got, kind)
	}
}

func TestHTMLRecordedFixtures(t *testing.T) {
	manifest := loadHTMLCases(t)
	dir := t.TempDir()
	for name, cases := range manifest.Definitions {
		def, err := os.ReadFile(filepath.Join(htmlDefinitions, name))
		if err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(recordedFixture{Tree: htmlTree, Definition: name, Blob: hex.EncodeToString(objectID("blob", def)), Cases: cases})
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(dir, name+".json"), data)
	}
	r, data := runRecordedInventory(t, htmlDefinitions, htmlTree, dir, testTreeID(t, dir))
	s := r.Recorded
	if r.failedFiles() != 0 || s == nil || s.Covered != 2 || s.Passed != 2 || s.Cases != 4 || s.CasesPassed != 4 ||
		s.Templates != 4 || s.TemplatesRendered != 4 {
		t.Fatalf("report %s", data)
	}
	assertRedacted(t, data)
}

func TestParseHTMLBoundedKeepsText(t *testing.T) {
	doc, ok := parseHTMLBounded("<p>a&amp;b&nbsp;</p><script>s</script>")
	if !ok {
		t.Fatal("parse failed")
	}
	var b bytes.Buffer
	if err := html.Render(&b, doc); err != nil {
		t.Fatal(err)
	}
	text, err := (&cssMatcher{}).textContent(doc)
	if err != nil || text != "a&b\u00a0s" {
		t.Fatalf("text %q, error %v, document %s", text, err, b.String())
	}
}
