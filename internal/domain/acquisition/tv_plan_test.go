package acquisition

import (
	"fmt"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/arr"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

func TestTVEpisodeQueries(t *testing.T) {
	const title = "Harbor Signal"
	standard := TVEpisode{Title: "  " + title + "  ", TVDBID: 12345, Season: 1, Episode: 2}
	daily := TVEpisode{Title: "Evening Ledger", TVDBID: 777, Season: 2026, Episode: 140, Daily: true, AirDate: "2026-12-20"}
	for _, test := range []struct {
		name      string
		episode   TVEpisode
		modes     map[string][]string
		overrides map[string][]string
		want      []string
	}{
		{name: "ID and exact title", episode: standard, modes: map[string][]string{"tv": {"q", "tvdbid", "season", "ep"}, "search": {"q"}},
			want: []string{"cat=5000%2C5040&ep=2&season=1&t=tvsearch&tvdbid=12345", "cat=5000%2C5040&ep=2&q=Harbor+Signal&season=1&t=tvsearch"}},
		{name: "ID then generic title fallback", episode: standard, modes: map[string][]string{"tv": {"tvdbid", "season", "ep"}, "search": {"q"}},
			want: []string{"cat=5000%2C5040&ep=2&season=1&t=tvsearch&tvdbid=12345", "cat=5000%2C5040&q=Harbor+Signal+S01E02&t=search"}},
		{name: "only generic search can express the episode", episode: standard, modes: map[string][]string{"tv": {"tvdbid", "season", "q"}, "search": {"q"}},
			want: []string{"cat=5000%2C5040&q=Harbor+Signal+S01E02&t=search"}},
		{name: "TV mode only has text", episode: standard, modes: map[string][]string{"tv": {"q"}},
			want: []string{"cat=5000%2C5040&q=Harbor+Signal+S01E02&t=tvsearch"}},
		{name: "override suppresses the ID", episode: standard, modes: map[string][]string{"tv": {"q", "tvdbid", "season", "ep"}},
			overrides: map[string][]string{"tv": {"q", "season", "ep"}}, want: []string{"cat=5000%2C5040&ep=2&q=Harbor+Signal&season=1&t=tvsearch"}},
		{name: "explicit empty TV override", episode: standard, modes: map[string][]string{"tv": {"q", "tvdbid", "season", "ep"}, "search": {"q"}},
			overrides: map[string][]string{"tv": {}}, want: []string{"cat=5000%2C5040&q=Harbor+Signal+S01E02&t=search"}},
		{name: "no ID on title criterion", episode: TVEpisode{Title: title, Season: 1, Episode: 2}, modes: map[string][]string{"tv": {"q", "tvdbid", "season", "ep"}},
			want: []string{"cat=5000%2C5040&ep=2&q=Harbor+Signal&season=1&t=tvsearch"}},
		{name: "season query would be too broad", episode: standard, modes: map[string][]string{"tv": {"tvdbid", "season"}}},
		{name: "scene aliases add title tiers", episode: TVEpisode{Title: title, TVDBID: 12345, Season: 1, Episode: 2, Aliases: []string{"Hafen Signal", "harbor signal"}},
			modes: map[string][]string{"tv": {"q", "tvdbid", "season", "ep"}},
			want: []string{"cat=5000%2C5040&ep=2&season=1&t=tvsearch&tvdbid=12345", "cat=5000%2C5040&ep=2&q=Harbor+Signal&season=1&t=tvsearch",
				"cat=5000%2C5040&ep=2&q=Hafen+Signal&season=1&t=tvsearch", "cat=5000%2C5040&ep=2&q=harbor+signal&season=1&t=tvsearch"}},
		{name: "no special search", episode: TVEpisode{Title: title, TVDBID: 12345, Season: 0, Episode: 2}, modes: map[string][]string{"search": {"q"}}},
		{name: "no pack search", episode: TVEpisode{Title: title, TVDBID: 12345, Season: 1}, modes: map[string][]string{"search": {"q"}}},
		{name: "no title", episode: TVEpisode{Title: " ", TVDBID: 12345, Season: 1, Episode: 2}, modes: map[string][]string{"search": {"q"}}},
		// The daily episode aired 2026-12-20 23:30 in New York (2026-12-21 UTC).
		{name: "daily ID and local date title", episode: daily, modes: map[string][]string{"tv": {"q", "tvdbid", "season", "ep"}, "search": {"q"}},
			want: []string{"cat=5000%2C5040&ep=12%2F20&season=2026&t=tvsearch&tvdbid=777", "cat=5000%2C5040&q=Evening+Ledger+2026.12.20&t=tvsearch"}},
		{name: "daily generic title", episode: daily, modes: map[string][]string{"tv": {"tvdbid", "season"}, "search": {"q"}},
			want: []string{"cat=5000%2C5040&q=Evening+Ledger+2026.12.20&t=search"}},
		{name: "daily ignores numbers", episode: TVEpisode{Title: "Evening Ledger", TVDBID: 777, Season: 2026, Episode: 140, Daily: true},
			modes: map[string][]string{"tv": {"q", "tvdbid", "season", "ep"}, "search": {"q"}}},
		{name: "daily invalid date", episode: TVEpisode{Title: "Evening Ledger", Daily: true, AirDate: "2026-12-21T04:30:00Z"},
			modes: map[string][]string{"search": {"q"}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			queries := TVEpisodeQueries(test.episode, Caps{Modes: test.modes}, test.overrides, []int{5000, 5040})
			var encoded []string
			for _, query := range queries {
				encoded = append(encoded, query.Encode())
			}
			if !slices.Equal(encoded, test.want) {
				t.Fatalf("queries = %v, want %v", encoded, test.want)
			}
		})
	}
}

func TestTVEpisodePlansQueriesMatchesAndFetchesSyntheticNZB(t *testing.T) {
	const nzb = `<nzb xmlns="http://www.newzbin.com/DTD/2003/nzb"><file><segments><segment>accepted-message</segment></segments></file></nzb>`
	const key = "synthetic-tv-indexer-token"
	var fetched atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		if query.Get("apikey") != key || r.URL.Path != "/api" {
			t.Error("unexpected request to the synthetic indexer")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch query.Get("t") {
		case "caps":
			fmt.Fprint(w, `<caps><limits max="20"/><searching><tv-search available="yes" supportedParams="tvdbid,q,season,ep"/></searching><categories><category id="5000" name="TV"/></categories></caps>`)
		case "tvsearch":
			want := url.Values{"apikey": {key}, "cat": {"5000"}, "ep": {"2"}, "limit": {"20"},
				"offset": {"0"}, "season": {"1"}, "t": {"tvsearch"}, "tvdbid": {"12345"}}
			if query.Encode() != want.Encode() {
				t.Error("unexpected structured TV search parameters")
			}
			fmt.Fprint(w, `<rss><channel>
<item><guid>wrong-title</guid><title>Harbor.Signal.After.Dark.S01E02.1080p.WEB-DL</title><enclosure url="/api?t=get&amp;id=wrong-title" length="10"/></item>
<item><guid>wrong-episode</guid><title>Harbor.Signal.S01E03.1080p.WEB-DL</title><enclosure url="/api?t=get&amp;id=wrong-episode" length="10"/></item>
<item><guid>pack</guid><title>Harbor.Signal.S01E02-E03.1080p.WEB-DL</title><enclosure url="/api?t=get&amp;id=pack" length="10"/></item>
<item><guid>accepted</guid><title>Harbor.Signal.S01E02.1080p.WEB-DL</title><enclosure url="/api?t=get&amp;id=accepted" length="10"/></item>
</channel></rss>`)
		case "get":
			id := query.Get("id")
			if id != "accepted" {
				t.Error("a rejected candidate was fetched")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			fetched.Add(1)
			fmt.Fprint(w, nzb)
		default:
			t.Error("unexpected action at the synthetic indexer")
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(server.Close)

	client, err := NewIndexer(server.URL, key)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.CloseIdleConnections)
	caps, err := client.Capabilities(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	target := TVEpisode{Title: "Harbor Signal", TVDBID: 12345, Season: 1, Episode: 2}
	queries := TVEpisodeQueries(target, caps, nil, []int{5000})
	if len(queries) != 2 {
		t.Fatalf("expected ID and text tiers, got %v", queries)
	}
	page, err := client.Query(t.Context(), queries[0], 0, caps.MaxPage)
	if err != nil || len(page.Releases) != 4 {
		t.Fatalf("query returned %d releases, err = %v", len(page.Releases), err)
	}
	for _, release := range page.Releases {
		if strings.Contains(release.Download, key) {
			t.Fatal("indexer key leaked into the release download URL")
		}
		if !(arr.Engine{}).MatchTVSingleEpisode(release.Title, target.Title, target.Season, target.Episode) {
			continue
		}
		data, err := client.FetchNZB(t.Context(), release.Download)
		if err != nil || string(data) != nzb {
			t.Fatalf("FetchNZB() returned a different payload or an error: %v", err)
		}
	}
	if count := fetched.Load(); count != 1 {
		t.Fatalf("fetched the accepted synthetic release %d times, want once", count)
	}
}
