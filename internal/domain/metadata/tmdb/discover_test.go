package tmdb

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/metadata"
)

// Responses are invented JSON shaped like the TMDb v3 docs.
func TestDiscoverEndpoints(t *testing.T) {
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		page := func(results string) {
			_, _ = fmt.Fprintf(w, `{"page":%s,"total_pages":900,"results":[%s]}`, query.Get("page"), results)
		}
		switch r.URL.Path {
		case "/3/trending/movie/week", "/3/movie/popular", "/3/movie/upcoming":
			page(`{"id":7,"title":"Invented Film","release_date":"2031-02-03","overview":"Invented."},{"id":7,"title":"Duplicate"},{"id":0,"title":"No ID"}`)
		case "/3/tv/on_the_air", "/3/tv/popular":
			page(`{"id":8,"name":"Invented Show","first_air_date":"2030-05-06"}`)
		case "/3/discover/movie":
			if query.Get("with_genres") != "18|35" || query.Get("primary_release_year") != "2031" ||
				query.Get("sort_by") != "popularity.desc" || query.Get("include_adult") != "false" {
				t.Errorf("discover query = %v", query)
			}
			page(`{"id":9,"title":"Filtered"}`)
		case "/3/discover/tv":
			if query.Get("with_networks") != "49" || query.Get("first_air_date_year") != "2030" {
				t.Errorf("discover tv query = %v", query)
			}
			page(`{"id":10,"name":"Filtered Show"}`)
		case "/3/movie/7/recommendations", "/3/tv/8/similar":
			page(`{"id":11,"title":"Related","name":"Related"}`)
		case "/3/person/12":
			_, _ = fmt.Fprint(w, `{"id":12,"name":"Invented Person","combined_credits":{"cast":[{"id":7,"media_type":"movie","title":"Invented Film"},{"id":8,"media_type":"tv","name":"Invented Show"}],"crew":[{"id":7,"media_type":"movie","title":"Invented Film"},{"id":5,"media_type":"person","name":"x"}]}}`)
		case "/3/collection/13":
			_, _ = fmt.Fprint(w, `{"id":13,"name":"Invented Collection","parts":[{"id":7,"title":"Invented Film","release_date":"2031-02-03"}]}`)
		case "/3/search/keyword", "/3/search/company":
			page(`{"id":14,"name":"invented"},{"id":0,"name":"none"}`)
		case "/3/network/49":
			_, _ = fmt.Fprint(w, `{"id":49,"name":"Invented Network"}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	ctx := t.Context()
	for _, list := range []metadata.DiscoverList{metadata.ListTrending, metadata.ListPopular, metadata.ListUpcoming} {
		got, err := client.List(ctx, metadata.Movie, list, 2)
		if err != nil || got.Page != 2 || got.TotalPages != maxPage || len(got.Items) != 1 ||
			got.Items[0] != (metadata.DiscoverItem{Ref: ref(metadata.Movie, 7), Title: "Invented Film", Year: 2031, Overview: "Invented."}) {
			t.Errorf("%s = %+v, %v", list, got, err)
		}
	}
	if got, err := client.List(ctx, metadata.Series, metadata.ListUpcoming, 1); err != nil || got.Items[0].Ref != ref(metadata.Series, 8) || got.Items[0].Year != 2030 {
		t.Errorf("upcoming tv = %+v, %v", got, err)
	}
	if got, err := client.Discover(ctx, metadata.Movie, metadata.DiscoverFilter{Genres: []int64{18, 35}, Year: 2031, SortBy: "popularity.desc"}); err != nil || got.Items[0].Title != "Filtered" {
		t.Errorf("discover = %+v, %v", got, err)
	}
	if got, err := client.Discover(ctx, metadata.Series, metadata.DiscoverFilter{Networks: []int64{49}, Year: 2030}); err != nil || got.Items[0].Title != "Filtered Show" {
		t.Errorf("discover tv = %+v, %v", got, err)
	}
	for _, bad := range []metadata.DiscoverFilter{{SortBy: "random"}, {Genres: []int64{-1}}, {Networks: []int64{1}}, {Year: 10000}} {
		if _, err := client.Discover(ctx, metadata.Movie, bad); err == nil {
			t.Errorf("filter %+v was accepted", bad)
		}
	}
	if got, err := client.Related(ctx, ref(metadata.Movie, 7), metadata.Recommendations, 1); err != nil || got.Items[0].Ref != ref(metadata.Movie, 11) {
		t.Errorf("recommendations = %+v, %v", got, err)
	}
	if got, err := client.Related(ctx, ref(metadata.Series, 8), metadata.Similar, 1); err != nil || got.Items[0].Ref != ref(metadata.Series, 11) {
		t.Errorf("similar = %+v, %v", got, err)
	}
	if _, err := client.Related(ctx, ref(metadata.Movie, 7), "sequels", 1); err == nil {
		t.Error("unknown relation was accepted")
	}
	person, err := client.Person(ctx, 12)
	if err != nil || person.Name != "Invented Person" || len(person.Credits) != 2 || person.Credits[1].Ref != ref(metadata.Series, 8) {
		t.Errorf("person = %+v, %v", person, err)
	}
	collection, err := client.Collection(ctx, 13)
	if err != nil || collection.Name != "Invented Collection" || len(collection.Parts) != 1 || collection.Parts[0].Year != 2031 {
		t.Errorf("collection = %+v, %v", collection, err)
	}
	for _, search := range []func() ([]metadata.Named, error){
		func() ([]metadata.Named, error) { return client.SearchKeywords(ctx, "invented") },
		func() ([]metadata.Named, error) { return client.SearchCompanies(ctx, "invented") },
	} {
		if named, err := search(); err != nil || len(named) != 1 || named[0] != (metadata.Named{ID: 14, Name: "invented"}) {
			t.Errorf("lookup = %+v, %v", named, err)
		}
	}
	if network, err := client.Network(ctx, 49); err != nil || network.Name != "Invented Network" {
		t.Errorf("network = %+v, %v", network, err)
	}
	if _, err := client.SearchKeywords(ctx, " "); err == nil {
		t.Error("empty keyword query was accepted")
	}
}
