package tvdb

import (
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/metadata"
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

func TestPaginatedChanges(t *testing.T) {
	client, _ := fixtureClient(t, Credentials{APIKey: "invented-key"}, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v4/login" {
			loginReply(w, "invented-token")
			return
		}
		query := r.URL.Query()
		if r.URL.Path != "/v4/updates" || query.Get("type") != "episodes" || query.Get("since") != "1767225600" {
			t.Error("unexpected change feed request")
		}
		switch query.Get("page") {
		case "0":
			io.WriteString(w, `{"data":[{"recordId":501,"seriesId":101,"timeStamp":1767225600,"methodInt":2}],"links":{"next":"/v4/updates?page=1"}}`)
		case "1":
			io.WriteString(w, `{"data":[{"recordId":502,"seriesId":101,"timeStamp":1767225601,"methodInt":3,"mergeToId":501,"mergeToType":"episodes"}]}`)
		default:
			t.Error("unexpected change feed page")
			http.NotFound(w, r)
		}
	})
	since := time.Unix(1767225600, 0)
	batch, err := client.Changes(t.Context(), metadata.Episode, since)
	if err != nil || len(batch.Changes) != 2 {
		t.Fatalf("expected both pages of changes: %v", err)
	}
	first, second := batch.Changes[0], batch.Changes[1]
	if first.Ref != ref(metadata.Episode, 501) || first.Series == nil || *first.Series != ref(metadata.Series, 101) || !first.ChangedAt.Equal(since) || first.Deleted || first.MergedInto != nil {
		t.Fatal("updated record did not decode")
	}
	if second.Ref != ref(metadata.Episode, 502) || second.MergedInto == nil || *second.MergedInto != first.Ref || !second.Deleted {
		t.Fatal("merged record did not decode")
	}
}
