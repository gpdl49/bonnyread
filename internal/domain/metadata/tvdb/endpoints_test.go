package tvdb

import (
	"io"
	"net/http"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/metadata"
)

func TestEpisodePaginationAndOrder(t *testing.T) {
	client, _ := fixtureClient(t, Credentials{APIKey: "invented-key"}, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path + "?" + r.URL.RawQuery {
		case "/v4/login?":
			loginReply(w, "invented-token")
		case "/v4/series/101/episodes/default?page=0":
			io.WriteString(w, `{"data":{"series":{"id":101},"episodes":[{"id":501,"seriesId":101,"name":"The Missing Compass","seasonNumber":0,"number":1,"aired":null,"airsBeforeSeason":1,"airsBeforeEpisode":1,"nameTranslations":["eng","fra"]}]},"links":{"next":"https://pager.invalid/v4/series/101/episodes/default?page=1"}}`)
		case "/v4/series/101/episodes/default?page=1":
			io.WriteString(w, `{"data":{"series":{"id":101},"episodes":[{"id":502,"seriesId":101,"name":"A Map of Tides","seasonNumber":1,"number":2,"aired":"2025-01-23","airsAfterSeason":1}]},"links":{"next":null}}`)
		case "/v4/series/101/episodes/absolute?page=0":
			io.WriteString(w, `{"data":{"series":{"id":101},"episodes":[{"id":502,"seriesId":101,"number":42,"absoluteNumber":42}]}}`)
		case "/v4/series/101/episodes/absolute?page=1":
			io.WriteString(w, `{"data":{"series":{"id":101},"episodes":[]},"links":{"next":"?page=1"}}`)
		default:
			t.Error("unexpected episode pagination request")
			http.NotFound(w, r)
		}
	})
	episodes, err := client.Episodes(t.Context(), 101, DefaultOrder)
	if err != nil {
		t.Fatal(err)
	}
	if len(episodes) != 2 || episodes[0].ID != 501 || episodes[1].ID != 502 {
		t.Fatal("default order did not preserve both pages")
	}
	special := episodes[0]
	regular := episodes[1]
	if special.Aired != nil || special.AirsBeforeSeason == nil || *special.AirsBeforeSeason != 1 || special.AirsBeforeEpisode == nil || *special.AirsBeforeEpisode != 1 || len(special.NameTranslations) != 2 || regular.Aired == nil || *regular.Aired != "2025-01-23" || regular.AirsAfterSeason == nil || *regular.AirsAfterSeason != 1 {
		t.Fatal("episode air dates, translations or specials placement did not decode")
	}
	page, err := client.EpisodesPage(t.Context(), 101, AbsoluteOrder, 0)
	if err != nil || page.NextPage != nil || page.SeriesID != 101 || len(page.Episodes) != 1 || page.Episodes[0].Number != 42 || page.Episodes[0].AbsoluteNumber == nil || *page.Episodes[0].AbsoluteNumber != 42 {
		t.Fatalf("absolute order page did not decode: %v", err)
	}
	if _, err := client.EpisodesPage(t.Context(), 101, AbsoluteOrder, 1); err == nil {
		t.Fatal("expected an error for pagination that repeats the current page")
	}
}

func TestSearchRemoteID(t *testing.T) {
	client, _ := fixtureClient(t, Credentials{APIKey: "invented-key"}, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v4/login":
			loginReply(w, "invented-token")
		case "/v4/search/remoteid/tt999999999", "/v4/search/remoteid/999999999":
			io.WriteString(w, `{"data":[{"series":{"id":101,"name":"The Lantern Cartographers"}},{"episode":{"id":501,"name":"The Missing Compass"}},{"movie":{"id":601}}]}`)
		default:
			t.Error("unexpected remote ID search request")
			http.NotFound(w, r)
		}
	})
	for _, id := range []string{"tt999999999", "999999999"} {
		matches, err := client.Search(t.Context(), metadata.Query{RemoteID: id})
		if err != nil || len(matches) != 2 || matches[0].Ref != ref(metadata.Series, 101) || matches[0].Name == "" || matches[1].Ref != ref(metadata.Episode, 501) {
			t.Fatalf("unexpected remote ID matches: %v", err)
		}
	}
}
