package acquisition

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestIndexerProtocols(t *testing.T) {
	for _, driver := range []string{Newznab, Torznab} {
		t.Run(driver, func(t *testing.T) {
			const key = "synthetic-private-key"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("apikey") != key || r.URL.Path != "/indexer/api" {
					t.Errorf("unexpected synthetic request path %s", r.URL.Path)
					w.WriteHeader(401)
					return
				}
				switch r.URL.Query().Get("t") {
				case "caps":
					fmt.Fprintf(w, `<caps><limits max="2"/><searching><search available="yes" supportedParams="q"/><movie-search available="yes" supportedParams="q,year,imdbid,tmdbid,rid"/></searching><categories><category id="2000" name="Movies"><subcat id="2040" name="%s"/></category></categories></caps>`, key)
				case "movie", "search":
					if r.URL.Query().Get("limit") != "2" || r.URL.Query().Get("offset") != "2" {
						t.Error("page parameters were not passed")
					}
					fmt.Fprintf(w, `<rss xmlns:x="http://example.test/%s"><channel><x:response total="3"/><item><guid>one</guid><title>A release</title><pubDate>Mon, 14 Dec 2026 08:00:00 +0000</pubDate><enclosure url="/indexer/api?t=get&amp;id=one&amp;apikey=%s" length="42"/><x:attr name="category" value="2040"/><x:attr name="seeders" value="17"/><x:attr name="group" value="alt.example"/></item></channel></rss>`, driver, key)
				case "get":
					fmt.Fprint(w, `<nzb xmlns="http://www.newzbin.com/DTD/2003/nzb"><file><segments><segment>message</segment></segments></file></nzb>`)
				default:
					t.Error("unexpected indexer action")
					w.WriteHeader(400)
				}
			}))
			defer server.Close()
			client, err := NewIndexer(server.URL+"/indexer/api", key)
			if err != nil {
				t.Fatal(err)
			}
			caps, err := client.Capabilities(t.Context())
			if err != nil || caps.MaxPage != 2 || len(caps.Modes["movie"]) != 4 || caps.Categories[0].Children[0].Name != "[redacted]" {
				t.Fatalf("caps=%+v err=%v", caps, err)
			}
			movie := Movie{Title: "A movie", Year: 2026, ExternalIDs: []string{"imdb:tt123", "tmdb:42"}}
			cats := ExpandCategories([]int{2000}, caps)
			queries := MovieQueries(movie, caps, nil, cats)
			if len(queries) != 3 || queries[0].Get("imdbid") != "123" || queries[1].Get("tmdbid") != "42" ||
				queries[2].Get("year") != "2026" || queries[2].Get("cat") != "2000,2040" {
				t.Fatalf("queries %v", queries)
			}
			for _, query := range []int{0, 1} {
				values := RecentQuery(cats)
				if query == 0 {
					values = queries[0]
				}
				page, err := client.Query(t.Context(), values, 2, caps.MaxPage)
				if err != nil || page.Count != 1 || page.Total == nil || *page.Total != 3 || len(page.Releases) != 1 {
					t.Fatalf("page=%+v err=%v", page, err)
				}
				r := page.Releases[0]
				if r.GUID != "one" || r.Size != 42 || !MatchesCategory(r.Categories, cats) || r.PublishedAt.IsZero() ||
					r.Attributes["seeders"] != "17" || r.Attributes["group"] != "alt.example" || strings.Contains(r.Download, key) {
					t.Fatalf("release=%+v", r)
				}
				if driver == Newznab {
					if _, err := client.FetchNZB(t.Context(), r.Download); err != nil {
						t.Fatal(err)
					}
				}
			}
		})
	}
}

func TestIndexerClassifiesErrorsWithoutCredentials(t *testing.T) {
	for _, tc := range []struct {
		status      int
		body, class string
	}{
		{200, `<error code="100" description="bad synthetic-private-key"/>`, "auth"},
		{200, `<error code="500" description="synthetic-private-key"/>`, "rate_limited"},
		{200, `<error code="900" description="temporary synthetic-private-key"/>`, "transient"},
		{200, "<html>bad synthetic-private-key</html>", "definition"},
		{200, `<error description="synthetic-private-key"/>`, "transient"},
		{200, `<error code="invalid" description="invalid API key"/>`, "transient"},
		{200, `<error code="200"/>`, "transient"},
		{200, `<error code="201"/>`, "transient"},
		{200, `<error code="202"/>`, "transient"},
		{200, `<error code="203"/>`, "transient"},
		{400, "", "transient"},
		{401, "", "auth"},
		{403, "", "auth"},
		{404, "", "transient"},
		{410, "", "transient"},
		{429, "", "rate_limited"},
		{503, "", "transient"},
	} {
		t.Run(fmt.Sprintf("%d-%s", tc.status, tc.class), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Retry-After", "15")
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			defer server.Close()
			client, err := NewIndexer(server.URL, "synthetic-private-key")
			if err != nil {
				t.Fatal(err)
			}
			_, err = client.Capabilities(t.Context())
			var upstream *RequestError
			if !errors.As(err, &upstream) || upstream.Class != tc.class || strings.Contains(err.Error(), "synthetic-private-key") {
				t.Fatalf("error=%v", err)
			}
			if tc.status == 429 && time.Until(upstream.RetryAt) < 10*time.Second {
				t.Fatal("missing Retry-After")
			}
			if _, err := client.FetchNZB(t.Context(), "http://127.0.0.1:1/api"); err == nil {
				t.Fatal("accepted a download outside the configured origin")
			}
		})
	}
}

func TestZnabReleaseAttributes(t *testing.T) {
	for _, protocol := range []string{Newznab, Torznab} {
		t.Run(protocol, func(t *testing.T) {
			attrs := map[string]string{
				"seeders": "20", "peers": "25", "infohash": "0123456789012345678901234567890123456789",
				"magneturl":            "magnet:?xt=urn:btih:0123456789012345678901234567890123456789",
				"downloadvolumefactor": "0.5", "uploadvolumefactor": "2", "minimumratio": "1.5",
				"minimumseedtime": "3600", "imdb": "42", "imdbid": "tt42", "tmdbid": "12",
				"tvdbid": "34", "tvmazeid": "56", "traktid": "78", "doubanid": "90",
				"mbid": "00000000-0000-4000-8000-000000000000", "isbn": "9780000000000",
				"poster": "test", "group": "alt.example",
				"usenetdate": "Wed, 30 Dec 2026 00:00:00 +0000",
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprintf(w, `<rss xmlns:n="http://example.test/%s"><channel><item><guid>guid</guid>`, protocol)
				for name, value := range attrs {
					fmt.Fprintf(w, `<n:attr name="%s" value="%s"/>`, strings.ToUpper(name), value)
				}
				fmt.Fprint(w, `</item></channel></rss>`)
			}))
			defer server.Close()
			client, err := NewIndexer(server.URL, "")
			if err != nil {
				t.Fatal(err)
			}
			defer client.CloseIdleConnections()
			page, err := client.Query(t.Context(), url.Values{"t": {"search"}}, 0, 100)
			if err != nil || len(page.Releases) != 1 || !maps.Equal(page.Releases[0].Attributes, attrs) {
				t.Fatalf("mapped attributes: %v, %v", page, err)
			}
		})
	}
}

func TestZnabPayloadErrorsAndChallenge(t *testing.T) {
	for _, driver := range []string{Newznab, Torznab} {
		t.Run(driver, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Query().Get("id") {
				case "deleted":
					fmt.Fprint(w, `<error code="300" description="synthetic-passkey"/>`)
				case "not-found":
					w.WriteHeader(http.StatusNotFound)
				case "gone":
					w.WriteHeader(http.StatusGone)
				case "challenge":
					w.Header().Set("Server", "cloudflare")
					w.WriteHeader(http.StatusForbidden)
					fmt.Fprint(w, "<title>Just a moment</title>synthetic-cookie")
				case "auth":
					fmt.Fprint(w, `<error code="900" description="Login failed: synthetic-cookie"/>`)
				case "limit":
					w.Header().Set("Retry-After", "90")
					fmt.Fprint(w, `<error code="900" description="API rate limit exceeded: synthetic-api-key"/>`)
				default:
					fmt.Fprint(w, "synthetic-passkey")
				}
			}))
			defer server.Close()
			client, err := NewIndexer(server.URL, "synthetic-api-key")
			if err != nil {
				t.Fatal(err)
			}
			defer client.CloseIdleConnections()
			fetch := client.FetchNZB
			if driver == Torznab {
				fetch = client.FetchTorrent
			}
			var unavailable *ErrReleaseUnavailable
			var invalid *ErrPayloadInvalid
			var auth *ErrAuthFailed
			var backoff *ErrBackoff
			for _, tc := range []struct {
				id    string
				kind  any
				class string
			}{
				{"deleted", &unavailable, "release_unavailable"},
				{"not-found", &unavailable, "release_unavailable"},
				{"gone", &unavailable, "release_unavailable"},
				{"invalid", &invalid, "definition"},
				{"auth", &auth, "auth"},
				{"challenge", &backoff, "transient"},
				{"limit", &backoff, "rate_limited"},
			} {
				_, err := fetch(t.Context(), "/api?t=get&id="+tc.id)
				var classified *RequestError
				if !errors.As(err, tc.kind) || !errors.As(err, &classified) || classified.Class != tc.class ||
					strings.Contains(err.Error(), "synthetic-") {
					t.Fatalf("%s: unexpected error %v", tc.id, err)
				}
				if tc.id == "limit" && time.Until(backoff.Until) < time.Minute {
					t.Fatalf("XML rate limit lost Retry-After: %v", backoff)
				}
			}
		})
	}
}

func TestZnabAdvertisedDefaultPageSize(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `<caps><limits default="25"/></caps>`)
	}))
	defer server.Close()
	client, err := NewIndexer(server.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()
	caps, err := client.Capabilities(t.Context())
	if err != nil || caps.MaxPage != 25 {
		t.Fatalf("default page size = %d, error = %v", caps.MaxPage, err)
	}
}
