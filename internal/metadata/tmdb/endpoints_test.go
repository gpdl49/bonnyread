package tmdb

import (
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/metadata"
)

func TestSearchAndFind(t *testing.T) {
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		switch r.URL.Path {
		case "/3/search/movie":
			if query.Get("query") != "Fog & Lanterns" || query.Get("year") != "2040" {
				t.Error("expected encoded title and year filters")
			}
			switch query.Get("page") {
			case "1":
				_, _ = fmt.Fprint(w, `{"page":1,"total_pages":2,"results":[{"id":42,"title":"Fog & Lanterns"}]}`)
			case "2":
				_, _ = fmt.Fprint(w, `{"page":2,"total_pages":2,"results":[{"id":43,"title":"Fog & Lanterns II"}]}`)
			default:
				t.Error("unexpected movie search page")
			}
		case "/3/find/tt9000042":
			if query.Get("external_source") != "imdb_id" {
				t.Error("expected IMDb source")
			}
			_, _ = fmt.Fprint(w, `{"movie_results":[{"id":42,"title":"Fog & Lanterns"}]}`)
		case "/3/find/9000042":
			if query.Get("external_source") != "tvdb_id" {
				t.Error("expected TVDB source")
			}
			_, _ = fmt.Fprint(w, `{"tv_results":[{"id":43,"name":"The Lantern Keeper"}]}`)
		default:
			t.Error("unexpected search path")
			w.WriteHeader(http.StatusNotFound)
		}
	})
	for _, test := range []struct {
		query metadata.Query
		first metadata.Ref
		count int
	}{
		{query: metadata.Query{Title: "Fog & Lanterns", Year: 2040}, first: ref(metadata.Movie, 42), count: 2},
		{query: metadata.Query{RemoteID: "tt9000042"}, first: ref(metadata.Movie, 42), count: 1},
		{query: metadata.Query{RemoteID: "9000042"}, first: ref(metadata.Series, 43), count: 1},
	} {
		candidates, err := client.Search(t.Context(), test.query)
		if err != nil || len(candidates) != test.count || candidates[0].Ref != test.first || candidates[0].Name == "" {
			t.Fatalf("unexpected candidates: %v, %v", candidates, err)
		}
	}
	if _, err := client.Find(t.Context(), IMDb, "../42"); err == nil {
		t.Fatal("expected invalid external ID to be rejected")
	}
}

func TestSearchTV(t *testing.T) {
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path != "/3/search/tv" || len(q) != 2 || q.Get("query") != "Lanterns & Tides" || q.Get("page") != "2" {
			t.Errorf("unexpected TV search request: %s", r.URL)
		}
		_, _ = fmt.Fprint(w, `{"page":2,"total_pages":3,"total_results":43,"results":[
			{"id":43,"name":"Lanterns & Tides","first_air_date":"2040-05-01"},
			{"id":44,"name":"Lanterns & Tides: Unaired","first_air_date":""},
			{"id":45,"name":"Lanterns & Tides: Undated"}]}`)
	})
	page, err := client.SearchTV(t.Context(), "  Lanterns & Tides ", 2)
	if err != nil {
		t.Fatal(err)
	}
	if page.Number != 2 || page.TotalPages != 3 || page.TotalResults != 43 || len(page.Results) != 3 {
		t.Fatalf("unexpected TV search page: %+v", page)
	}
	if want := (TVSummary{ID: 43, Name: "Lanterns & Tides", FirstAirDate: "2040-05-01"}); page.Results[0] != want {
		t.Fatalf("first result = %+v, want %+v", page.Results[0], want)
	}
	for i, want := range []int{2040, 0, 0} {
		if got := page.Results[i].Year(); got != want {
			t.Errorf("result %d Year() = %d, want %d", i, got, want)
		}
	}
	if got := (TVSummary{FirstAirDate: "2040"}).Year(); got != 0 {
		t.Errorf("invalid date Year() = %d, want 0", got)
	}
}

func TestSearchTVRejectsInvalidInput(t *testing.T) {
	client := testClient(t, func(http.ResponseWriter, *http.Request) {
		t.Error("invalid TV search must not send a request")
	})
	for _, test := range []struct {
		title string
		page  int
	}{
		{title: "", page: 1},
		{title: " \t", page: 1},
		{title: "Lanterns & Tides", page: 0},
		{title: "Lanterns & Tides", page: maxPage + 1},
	} {
		if _, err := client.SearchTV(t.Context(), test.title, test.page); err == nil {
			t.Errorf("SearchTV(%q, %d) succeeded, want error", test.title, test.page)
		}
	}
}

func TestSearchTVRejectsInvalidResponse(t *testing.T) {
	for _, body := range []string{
		`{"page":2,"total_pages":3,"results":[{"id":43}]}`,
		`{"page":1,"total_pages":-1,"results":[{"id":43}]}`,
	} {
		client := testClient(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = fmt.Fprint(w, body) })
		page, err := client.SearchTV(t.Context(), "Lanterns & Tides", 1)
		if err == nil || len(page.Results) != 0 {
			t.Errorf("SearchTV with response %s: want error without partial results", body)
		}
	}
}

func TestFetchMovieAndRevalidate(t *testing.T) {
	const lastModified = "Wed, 02 May 2040 00:00:00 GMT"
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path != "/3/movie/42" || q.Get("language") != "fr-CA" || q.Get("include_image_language") != "fr,null" ||
			q.Get("append_to_response") != "external_ids,release_dates,alternative_titles,translations,images" {
			t.Error("unexpected movie detail request")
		}
		if r.Header.Get("If-None-Match") == `"edition-5"` && r.Header.Get("If-Modified-Since") == lastModified {
			w.Header().Set("ETag", `"edition-6"`)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"edition-5"`)
		w.Header().Set("Last-Modified", lastModified)
		_, _ = fmt.Fprint(w, `{"id":42,"title":"Brume et lanternes","original_title":"Fog & Lanterns","original_language":"en",
			"release_date":"2040-05-01","runtime":123,"status":"Released","overview":"An invented story.",
			"genres":[{"id":9,"name":"Fiction"}],"belongs_to_collection":{"id":99,"name":"The Lantern Tales"},
			"poster_path":"/poster.jpg","backdrop_path":"/backdrop.jpg","vote_average":7.5,"vote_count":101,
			"external_ids":{"imdb_id":"tt9000042"},"release_dates":{"results":[{"iso_3166_1":"CA",
			"release_dates":[{"certification":"PG","release_date":"2040-05-02T00:00:00.000Z","type":3}]}]},
			"alternative_titles":{"titles":[{"iso_3166_1":"CA","title":"Le gardien"}]},
			"translations":{"translations":[{"iso_639_1":"fr","iso_3166_1":"FR","data":{"title":"Le lampiste"}}]},
			"images":{"posters":[{"file_path":"/poster.jpg","iso_639_1":"fr","width":400,"height":600}],
			"backdrops":[{"file_path":"/backdrop.jpg","iso_639_1":null}],
			"logos":[{"file_path":"/logo.png","iso_639_1":null}]}}`)
	})
	target := ref(metadata.Movie, 42)
	opts := metadata.FetchOpts{Language: "fr-CA"}
	doc, err := client.Fetch(t.Context(), target, opts)
	if err != nil {
		t.Fatal(err)
	}
	result, ok := doc.(metadata.FetchResult)
	if !ok || result.NotModified || result.ETag != `"edition-5"` || result.LastModified != lastModified {
		t.Fatal("expected initial movie with validators")
	}
	movie, ok := result.Record.(*Movie)
	if !ok || movie.ID != 42 || movie.Title == "" || movie.OriginalTitle == "" || movie.OriginalLanguage != "en" ||
		movie.Year() != 2040 || movie.Runtime != 123 || movie.Status != "Released" || movie.Overview == "" ||
		len(movie.Genres) != 1 || movie.Collection == nil || movie.Collection.ID != 99 ||
		movie.PosterPath == "" || movie.BackdropPath == "" || movie.VoteAverage != 7.5 || movie.VoteCount != 101 ||
		movie.ExternalIDs.IMDbID != "tt9000042" {
		t.Fatal("expected movie details")
	}
	if len(movie.ReleaseDates.Results) != 1 || movie.ReleaseDates.Results[0].Country != "CA" ||
		len(movie.ReleaseDates.Results[0].ReleaseDates) != 1 || movie.ReleaseDates.Results[0].ReleaseDates[0].Certification != "PG" ||
		len(movie.AlternativeTitles.Titles) != 1 || len(movie.Translations.Translations) != 1 ||
		len(movie.Images.Posters) != 1 || len(movie.Images.Backdrops) != 1 ||
		len(movie.Images.Logos) != 1 || movie.Images.Logos[0].FilePath != "/logo.png" {
		t.Fatal("expected appended release dates, titles, translations and images")
	}

	opts.Validators = result.Validators
	doc, err = client.Fetch(t.Context(), target, opts)
	if err != nil {
		t.Fatal(err)
	}
	result, ok = doc.(metadata.FetchResult)
	if !ok || !result.NotModified || result.Record != nil || result.ETag != `"edition-6"` || result.LastModified != lastModified {
		t.Fatal("expected a 304 result with updated and retained validators")
	}
}

func TestTVEnrichment(t *testing.T) {
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path != "/3/tv/43" || q.Get("append_to_response") != "images,content_ratings,external_ids" ||
			q.Get("language") != "en-US" || q.Get("include_image_language") != "en,null" {
			t.Error("expected TV enrichment and default language")
		}
		_, _ = fmt.Fprint(w, `{"id":43,"name":"The Lantern Keeper","number_of_seasons":1,
			"seasons":[{"id":430,"season_number":1,"episode_count":6}],
			"poster_path":"/series.jpg","backdrop_path":"/primary-backdrop.jpg","vote_average":8.5,"vote_count":100,
			"images":{"posters":[{"file_path":"/series.jpg","iso_639_1":"en","width":400,"height":600,
				"vote_average":7.25,"vote_count":4},{"file_path":"/series.jpg"}],
				"backdrops":[{"file_path":"/lantern-backdrop.jpg","iso_639_1":null,"width":1920,"height":1080}],
				"logos":[{"file_path":"/lantern-logo.png","iso_639_1":"en"},{"file_path":""}]},
			"external_ids":{"imdb_id":"tt9000043","tvdb_id":9000042,"wikidata_id":"Q9000043"},
			"content_ratings":{"results":[{"iso_3166_1":"CA","rating":"PG"},
				{"iso_3166_1":"US","rating":"TV-14"},{"iso_3166_1":"GB","rating":""}]}}`)
	})
	doc, err := client.Fetch(t.Context(), ref(metadata.Series, 43), metadata.FetchOpts{})
	if err != nil {
		t.Fatal(err)
	}
	result, ok := doc.(metadata.FetchResult)
	if !ok {
		t.Fatal("expected a TMDb fetch result")
	}
	tv, ok := result.Record.(*TV)
	if !ok || tv.ID != 43 || tv.ExternalIDs.TVDBID != 9000042 || tv.ExternalIDs.WikidataID != "Q9000043" {
		t.Fatal("expected a TV record with its decoded external IDs")
	}
	want := TVEnrichment{
		Posters: []Image{{FilePath: "/series.jpg", Language: "en", Width: 400, Height: 600,
			Rating: Rating{VoteAverage: 7.25, VoteCount: 4}}},
		Fanart: []Image{
			{FilePath: "/lantern-backdrop.jpg", Width: 1920, Height: 1080},
			{FilePath: "/primary-backdrop.jpg"},
		},
		Logos:  []Image{{FilePath: "/lantern-logo.png", Language: "en"}},
		Rating: &Rating{VoteAverage: 8.5, VoteCount: 100},
		Certifications: []ContentRating{
			{Country: "CA", Rating: "PG"},
			{Country: "US", Rating: "TV-14"},
		},
		ExternalIDs: TVExternalIDs{IMDbID: "tt9000043", TVDBID: 9000042},
	}
	got := tv.Enrichment()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Enrichment() = %#v, want %#v", got, want)
	}
	got.Posters[0].FilePath = "/other.jpg"
	got.Rating.VoteCount = 0
	got.Certifications[0].Rating = ""
	if got := tv.Enrichment(); !reflect.DeepEqual(got, want) {
		t.Fatalf("Enrichment() after modifying its previous result = %#v, want %#v", got, want)
	}
}

func TestTVEnrichmentWithSparseResponses(t *testing.T) {
	for _, test := range []struct {
		name string
		body string
		want TVEnrichment
	}{
		{
			name: "null and empty fields",
			body: `{"id":43,"poster_path":null,"backdrop_path":null,"vote_average":0,"vote_count":0,
				"images":{"posters":[],"backdrops":[],"logos":[]},
				"external_ids":{"imdb_id":null,"tvdb_id":null},"content_ratings":{"results":[]}}`,
		},
		{
			name: "details without appended data",
			body: `{"id":43,"poster_path":"/only-poster.jpg"}`,
			want: TVEnrichment{Posters: []Image{{FilePath: "/only-poster.jpg"}}},
		},
		{
			name: "one external ID and a certification",
			body: `{"id":43,"external_ids":{"imdb_id":null,"tvdb_id":9000042},
				"content_ratings":{"results":[{"iso_3166_1":" ca ","rating":" PG "}, {"rating":"PG"}]}}`,
			want: TVEnrichment{
				ExternalIDs:    TVExternalIDs{TVDBID: 9000042},
				Certifications: []ContentRating{{Country: "CA", Rating: "PG"}},
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
				_, _ = fmt.Fprint(w, test.body)
			})
			doc, err := client.Fetch(t.Context(), ref(metadata.Series, 43), metadata.FetchOpts{})
			if err != nil {
				t.Fatal(err)
			}
			got := doc.(metadata.FetchResult).Record.(*TV).Enrichment()
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("Enrichment() = %#v, want %#v", got, test.want)
			}
		})
	}
}

func TestChangesWindowsAndPagination(t *testing.T) {
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		page, err := strconv.Atoi(q.Get("page"))
		if err != nil || page < 1 || page > 2 {
			t.Error("unexpected changes page")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch r.URL.Path {
		case "/3/movie/changes":
			if q.Get("start_date") != "2040-05-01" || q.Get("end_date") != "2040-05-15" {
				t.Error("expected a UTC date window on every page")
			}
		case "/3/tv/changes":
			if q.Has("start_date") || q.Has("end_date") {
				t.Error("expected no dates for TMDb's default window")
			}
		default:
			t.Error("unexpected changes path")
		}
		_, _ = fmt.Fprintf(w, `{"page":%d,"total_pages":2,"results":[{"id":%d,"adult":null}]}`, page, 40+page)
	})
	client.now = func() time.Time { return time.Date(2040, 5, 15, 12, 0, 0, 0, time.UTC) }
	start := time.Date(2040, 5, 2, 1, 0, 0, 0, time.FixedZone("fixture", 2*3600))
	for _, test := range []struct {
		kind  metadata.EntityKind
		since time.Time
	}{
		{kind: metadata.Movie, since: start},
		{kind: metadata.Series},
	} {
		batch, err := client.Changes(t.Context(), test.kind, test.since)
		if err != nil || len(batch.Changes) != 2 || batch.Changes[0].Ref != ref(test.kind, 41) ||
			batch.Changes[1].Ref != ref(test.kind, 42) || !batch.Changes[0].ChangedAt.IsZero() {
			t.Fatalf("unexpected changes: %v, %v", batch, err)
		}
	}
	if _, err := client.Changes(t.Context(), metadata.Movie, start.AddDate(0, 0, -1)); !errors.Is(err, ErrChangeWindow) {
		t.Fatalf("expected ErrChangeWindow, got %v", err)
	}
	if _, err := client.ChangesBetween(t.Context(), metadata.Movie, client.now(), start); !errors.Is(err, ErrChangeWindow) {
		t.Fatalf("expected ErrChangeWindow for reversed dates, got %v", err)
	}
}

func TestChangesRejectInvalidPagination(t *testing.T) {
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `{"page":2,"total_pages":3,"results":[{"id":42}]}`)
	})
	batch, err := client.Changes(t.Context(), metadata.Movie, time.Time{})
	if err == nil || len(batch.Changes) != 0 {
		t.Fatal("expected pagination error without partial results")
	}
}
