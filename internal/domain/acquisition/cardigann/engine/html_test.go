package engine

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"
	"golang.org/x/net/html"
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
		{"row selector syntax", "search:\n  rows: {selector: 'tr:hover'}" + fields, "unsupported-selector"},
		{"empty row selector", "search:\n  rows: {selector: ''}" + fields, "unsupported-selector"},
		{"missing class binding in rendered row selector", "search:\n  rows: {selector: 'tr.{{.Config.x}}'}" + fields, "invalid-rendered-selector"},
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
		{"unknown field", "search:\n  rows: {selector: tr}\n  fields:\n    comments: {selector: a}", "unsupported-fields"},
		{"field selector syntax", "search:\n  rows: {selector: tr}\n  fields:\n    title: {selector: 'a::text'}", "unsupported-selector"},
		{"empty field selector", "search:\n  rows: {selector: tr}\n  fields:\n    title: {selector: ''}", "unsupported-selector"},
		{"remove selector syntax", "search:\n  rows: {selector: tr}\n  fields:\n    title: {selector: a, remove: 'b:hover'}", "unsupported-selector"},
		{"templated attribute", "search:\n  rows: {selector: tr}\n  fields:\n    title: {selector: a, attribute: '{{.Config.a}}'}", "unsupported-field"},
		{"date filter", "search:\n  rows: {selector: tr}\n  fields:\n    title: {selector: a, filters: [{name: jsonjoinarray}]}", "unsupported-filter"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, kind := extractReleases(htmlSearch(t, tc.search), goldenCase{ResponseURL: "https://fixture.invalid", Body: jsonString("")}, "html")
			if kind != tc.kind {
				t.Fatalf("failure = %q, want %q", kind, tc.kind)
			}
		})
	}
	for _, response := range []string{"{type: html}", "{type: json, other: x}", "{type: xml, noResultsMessage: [a]}", "{}"} {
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
		"", " ", "a,", ",a", "a,,b", "a >", "> a", "a >> b", "a::before", "a:hover", "ns|a", "a\\", "a\\\n", "[title='x\\",
		"a[href=x i]", "a[href|=x]", "a[href", "a[1x]", "a[href='x]", "#", ".", "#a#b", "1a", "--a", "-1",
		"li:nth-child()", "li:nth-child(2n+)", "li:nth-child(2 n)", "li:nth-child(n of a)", "li:nth-child(1e3)",
		"li:nth-child(999999999999)", "li:nth-of-type", "li:only-child", "a:not()", "a:not(> b)", "a:has()", "a:has(>)",
		"a:has(b:has(c:has(d:has(e:has(f)))))", "a:has(:scope b)", "a:contains(x y)",
		"a:has(" + strings.Repeat("b,", maxSelectorGroups) + "b)", "a[x!==y]",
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

// cssSelected returns the ids of the elements below root that match selector,
// joined with spaces.
func cssSelected(t *testing.T, root *html.Node, selector string) string {
	t.Helper()
	s, ok := compileCSS(selector)
	if !ok {
		t.Errorf("%q rejected", selector)
		return ""
	}
	nodes, err := (&cssMatcher{}).queryAll(root, s, 1000)
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, len(nodes))
	for i, n := range nodes {
		ids[i], _ = attribute(n, "id")
	}
	return strings.Join(ids, " ")
}

func TestCSSStructuralSelectors(t *testing.T) {
	doc, ok := parseHTMLBounded(`<html id="h"><body id="b">
<div id="d"><h4 id="t">T</h4><p id="p1" class="a">x<a id="a1" href="/1">one</a></p> text <p id="p2"><!--c--></p><span id="s1"><em id="e1">deep</em></span><p id="p3"> </p></div>
<div id="d2"><p id="q1" class="1x a:b" title="say &quot;hi&quot;">a&nbsp;GB</p></div></body></html>`)
	if !ok {
		t.Fatal("parse failed")
	}
	for _, tc := range []struct{ selector, want string }{
		// :has with descendant, child and sibling arguments.
		{"div:has(a)", "d"},
		{"div:has(> a)", ""},
		{"div:has(> p > a)", "d"},
		{"p:has(> a[href='/1'])", "p1"},
		{"p:has(+ p)", "p1"},
		{"p:has(+ span)", "p2"},
		{"p:has(~ span)", "p1 p2"},
		{"h4:has(~ p a)", "t"},
		{"h4:has(+ p em)", ""},
		{"h4:has(~ span em)", "t"},
		{"h4:has(+ p > a)", "t"},
		{"h4:has(+ p + p)", "t"},
		{"div:has(p ~ span em)", "d"},
		{"div:has(h4, p.a\\:b)", "d d2"},
		// The leftmost compound of the argument stays below the anchor.
		{"p:has(div a)", ""},
		{"div:has(body p)", ""},
		{"div:has(p:has(a))", "d"},
		{"div:has(span):not(:has(h4))", ""},
		{"div:not(:has(a))", "d2"},
		{"div:has(a:contains('one'))", "d"},
		// :nth-* and their type variants.
		{"#d > :nth-child(2n+1)", "t p2 p3"},
		{"#d > :nth-child( 2N + 1 )", "t p2 p3"},
		{"#d > :nth-child(-n+2)", "t p1"},
		{"#d > :nth-child(n+4)", "s1 p3"},
		{"#d > :nth-child(0)", ""},
		{"#d > :nth-child(0n+2)", "p1"},
		{"#d > :nth-last-child(1)", "p3"},
		{"#d > :nth-last-child(2)", "s1"},
		{"#d > :nth-last-child(odd)", "t p2 p3"},
		{"#d > :nth-last-child(even)", "p1 s1"},
		{"#d > p:nth-of-type(2)", "p2"},
		{"#d > p:nth-last-of-type(2)", "p2"},
		{"#d > :first-of-type", "t p1 s1"},
		{"#d > :last-of-type", "t s1 p3"},
		{"#d > p:first-of-type", "p1"},
		{"#d > p:last-of-type", "p3"},
		// :root, :scope, :empty and :not lists.
		{":root", "h"},
		{":root:has(a)", "h"},
		{":root p.a", "p1"},
		{":scope > body", "b"},
		{"#d > :empty", "p2"},
		{"#d > p:not(:empty)", "p1 p3"},
		{"#d > :not(p, h4)", "s1"},
		{"#d > :not(:not(p))", "p1 p2 p3"},
		{"p:not(#d p)", "q1"},
		// [!=] also matches a missing attribute.
		{"#d > p[class!=a]", "p2 p3"},
		{"#d > p[class != 'b']", "p1 p2 p3"},
		// Escapes in identifiers and strings.
		{`.\31 x`, "q1"},
		{`.a\:b`, "q1"},
		{`p[title="say \"hi\""]`, "q1"},
		{`p:contains("a\a0 GB")`, "q1"},
		{`p:contains(\0000a0GB)`, "q1"},
		{`\70.a`, "p1"},
	} {
		if got := cssSelected(t, doc, tc.selector); got != tc.want {
			t.Errorf("%q matched %q, want %q", tc.selector, got, tc.want)
		}
	}

	// :scope is the element a query starts from, or the element itself for a
	// direct match, and combinators still reach above it.
	m := &cssMatcher{}
	compile := func(selector string) cssSelector {
		s, ok := compileCSS(selector)
		if !ok {
			t.Fatalf("%q rejected", selector)
		}
		return s
	}
	div, err := m.queryFirst(doc, compile("#d"))
	if err != nil || div == nil {
		t.Fatal("no element", err)
	}
	if got := cssSelected(t, div, ":scope > p"); got != "p1 p2 p3" {
		t.Errorf(":scope > p matched %q", got)
	}
	if got := cssSelected(t, div, "body a"); got != "a1" {
		t.Errorf("body a matched %q", got)
	}
	if ok, err := m.matches(div, compile(":scope")); !ok || err != nil {
		t.Errorf(":scope did not match the element itself: %v", err)
	}
}

func TestCSSHasBudget(t *testing.T) {
	doc, ok := parseHTMLBounded(strings.Repeat("<div>", 400) + strings.Repeat("<b></b>", 20000))
	if !ok {
		t.Fatal("parse failed")
	}
	for _, selector := range []string{"div:has(em)", "div:has(div:has(em))", "b:has(~ em)", "b:nth-last-child(2)"} {
		s, ok := compileCSS(selector)
		if !ok {
			t.Fatalf("%q rejected", selector)
		}
		if _, err := (&cssMatcher{}).queryAll(doc, s, maxHTMLNodes); err != errSelectorBudget {
			t.Errorf("%q error = %v", selector, err)
		}
	}
	// Arguments that can only match a child or the next sibling do not search
	// further.
	for _, selector := range []string{"div:has(> em)", "b:has(+ em)"} {
		s, _ := compileCSS(selector)
		m := &cssMatcher{}
		if _, err := m.queryAll(doc, s, maxHTMLNodes); err != nil {
			t.Errorf("%q error = %v after %d steps", selector, err, m.steps)
		}
	}
}

// Generated independently with git hash-object and git mktree on testdata/selectors/definitions.
const selectorsTree = "217b56993db478aa9bcd67c36ec71b9086c6a1a9"

// The selectors lane exercises :has, :not(:has) and :nth-last-child through a
// whole extraction.
func TestHTMLSelectorFixtures(t *testing.T) {
	manifest, err := loadCases("testdata/selectors/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	r, err := inventoryWithOptions("testdata/selectors/definitions", selectorsTree, true, scanOptions{validate: true, render: true, fixtures: manifest})
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Files) != 1 || r.failedFiles() != 0 || r.Files[0].Validation.Errors != 0 || r.Files[0].Fixtures.Passed != 1 {
		t.Fatalf("report %s", data)
	}
}
