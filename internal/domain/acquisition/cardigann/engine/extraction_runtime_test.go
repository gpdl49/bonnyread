package engine

import (
	"errors"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
)

const xmlSearch = `
search:
  paths:
    - path: api
      response: {type: xml, noResultsMessage: "No Finches Found"}
  rows: {selector: "rss > channel > item"}
  fields:
    title: {selector: rawTitle}
    details: {selector: guid}
    download: {selector: enclosure, attribute: url}
    category:
      selector: "[name=category]"
      attribute: value
    size: {selector: "[name=size]", attribute: value}
    date:
      selector: pubDate
      filters:
        - {name: dateparse, args: "ddd, dd MMM yyyy HH:mm:ss zzz"}
    seeders: {selector: "attr[name=seeders]", attribute: value}
`

const xmlFeed = `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0" xmlns:torznab="http://torznab.invalid/schema"><channel>
<item><rawTitle><![CDATA[Heron Film & Friends]]></rawTitle><guid>https://plover.invalid/t/1</guid>
<link>https://plover.invalid/t/1</link><pubDate>Sun, 01 Mar 2026 10:00:00 +0000</pubDate>
<enclosure url="https://plover.invalid/dl/1.torrent" type="application/x-bittorrent"/>
<torznab:attr name="category" value="7"/><torznab:attr name="size" value="1024"/><torznab:attr name="seeders" value="3"/></item>
</channel></rss>`

func releasesOf(t *testing.T, def *Definition, body string) ([]acquisition.Release, error) {
	t.Helper()
	requests, err := def.SearchRequests(mustURL(t, "https://plover.invalid/"), Query{}, map[string]string{}, fixedNow)
	if err != nil {
		t.Fatal(err)
	}
	return def.Releases(requests[0], requests[0].URL.String(), []byte(body), fixedNow)
}

func TestXMLResponse(t *testing.T) {
	def := definition(t, plainCaps, xmlSearch)
	got, err := releasesOf(t, def, xmlFeed)
	if err != nil || len(got) != 1 {
		t.Fatalf("releases %+v, %v", got, err)
	}
	r := got[0]
	if r.Title != "Heron Film & Friends" || r.Download != "https://plover.invalid/dl/1.torrent" || r.GUID != "https://plover.invalid/t/1" ||
		r.Size != 1024 || !reflect.DeepEqual(r.Categories, []int{2040}) || r.Attributes["seeders"] != "3" || r.PublishedAt.IsZero() {
		t.Fatalf("release %+v", r)
	}
	// Element names are case-sensitive in XML.
	lower := definition(t, plainCaps, strings.Replace(xmlSearch, "selector: rawTitle", "selector: rawtitle", 1))
	if got, err := releasesOf(t, lower, xmlFeed); err != nil || len(got) != 0 {
		t.Fatalf("lower-case selector matched %+v, %v", got, err)
	}
	if got, err := releasesOf(t, def, "<error>No Finches Found</error>"); err != nil || len(got) != 0 {
		t.Fatalf("no results: %+v, %v", got, err)
	}
	var broken *DefinitionError
	if _, err := releasesOf(t, def, "<rss><channel>"); !errors.As(err, &broken) || broken.Code != "response-xml" {
		t.Fatalf("malformed XML: %v", err)
	}
	// A non-UTF-8 declaration is honoured when the definition is UTF-8.
	latin := "<?xml version=\"1.0\" encoding=\"ISO-8859-1\"?><rss><channel><item><rawTitle>Caf\xe9</rawTitle>" +
		"<enclosure url=\"/dl/2\"/></item></channel></rss>"
	if got, err := releasesOf(t, def, latin); err != nil || len(got) != 1 || got[0].Title != "Café" {
		t.Fatalf("latin-1: %+v, %v", got, err)
	}
}

func TestNoResultsMessage(t *testing.T) {
	jsonDef := func(message string) *Definition {
		return definition(t, plainCaps, `
search:
  paths:
    - path: api
      response: {type: json, noResultsMessage: "`+message+`"}
  rows: {selector: data}
  fields:
    title: {selector: name}
    download: {selector: link}`)
	}
	for _, tc := range []struct{ message, body string }{
		{"Nothing Here", `{"status":"Nothing Here"}`},
		{"", "  \n"},
	} {
		if got, err := releasesOf(t, jsonDef(tc.message), tc.body); err != nil || len(got) != 0 {
			t.Errorf("%q %q: %+v, %v", tc.message, tc.body, got, err)
		}
	}
	for _, message := range []string{"Nothing Here", ""} {
		if _, err := releasesOf(t, jsonDef(message), `{"status":"other"}`); err == nil {
			t.Errorf("%q: a different body counted as no results", message)
		}
	}
}

func TestCategoryDescription(t *testing.T) {
	def := definition(t, plainCaps, `
search:
  paths: [{path: api, response: {type: json}}]
  rows: {selector: data}
  fields:
    title: {selector: name}
    download: {selector: link}
    categorydesc: {selector: kind}`)
	got, err := releasesOf(t, def, `{"data":[{"name":"a","link":"/1","kind":" series "},{"name":"b","link":"/2","kind":"unknown"}]}`)
	if err != nil || len(got) != 2 || !reflect.DeepEqual(got[0].Categories, []int{5040}) || got[1].Categories != nil {
		t.Fatalf("releases %+v, %v", got, err)
	}
}

func TestMagnetAndInfohash(t *testing.T) {
	const hash = "0123456789abcdef0123456789abcdef01234567"
	const magnet = "magnet:?xt=urn:btih:" + hash + "&tr=https%3A%2F%2Ftracker.invalid%2Fsecret"
	search := `
search:
  paths: [{path: api}]
  rows: {selector: li}
  fields:
    title: {selector: b}
    download: {selector: a.get, attribute: href}
    magnet: {selector: a.mag, attribute: href, optional: true}
    infohash: {selector: i, optional: true}`
	page := `<ul><li><b>Only magnet</b><a class="mag" href="` + magnet + `">m</a></li>
<li><b>Both</b><a class="get" href="/dl/2">t</a><a class="mag" href="` + magnet + `">m</a></li>
<li><b>Only hash</b><i>` + hash + `</i></li></ul>`
	got, err := releasesOf(t, definition(t, "type: private", plainCaps, search), page)
	if err != nil || len(got) != 2 {
		t.Fatalf("private: %+v, %v", got, err)
	}
	if got[0].Download != magnet || got[0].GUID != "magnet:?xt=urn:btih:"+hash {
		t.Errorf("magnet only: %+v", got[0])
	}
	if got[1].Download != "https://plover.invalid/dl/2" || got[1].Attributes["magneturl"] != magnet {
		t.Errorf("both: %+v", got[1])
	}
	got, err = releasesOf(t, definition(t, "type: public", plainCaps, search), page)
	if err != nil || len(got) != 3 || got[2].Download != "magnet:?xt=urn:btih:"+hash+"&dn=Only+hash" {
		t.Fatalf("public: %+v, %v", got, err)
	}
	// A download field may itself select a magnet link.
	direct := definition(t, plainCaps, strings.Replace(search, "a.get", "a.mag", 1))
	if got, err := releasesOf(t, direct, page); err != nil || len(got) != 2 || got[1].Download != magnet {
		t.Fatalf("magnet as download: %+v, %v", got, err)
	}
}

func TestSearchPathEscaping(t *testing.T) {
	def := definition(t, plainCaps, strings.Replace(plainSearch, "- path: browse\n",
		"- path: 'find/{{ .Keywords }}/{{ join .Categories \",\" }}?k={{ .Keywords }}&s={{ re_replace .Keywords \"\\s+\" \"-\" }}'\n", 1))
	requests, err := def.SearchRequests(mustURL(t, "https://plover.invalid/"), Query{"q": {"a/b ?#&c"}, "cat": {"2040,5040"}},
		map[string]string{}, fixedNow)
	if err != nil {
		t.Fatal(err)
	}
	u := requests[0].URL
	if u.EscapedPath() != "/find/a%2Fb+%3F%23%26c/7,8" && u.EscapedPath() != "/find/a%2Fb+%3F%23%26c/7%2C8" {
		t.Fatalf("path %q", u.EscapedPath())
	}
	q := u.Query()
	if q.Get("k") != "a/b ?#&c" || q.Get("s") != "a/b-?#&c" || u.Fragment != "" {
		t.Fatalf("query %q", u.RawQuery)
	}
}

func mustURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u
}
