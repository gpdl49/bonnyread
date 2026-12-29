package engine

// Cases ported from the runtime tests of closed PR #193 and rewritten for this
// client. All definitions and pages are project-authored and synthetic.

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
)

func wantRequestClass(t *testing.T, err error, class string) *acquisition.RequestError {
	t.Helper()
	var request *acquisition.RequestError
	if !errors.As(err, &request) || request.Class != class {
		t.Fatalf("error = %v, want class %s", err, class)
	}
	return request
}

func TestPortedLoginCookiesKeywordsAndRawInput(t *testing.T) {
	s := newSite(t, func(w http.ResponseWriter, r *http.Request) {
		if protected(w, r) {
			return
		}
		startSession(w, r, "/home")
	})
	def := definition(t, `
caps:
  categorymappings:
    - {id: 7, cat: Movies/HD}
    - {id: 8, cat: TV/HD}
    - {id: 9, cat: Movies/SD, default: true}
  modes:
    search: [q]
login:
  method: post
  path: login.php
  cookies: ["js=1"]`, loginTest, strings.Replace(plainSearch, "q: '{{ .Keywords }}'", `q: '{{ .Keywords }}'
    $raw: '{{ range .Categories }}cat[]={{.}}&{{end}}x=a b'
    empty: '{{ .Query.IMDBID }}'
  keywordsfilters:
    - name: re_replace
      args: ['\bS(\d{2})\b', 'Season $1']
    - name: tolower`, 1))
	c := s.client(t, def, nil)
	if _, err := c.Search(context.Background(), Query{"t": {"tvsearch"}, "q": {"Show"}, "season": {"1"}, "cat": {"2000"}}); err != nil {
		t.Fatal(err)
	}
	if got := s.one(t, "/login.php").Cookie; got != "js=1" {
		t.Fatalf("login cookie = %q", got)
	}
	// Empty inputs are dropped and $raw pairs are escaped.
	if got, want := s.one(t, "/browse").RawQuery, "q=show+season+01&cat%5B%5D=9&cat%5B%5D=7&x=a+b"; got != want {
		t.Fatalf("query = %q, want %q", got, want)
	}
	// A query without categories uses the default ones.
	if _, err := c.Search(context.Background(), Query{}); err != nil {
		t.Fatal(err)
	}
	if got, want := s.requests("/browse")[1].RawQuery, "cat%5B%5D=9&x=a+b"; got != want {
		t.Fatalf("recent query = %q, want %q", got, want)
	}
}

func TestPortedAllowEmptyInputs(t *testing.T) {
	s := newSite(t, func(w http.ResponseWriter, _ *http.Request) { page(w, resultPage) })
	def := definition(t, plainCaps, strings.Replace(plainSearch, "search:\n", "search:\n  allowEmptyInputs: true\n", 1))
	if _, err := s.client(t, def, nil).Search(context.Background(), Query{}); err != nil {
		t.Fatal(err)
	}
	if got := s.one(t, "/browse").RawQuery; got != "q=" {
		t.Fatalf("query = %q", got)
	}
}

func TestPortedFormLoginBySelectors(t *testing.T) {
	const form = `<form id="signin" action="takelogin.php?x=1">
<input type="hidden" name="csrf" value="tok123">
<input type="text" name="user_field" placeholder="Username">
<input type="password" name="pass_field" placeholder="Password">
<input type="checkbox" name="remember" checked><input type="checkbox" name="unchecked" value="1">
<select name="lang"><option value="de">de</option><option value="en" selected>en</option></select>
</form>`
	s := newSite(t, func(w http.ResponseWriter, r *http.Request) {
		if protected(w, r) {
			return
		}
		if r.URL.Path == "/login.php" {
			page(w, form)
			return
		}
		startSession(w, r, "/home")
	})
	def := definition(t, plainCaps, userSettings, `
login:
  method: form
  path: login.php
  form: form#signin
  selectors: true
  inputs:
    'input[placeholder="Username"]': '{{ .Config.username }}'
    'input[placeholder="Password"]': '{{ .Config.password }}'`, loginTest, plainSearch)
	search(t, s.client(t, def, map[string]string{"username": "u", "password": "p"}))
	post := s.one(t, "/takelogin.php")
	got := post.form(t)
	want := url.Values{"csrf": {"tok123"}, "user_field": {"u"}, "pass_field": {"p"}, "remember": {"on"}, "lang": {"en"}}
	if got.Encode() != want.Encode() || post.RawQuery != "x=1" {
		t.Fatalf("form = %v, query = %q", got, post.RawQuery)
	}
}

func TestPortedPastedCookieHeaderLine(t *testing.T) {
	s := newSite(t, func(w http.ResponseWriter, r *http.Request) { protected(w, r) })
	def := definition(t, plainCaps, `
settings:
  - {name: cookie, type: text}
login:
  method: cookie
  inputs:
    cookie: '{{ .Config.cookie }}'`, loginTest, plainSearch)
	search(t, s.client(t, def, map[string]string{"cookie": "Cookie: sess=good; lang=en"}))
}

func TestPortedJSONAPIKey(t *testing.T) {
	s := newSite(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(w, `{"data":[{"cat":"3","name":"Anime","link":"/get/1","added":"1700000000"}]}`)
	})
	def := definition(t, `
caps:
  categorymappings:
    - {id: "3", cat: TV/Anime}
  modes:
    tv-search: [q, season, ep]
settings:
  - {name: apikey, type: text}
  - {name: freeleech, type: checkbox, default: false}
  - {name: sort, type: select, default: seeders, options: {seeders: s}}
search:
  headers:
    Authorization: ['Bearer {{ .Config.apikey }}']
  paths:
    - path: api/torrents
      method: post
      response: {type: json}
  inputs:
    name: '{{ .Keywords }}'
    type: '{{ .Query.Type }}'
    season: '{{ .Query.Season }}'
    ep: '{{ .Query.Ep }}'
    imdb: '{{ .Query.IMDBIDShort }}'
    free: '{{ if .Config.freeleech }}1{{ else }}{{ end }}'
    sort: '{{ .Config.sort }}'
  rows:
    selector: data
  fields:
    category: {selector: cat}
    title: {selector: name}
    download: {selector: link}
    date: {selector: added}`)
	c := s.client(t, def, map[string]string{"apikey": "key"})
	got, err := c.Search(context.Background(), Query{"t": {"tvsearch"}, "q": {"a b"}, "season": {"2"}, "ep": {"3"}, "imdbid": {"tt0000001"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !slices.Equal(got[0].Categories, []int{5070}) || got[0].PublishedAt.Unix() != 1700000000 {
		t.Fatalf("releases = %+v", got)
	}
	form := s.one(t, "/api/torrents").form(t)
	want := url.Values{"name": {"a b S02E03"}, "type": {"tvsearch"}, "season": {"2"}, "ep": {"3"}, "imdb": {"0000001"}, "sort": {"seeders"}}
	if form.Encode() != want.Encode() {
		t.Fatalf("form = %v", form)
	}
	// A rejected key without a login block is an auth failure.
	err = searchErr(s.client(t, def, map[string]string{"apikey": "no"}))
	wantRequestClass(t, err, "auth")
}

func TestPortedSiteEncodingAndNegatedPathCategories(t *testing.T) {
	s := newSite(t, func(w http.ResponseWriter, _ *http.Request) {
		// "Ы" in windows-1251.
		_, _ = w.Write([]byte("<table class=list><tr class=row><td><a class=name href=\"/f.torrent\">\xdb</a></td></tr></table>"))
	})
	def := definition(t, "encoding: windows-1251", plainCaps, `
search:
  paths:
    - path: hd
      categories: [7]
    - path: tv
      categories: [8]
    - path: other
      categories: ["!", 7]
  inputs:
    q: '{{ .Keywords }}'
  rows:
    selector: tr.row
  fields:
    title: {selector: a.name}
    download: {selector: a.name, attribute: href}`)
	c := s.client(t, def, nil)
	got, err := c.Search(context.Background(), Query{"q": {"Ы"}, "cat": {"5040"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Title != "Ы" {
		t.Fatalf("releases = %+v", got)
	}
	if q := s.one(t, "/tv").RawQuery; q != "q=%DB" {
		t.Fatalf("query = %q", q)
	}
	s.one(t, "/other")
	if len(s.requests("/hd")) != 0 {
		t.Fatal("searched a path outside the query categories")
	}
}

func TestPortedDownloadSelectorTemplate(t *testing.T) {
	s := newSite(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/details" {
			page(w, `<a href="other.php">o</a><a href="download.php?id=7">d</a>`)
			return
		}
		_, _ = io.WriteString(w, torrentBody)
	})
	def := definition(t, plainCaps, `
settings:
  - {name: link, type: select, default: download.php, options: {download.php: d}}`, plainSearch, `
download:
  selectors:
    - selector: 'a[href^="{{ .Config.link }}"]'
      attribute: href`)
	got, err := s.client(t, def, nil).Download(context.Background(), "details")
	if err != nil || string(got.Torrent) != torrentBody {
		t.Fatal(got, err)
	}
	s.one(t, "/download.php")
}

func TestPortedInfohashFilter(t *testing.T) {
	s := newSite(t, func(w http.ResponseWriter, _ *http.Request) {
		page(w, `<h1>A Title</h1><a href="magnet:?xt=urn:btih:ABCDEF0123456789ABCDEF0123456789ABCDEF01&amp;tr=x">m</a>`)
	})
	def := definition(t, plainCaps, plainSearch, `
download:
  infohash:
    hash:
      selector: a[href^="magnet:"]
      attribute: href
      filters:
        - name: regexp
          args: "([A-Fa-f0-9]{40})"
    title:
      selector: h1`)
	got, err := s.client(t, def, nil).Download(context.Background(), "details")
	if err != nil || got.Magnet != "magnet:?xt=urn:btih:ABCDEF0123456789ABCDEF0123456789ABCDEF01&dn=A+Title" {
		t.Fatal(got, err)
	}
}

func TestPortedErrorClasses(t *testing.T) {
	status, body := http.StatusTooManyRequests, ""
	s := newSite(t, func(w http.ResponseWriter, _ *http.Request) {
		if status == http.StatusTooManyRequests {
			w.Header().Set("Retry-After", "120")
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	})
	c := s.client(t, definition(t, plainCaps, plainSearch), nil)
	if retry := wantRequestClass(t, searchErr(c), "rate_limited").RetryAt; !retry.Equal(fixedNow.Add(2 * time.Minute)) {
		t.Fatalf("RetryAt = %v", retry)
	}
	status = http.StatusForbidden
	wantRequestClass(t, searchErr(c), "auth")

	// A JSON rows path that is gone is a definition error.
	status, body = http.StatusOK, `{"renamed":[]}`
	gone := s.client(t, definition(t, plainCaps, `
search:
  paths:
    - path: api
      response: {type: json}
  rows: {selector: data}
  fields:
    title: {selector: name}
    download: {selector: link}`), nil)
	var broken *DefinitionError
	if err := searchErr(gone); !errors.As(err, &broken) {
		t.Fatalf("missing rows path: %v", err)
	}

	s.Close()
	wantRequestClass(t, searchErr(c), "transient")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.Search(ctx, Query{}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestPortedRejects(t *testing.T) {
	for _, raw := range []string{"http://u:p@site.invalid/", "file:///etc"} {
		base, _ := url.Parse(raw)
		if _, err := NewClient(definition(t, plainCaps, plainSearch), base, nil, http.DefaultClient); err == nil {
			t.Errorf("base %s accepted", raw)
		}
	}
	valid := "id: plover\nname: Plover\nlinks:\n  - https://plover.invalid/\n" + plainCaps + plainSearch
	for name, body := range map[string]string{
		"yaml":     "a: [",
		"template": strings.Replace(valid, "'{{ .Keywords }}'", "'{{ .Keywords '", 1),
	} {
		if _, err := Parse("plover.yml", []byte(body)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	s := newSite(t, func(w http.ResponseWriter, _ *http.Request) { page(w, resultPage) })
	for name, def := range map[string]*Definition{
		"response": definition(t, plainCaps, strings.Replace(plainSearch, "- path: browse\n", "- path: browse\n      response: {type: csv}\n", 1)),
		"selector": definition(t, plainCaps, strings.Replace(plainSearch, "selector: a.name", "selector: a:hover", 1)),
		"method":   definition(t, plainCaps, plainSearch, "login:\n  method: oauth"),
	} {
		var broken *DefinitionError
		if err := searchErr(s.client(t, def, nil)); !errors.As(err, &broken) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Requests never leave the configured site's host, as for Torznab downloads.
func TestClientRejectsOffSiteURLs(t *testing.T) {
	var offsite int
	other := newSite(t, func(w http.ResponseWriter, r *http.Request) { offsite++ })
	s := newSite(t, func(w http.ResponseWriter, r *http.Request) {
		page(w, `<a class="get" href="`+other.URL+`/x.torrent">dl</a>`)
	})
	def := definition(t, plainCaps, plainSearch, `
download:
  selectors:
    - selector: a.get
      attribute: href`)
	c := s.client(t, def, nil)
	for _, raw := range []string{other.URL + "/x.torrent", s.URL + "/details.php?id=1"} {
		var defErr *DefinitionError
		if _, err := c.Download(t.Context(), raw); !errors.As(err, &defErr) {
			t.Errorf("%s: %v", raw, err)
		}
	}
	if offsite != 0 {
		t.Fatalf("%d requests reached the other host", offsite)
	}
}
