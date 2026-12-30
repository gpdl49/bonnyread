package catalog

import (
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tvassemble"

	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"

	"github.com/gpdl49/bonnyread/internal/domain/metadata"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tvdb"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

// All fixtures are invented records shaped like the TVDB v4 documentation.
const seriesFixture = `{"data":{"id":101,"name":"The Lantern Cartographers","year":"2024","firstAired":"2024-07-15",
"airsTime":"23:30","originalCountry":"usa","originalLanguage":"eng","defaultSeasonType":1,
"seasons":[
 {"id":211,"number":1,"name":"Harbour","type":{"id":1,"type":"official"}},
 {"id":210,"number":0,"name":"Specials","type":{"id":1,"type":"official"}},
 {"id":212,"number":2,"type":{"id":1,"type":"official"}},
 {"id":231,"number":1,"type":{"id":3,"type":"absolute"}}],
"aliases":[{"language":"eng","name":"Lantern Maps"}],
"translations":{"nameTranslations":[{"language":"fra","name":"Cartes de lanternes"},{"language":"eng","name":"Lantern Maps","isAlias":true}],
"overviewTranslations":[{"language":"eng","overview":"Invented mapmakers chart a coast."}],"alias":["Lantern Maps","LC"]}}}`

const defaultPage0 = `{"data":{"series":{"id":101},"episodes":[
{"id":504,"seriesId":101,"name":"New Shore","seasonNumber":2,"number":1,"aired":null},
{"id":502,"seriesId":101,"name":"Low Tide","seasonNumber":1,"number":2,"aired":"2024-11-04","absoluteNumber":99,"runtime":42},
{"id":501,"seriesId":101,"name":"First Light","seasonNumber":1,"number":1,"aired":"2024-07-15","airsAfterSeason":0,"nameTranslations":["eng","fra"]}]},
"links":{"next":"?page=1"}}`

const defaultPage1 = `{"data":{"series":{"id":101},"episodes":[
{"id":511,"seriesId":101,"name":"Recap","seasonNumber":0,"number":1,"aired":"","airsBeforeSeason":1,"airsBeforeEpisode":2},
{"id":512,"seriesId":101,"name":"Epilogue","seasonNumber":0,"number":2,"airsAfterSeason":1},
{"id":513,"seriesId":101,"name":"Interview","seasonNumber":0,"number":3}]}}`

const absolutePage = `{"data":{"series":{"id":101},"episodes":[
{"id":501,"seasonNumber":1,"number":1},{"id":502,"seasonNumber":1,"number":2},
{"id":512,"seasonNumber":1,"number":3},{"id":504,"seasonNumber":1,"number":4},
{"id":511,"seasonNumber":0,"number":1}]}}`

func fixtures() map[string]string {
	return map[string]string{
		"/v4/series/101/extended":                 seriesFixture,
		"/v4/series/101/episodes/default?page=0":  defaultPage0,
		"/v4/series/101/episodes/default?page=1":  defaultPage1,
		"/v4/series/101/episodes/absolute?page=0": absolutePage,
	}
}

// assemble runs the real TVDB client against a local server. Paths without a
// fixture return 404; a numeric fixture is returned as that HTTP status.
func assemble(t *testing.T, replies map[string]string) (tvassemble.Snapshot, error) {
	t.Helper()
	return assembleSeries(t, replies, 101)
}

// assembleSeries is assemble for any TVDB series ID.
func assembleSeries(t *testing.T, replies map[string]string, seriesID int64) (tvassemble.Snapshot, error) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v4/login" {
			io.WriteString(w, `{"data":{"token":"invented-token"}}`)
			return
		}
		key := r.URL.Path
		if page := r.URL.Query().Get("page"); page != "" {
			key += "?page=" + page
		}
		body, ok := replies[key]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if status, err := strconv.Atoi(body); err == nil {
			w.WriteHeader(status)
			return
		}
		io.WriteString(w, body)
	}))
	t.Cleanup(server.Close)
	client, err := tvdb.New(tvdb.Config{
		Origin: server.URL,
		Credentials: func(context.Context) (tvdb.Credentials, error) {
			return tvdb.Credentials{APIKey: "invented-key"}, nil
		},
		Tokens: &tvdb.MemoryTokenStore{},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.CloseIdleConnections)
	structure, err := tvassemble.NewTVDB(client)
	if err != nil {
		t.Fatal(err)
	}
	assembler, err := tvassemble.New(structure)
	if err != nil {
		t.Fatal(err)
	}
	return assembler.Assemble(t.Context(), ref(metadata.Series, seriesID))
}

func ptr[T any](value T) *T { return &value }

func TestAssembleTVDB(t *testing.T) {
	got, err := assemble(t, fixtures())
	if err != nil {
		t.Fatal(err)
	}
	want := tvassemble.Snapshot{
		Series: tvassemble.Series{
			Ref: metadata.Ref{Source: "tvdb", Kind: metadata.Series, ID: "101"}, Name: "The Lantern Cartographers",
			Year: ptr(2024), FirstAired: ptr("2024-07-15"), OriginalCountry: "usa", OriginalLanguage: "eng",
			Aliases:   []tvassemble.Text{{Language: "eng", Value: "Lantern Maps"}, {Language: "", Value: "LC"}},
			Names:     []tvassemble.Text{{Language: "fra", Value: "Cartes de lanternes"}},
			Overviews: []tvassemble.Text{{Language: "eng", Value: "Invented mapmakers chart a coast."}},
			Airing:    &metadatarepo.TVDBAiring{OriginalCountry: "usa", AirsTime: "23:30"},
		},
		Seasons: []tvassemble.Season{
			{Ref: ref(metadata.Season, 210), Number: 0, Name: "Specials", Episodes: []tvassemble.Episode{
				{Ref: ref(metadata.Episode, 511), Name: "Recap", EpisodeNumber: 1, Placement: &tvassemble.Placement{BeforeSeason: ptr(1), BeforeEpisode: ptr(2)}},
				{Ref: ref(metadata.Episode, 512), Name: "Epilogue", EpisodeNumber: 2, AbsoluteNumber: ptr(3), Placement: &tvassemble.Placement{AfterSeason: ptr(1)}},
				{Ref: ref(metadata.Episode, 513), Name: "Interview", EpisodeNumber: 3},
			}},
			{Ref: ref(metadata.Season, 211), Number: 1, Name: "Harbour", Episodes: []tvassemble.Episode{
				{Ref: ref(metadata.Episode, 501), Name: "First Light", SeasonNumber: 1, EpisodeNumber: 1, AbsoluteNumber: ptr(1), AirDate: ptr("2024-07-15"), TranslationLanguages: []string{"eng", "fra"}},
				{Ref: ref(metadata.Episode, 502), Name: "Low Tide", SeasonNumber: 1, EpisodeNumber: 2, AbsoluteNumber: ptr(2), AirDate: ptr("2024-11-04"), RuntimeMin: ptr(42)},
			}},
			{Ref: ref(metadata.Season, 212), Number: 2, Episodes: []tvassemble.Episode{
				{Ref: ref(metadata.Episode, 504), Name: "New Shore", SeasonNumber: 2, EpisodeNumber: 1, AbsoluteNumber: ptr(4)},
			}},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("snapshot:\n got %+v\nwant %+v", got, want)
	}
}

func TestAssembleWithoutAbsoluteOrder(t *testing.T) {
	replies := fixtures()
	replies["/v4/series/101/extended"] = strings.Replace(seriesFixture, `"type":"absolute"`, `"type":"dvd"`, 1)
	delete(replies, "/v4/series/101/episodes/absolute?page=0")
	snapshot, err := assemble(t, replies)
	if err != nil {
		t.Fatal(err)
	}
	for _, season := range snapshot.Seasons {
		for _, episode := range season.Episodes {
			if episode.AbsoluteNumber != nil {
				t.Errorf("episode %s has absolute number %d without an absolute order", episode.Ref.ID, *episode.AbsoluteNumber)
			}
		}
	}
}

// The store owns the conversion to a release instant. This checks that the
// snapshot feeds it correctly and that the local date survives separately.
func TestSnapshotReleaseInstants(t *testing.T) {
	snapshot, err := assemble(t, fixtures())
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	db, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	id := func(ref metadata.Ref) int64 {
		value, err := strconv.ParseInt(ref.ID, 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	series, err := db.CreateTVSeries(ctx, store.TVSeriesInput{TVDBID: id(snapshot.Series.Ref), Title: snapshot.Series.Name, OriginalLanguage: snapshot.Series.OriginalLanguage})
	if err != nil {
		t.Fatal(err)
	}
	wantInstant := map[string]string{"501": "2024-07-16T03:30:00Z", "502": "2024-11-05T04:30:00Z"}
	for _, season := range snapshot.Seasons {
		row, err := db.CreateTVSeason(ctx, store.TVSeasonInput{SeriesID: series.ID, TVDBID: id(season.Ref), Number: season.Number, Title: cmp.Or(season.Name, "Season "+strconv.Itoa(season.Number))})
		if err != nil {
			t.Fatal(err)
		}
		for _, episode := range season.Episodes {
			input := store.TVEpisodeInput{
				SeasonID: row.ID, TVDBID: id(episode.Ref), Title: episode.Name, EpisodeNumber: episode.EpisodeNumber,
				AbsoluteNumber: episode.AbsoluteNumber, AirDate: episode.AirDate, TVDBAiring: snapshot.Series.Airing,
			}
			if place := episode.Placement; place != nil {
				input.AiredBeforeSeason, input.AiredBeforeEpisode, input.AiredAfterSeason = place.BeforeSeason, place.BeforeEpisode, place.AfterSeason
			}
			if _, err := db.CreateTVEpisode(ctx, input); err != nil {
				t.Fatal(err)
			}
			saved, err := db.TVEpisodeByTVDBID(ctx, input.TVDBID)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(saved.AirDate, episode.AirDate) {
				t.Errorf("episode %s: local air date changed", episode.Ref.ID)
			}
			var instant string
			if at := saved.Edges.Item.ReleaseAt; at != nil {
				instant = at.UTC().Format(time.RFC3339)
			}
			if instant != wantInstant[episode.Ref.ID] {
				t.Errorf("episode %s: release = %q, want %q", episode.Ref.ID, instant, wantInstant[episode.Ref.ID])
			}
		}
	}
}

func TestAssembleRejectsInconsistentStructure(t *testing.T) {
	for _, test := range []struct{ name, key, old, new string }{
		{"unlisted season", "/v4/series/101/episodes/default?page=0", `"seasonNumber":2`, `"seasonNumber":7`},
		{"repeated episode ID", "/v4/series/101/episodes/default?page=1", `"id":511`, `"id":501`},
		{"repeated episode number", "/v4/series/101/episodes/default?page=1", `"number":3`, `"number":2`},
		{"another series", "/v4/series/101/episodes/default?page=1", `"seriesId":101`, `"seriesId":102`},
		{"invalid date", "/v4/series/101/episodes/default?page=0", "2024-11-04", "2024-02-30"},
		{"repeated season", "/v4/series/101/extended", `"id":212,"number":2`, `"id":212,"number":1`},
	} {
		t.Run(test.name, func(t *testing.T) {
			replies := fixtures()
			changed := strings.Replace(replies[test.key], test.old, test.new, 1)
			if changed == replies[test.key] {
				t.Fatal("fixture was not changed")
			}
			replies[test.key] = changed
			if got, err := assemble(t, replies); err == nil || !reflect.DeepEqual(got, tvassemble.Snapshot{}) {
				t.Fatalf("got %+v, %v, want an error and no snapshot", got, err)
			}
		})
	}
}

func TestAssembleErrors(t *testing.T) {
	if _, err := assemble(t, nil); !errors.Is(err, metadata.ErrNotFound) {
		t.Errorf("missing series: %v", err)
	}
	for _, order := range []string{"default", "absolute"} {
		key := fmt.Sprintf("/v4/series/101/episodes/%s?page=0", order)
		replies := fixtures()
		delete(replies, key)
		if _, err := assemble(t, replies); err == nil || errors.Is(err, metadata.ErrNotFound) {
			t.Errorf("missing %s order must fail without reporting a missing series: %v", order, err)
		}
		replies[key] = "429"
		var throttled *metadata.ThrottledError
		if _, err := assemble(t, replies); !errors.As(err, &throttled) {
			t.Errorf("throttled %s order: %v", order, err)
		}
	}
}

type fakeAuthority struct{ snapshot tvassemble.Snapshot }

func (f fakeAuthority) Structure(context.Context, metadata.Ref) (tvassemble.Snapshot, error) {
	return f.snapshot, nil
}

func TestAssemblerUsesAnyAuthority(t *testing.T) {
	ref := metadata.Ref{Source: "other", Kind: metadata.Series, ID: "abc"}
	assembler, err := tvassemble.New(fakeAuthority{tvassemble.Snapshot{Series: tvassemble.Series{Ref: ref}}})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := assembler.Assemble(t.Context(), ref); err != nil || got.Series.Ref != ref {
		t.Fatalf("got %+v, %v", got, err)
	}
	for _, invalid := range []metadata.Ref{{}, {Source: "other", Kind: metadata.Episode, ID: "abc"}, {Source: "other", Kind: metadata.Series, ID: "xyz"}} {
		if _, err := assembler.Assemble(t.Context(), invalid); err == nil {
			t.Errorf("%+v was accepted", invalid)
		}
	}
	if _, err := tvassemble.New(nil); err == nil {
		t.Error("nil authority was accepted")
	}
}
