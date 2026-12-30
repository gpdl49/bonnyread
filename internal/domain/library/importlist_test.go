package library

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func TestExternalRef(t *testing.T) {
	ref, err := ParseExternalRef("tmdb:movie:603")
	if err != nil || ref != (ExternalRef{"tmdb", "movie", "603"}) || ref.String() != "tmdb:movie:603" {
		t.Fatalf("parse = %+v %v", ref, err)
	}
	if err := ValidateExternalRef(ref); err != nil {
		t.Error(err)
	}
	for _, raw := range []string{"", "tmdb", "tmdb:movie", "tmdb::1", ":movie:1"} {
		if _, err := ParseExternalRef(raw); err == nil {
			t.Errorf("%q parsed", raw)
		}
	}
	for _, bad := range []ExternalRef{{"nope", "movie", "1"}, {"tmdb", "album", "1"}, {"tmdb", "movie", " "}} {
		if ValidateExternalRef(bad) == nil {
			t.Errorf("%+v valid", bad)
		}
	}
}

func TestListProviderRegistry(t *testing.T) {
	if _, err := ListProviderFor("custom_json"); err != nil {
		t.Fatal(err)
	}
	if _, err := ListProviderFor("trakt"); !errors.Is(err, ErrProviderUnavailable) {
		t.Errorf("trakt = %v", err)
	}
	if _, err := ListProviderFor("made_up"); err == nil || errors.Is(err, ErrProviderUnavailable) {
		t.Errorf("unknown = %v", err)
	}
	names := ListProviderNames()
	if len(names) < 10 || names[0] > names[1] {
		t.Errorf("names = %v", names)
	}
	if !ListProviderAvailable("custom_json") || ListProviderAvailable("plex_watchlist") {
		t.Error("availability")
	}
}

func TestCustomJSONValidate(t *testing.T) {
	p, _ := ListProviderFor("custom_json")
	for _, settings := range []map[string]any{
		nil, {"url": ""}, {"url": "ftp://x/y"}, {"url": "https://user:pw@example.invalid/l"}, {"url": "https://example.invalid", "x": 1},
	} {
		if p.Validate(settings) == nil {
			t.Errorf("%v accepted", settings)
		}
	}
	if err := p.Validate(map[string]any{"url": "https://example.invalid/list.json"}); err != nil {
		t.Error(err)
	}
}

func TestParseCustomJSON(t *testing.T) {
	body := `[{"tmdbId":603,"imdbId":"tt0133093","title":" The Matrix ","year":1999},{"tmdbId":"603"},{"imdbId":"tt1"},
		{"tvdbId":81189},{"title":"no id"},{"tmdbId":-1},{"tmdbId":null,"imdbId":null}]`
	movies, err := ParseCustomJSON(strings.NewReader(body), "movie")
	if err != nil {
		t.Fatal(err)
	}
	want := []ListEntry{{Ref: ExternalRef{"tmdb", "movie", "603"}, Title: "The Matrix", Year: 1999}, {Ref: ExternalRef{"imdb", "title", "tt1"}}}
	if len(movies) != len(want) || movies[0] != want[0] || movies[1] != want[1] {
		t.Errorf("movies = %+v", movies)
	}
	shows, err := ParseCustomJSON(strings.NewReader(body), "tv")
	if err != nil {
		t.Fatal(err)
	}
	if len(shows) != 3 || shows[0].Ref != (ExternalRef{"imdb", "title", "tt0133093"}) || shows[2].Ref != (ExternalRef{"tvdb", "series", "81189"}) {
		t.Errorf("shows = %+v", shows)
	}
	if _, err := ParseCustomJSON(strings.NewReader(`{"not":"array"}`), "movie"); err == nil {
		t.Error("object accepted")
	}
	if _, err := ParseCustomJSON(strings.NewReader(`[{"tmdbId":true}]`), "movie"); err == nil {
		t.Error("boolean id accepted")
	}
}

type fakeDoer struct {
	status int
	body   string
	url    string
}

func (f *fakeDoer) Do(r *http.Request) (*http.Response, error) {
	f.url = r.URL.String()
	return &http.Response{StatusCode: f.status, Body: io.NopCloser(strings.NewReader(f.body))}, nil
}

func TestCustomJSONFetch(t *testing.T) {
	p, _ := ListProviderFor("custom_json")
	doer := &fakeDoer{status: 200, body: `[{"tmdbId":1}]`}
	entries, err := p.Fetch(context.Background(), doer, "movie", map[string]any{"url": "https://example.invalid/l.json"})
	if err != nil || len(entries) != 1 || doer.url != "https://example.invalid/l.json" {
		t.Fatalf("fetch = %+v %v %s", entries, err, doer.url)
	}
	doer.status = 500
	if _, err := p.Fetch(context.Background(), doer, "movie", map[string]any{"url": "https://example.invalid/l.json"}); err == nil {
		t.Error("HTTP 500 accepted")
	}
}

func TestRetractionFor(t *testing.T) {
	const a, b = int64(1), int64(2)
	listA := IntentState{Origin: model.OriginImportList, Status: model.StatusWithdrawn, ImportListID: a}
	listB := IntentState{Origin: model.OriginImportList, Status: model.StatusWithdrawn, ImportListID: b}
	for name, tc := range map[string]struct {
		intents  []IntentState
		policies map[int64]Retraction
		want     Retraction
	}{
		"nothing withdrawn": {[]IntentState{listA}, nil, RetractionNone},
		"sole list deletes": {[]IntentState{listA}, map[int64]Retraction{a: RetractionRemoveDeleteFiles}, RetractionRemoveDeleteFiles},
		"active intent":     {[]IntentState{listA, {Origin: model.OriginFollow, Status: model.StatusApproved}}, map[int64]Retraction{a: RetractionUnmonitor}, RetractionNone},
		"pending list":      {[]IntentState{listA, {Origin: model.OriginImportList, Status: model.StatusPending, ImportListID: b}}, map[int64]Retraction{a: RetractionLog}, RetractionNone},
		"manual withdrawn":  {[]IntentState{listA, {Origin: model.OriginManual, Status: model.StatusWithdrawn}}, map[int64]Retraction{a: RetractionUnmonitor}, RetractionNone},
		"least destructive": {[]IntentState{listA, listB}, map[int64]Retraction{a: RetractionRemoveDeleteFiles, b: RetractionUnmonitor}, RetractionUnmonitor},
		"other origin caps": {[]IntentState{listA, {Origin: model.OriginDiskImport, Status: model.StatusWithdrawn}}, map[int64]Retraction{a: RetractionRemoveDeleteFiles}, RetractionUnmonitor},
		"earlier list caps": {[]IntentState{listA, listB}, map[int64]Retraction{a: RetractionRemoveKeepFiles}, RetractionUnmonitor},
		"declined counts":   {[]IntentState{listA, {Origin: model.OriginImportList, Status: model.StatusDeclined, ImportListID: a}}, map[int64]Retraction{a: RetractionRemoveKeepFiles}, RetractionRemoveKeepFiles},
		"unknown policy":    {[]IntentState{listA}, map[int64]Retraction{a: "explode"}, RetractionNone},
	} {
		if got := RetractionFor(tc.intents, tc.policies); got != tc.want {
			t.Errorf("%s = %s, want %s", name, got, tc.want)
		}
	}
	if !AppliesToBoth.BlocksAuto() || !AppliesToBoth.BlocksRequests() || AppliesToAutoAdds.BlocksRequests() || AppliesToUserRequests.BlocksAuto() {
		t.Error("applies_to")
	}
}
