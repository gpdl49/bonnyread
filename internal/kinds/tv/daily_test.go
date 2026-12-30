package tv

import (
	"net/url"
	"reflect"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexer"
)

func TestTVDailyIndexerQueries(t *testing.T) {
	episode := acquisition.TVEpisode{Title: "Evening Ledger", TVDBID: 42, Daily: true, AirDate: "2027-01-05"}
	caps := acquisition.Caps{Modes: map[string][]string{"tv": {"tvdbid", "imdbid", "tvmazeid", "tmdbid", "season", "ep", "q"}}}
	ids := map[string]string{"imdb": "tt1234567", "tvmaze": "8", "tmdb": "9"}
	text := url.Values{"t": {"tvsearch"}, "q": {"Evening Ledger 2027.01.05"}, "cat": {"5000"}}
	for _, tt := range []struct {
		driver     indexer.Driver
		definition string
		idParams   []string
	}{
		{indexer.DriverNewznab, "", []string{"tvdbid=42", "imdbid=1234567", "tvmazeid=8", "tmdbid=9"}},
		{indexer.DriverTorznab, "", []string{"tvdbid=42", "imdbid=1234567", "tvmazeid=8", "tmdbid=9"}},
		{indexer.DriverNative, "filelist", nil},
		{indexer.DriverNative, "broadcasthenet", []string{"tvdbid=42", "imdbid=1234567", "tvmazeid=8", "tmdbid=9"}},
		{indexer.DriverCardigann, "", nil},
	} {
		var want []url.Values
		for _, pair := range tt.idParams {
			params, err := url.ParseQuery(pair)
			if err != nil {
				t.Fatal(err)
			}
			params.Set("season", "2027")
			params.Set("ep", "01/05")
			params.Set("t", "tvsearch")
			params.Set("cat", "5000")
			want = append(want, params)
		}
		want = append(want, text)
		row := &ent.Indexer{Driver: tt.driver, DefinitionID: tt.definition}
		if tt.driver == indexer.DriverCardigann {
			row.SearchParameters = map[string][]string{"tv": {"q"}}
		}
		if got := dailyEpisodeQueries(episode, ids, row, caps, []int{5000}); !reflect.DeepEqual(got, want) {
			t.Errorf("%s/%s: got %v, want %v", tt.driver, tt.definition, got, want)
		}
	}
}
