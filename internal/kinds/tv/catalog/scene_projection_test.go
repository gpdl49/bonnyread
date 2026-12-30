package catalog

import (
	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"

	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/metadata/xem"
)

type sceneSource func(context.Context, int64) (xem.Mappings, error)

func (s sceneSource) EpisodeMappings(ctx context.Context, id int64) (xem.Mappings, error) {
	return s(ctx, id)
}

func TestApplyXEMMappings(t *testing.T) {
	ctx := t.Context()
	db := openTVTestStore(t)
	mustIngest(t, db, ingestFixture(), true)
	before := mustEpisode(t, db, 921)
	if err := db.Catalog.EpisodeInfo.UpdateOneID(before.ID).SetSceneSeason(8).SetSceneEpisode(4).SetUnverifiedScene(true).Exec(ctx); err != nil {
		t.Fatal(err)
	}

	unlisted := mustEpisode(t, db, 940)
	if err := db.Catalog.EpisodeInfo.UpdateOneID(unlisted.ID).SetSceneAbsolute(12).SetUnverifiedScene(true).Exec(ctx); err != nil {
		t.Fatal(err)
	}

	// Invented response includes split links, a repeated link, and an absolute-only special.
	const body = `{"result":"success","data":[
		{"tvdb":{"season":1,"episode":1},"scene":{"season":3,"episode":1}},
		{"tvdb":{"season":1,"episode":1},"scene":{"season":3,"episode":2}},
		{"tvdb":{"season":1,"episode":2},"scene":{"season":5,"episode":7,"absolute":77}},
		{"tvdb":{"season":1,"episode":2},"scene":{"season":5,"episode":7,"absolute":77}},
		{"tvdb":{"season":0,"episode":2},"scene":{"season":0,"episode":0,"absolute":10}}]}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/map/all" || r.URL.Query().Get("id") != "900" || r.URL.Query().Get("origin") != "tvdb" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, body)
	}))
	t.Cleanup(server.Close)
	client, err := xem.New(xem.Config{Origin: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()
	ambiguous, err := metadatarepo.New(db).ApplyXEMMappings(ctx, 900, client)
	if err != nil || len(ambiguous) != 2 || ambiguous[0].Scene.Episode != 1 || ambiguous[1].Scene.Episode != 2 {
		t.Fatalf("ambiguous links = %+v (%v)", ambiguous, err)
	}
	if got := mustEpisode(t, db, 940); !equalPtr(got.SceneAbsolute, new(12)) || !got.UnverifiedScene {
		t.Fatalf("unlisted extrapolated episode = %+v", got)
	}
	if got := mustEpisode(t, db, 930); got.SceneEpisode != nil {
		t.Fatalf("split episode = %+v", got)
	}
	if got := mustEpisode(t, db, 931); !equalPtr(got.SceneSeason, new(5)) || !equalPtr(got.SceneEpisode, new(7)) || !equalPtr(got.SceneAbsolute, new(77)) || got.SeasonNumber != 1 || got.EpisodeNumber != 2 || !equalPtr(got.AbsoluteNumber, new(2)) {
		t.Fatalf("numbering = %+v", got)
	}
	if got := mustEpisode(t, db, 921); got.SceneSeason != nil || got.SceneEpisode != nil || !equalPtr(got.SceneAbsolute, new(10)) || got.UnverifiedScene {
		t.Fatalf("absolute-only special = %+v", got)
	}
}

func TestXEMPreservesPriorMappings(t *testing.T) {
	ctx := t.Context()
	db := openTVTestStore(t)
	mustIngest(t, db, ingestFixture(), true)
	row := mustEpisode(t, db, 930)
	if err := db.Catalog.EpisodeInfo.UpdateOneID(row.ID).SetSceneSeason(2).SetSceneEpisode(9).SetUnverifiedScene(true).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	before := catalogRows(t, db)
	a := xem.Mapping{Canonical: xem.Numbering{Season: 1, Episode: 1}, Scene: xem.Numbering{Season: 2, Episode: 1, Absolute: 8}}
	b := a
	b.Canonical.Episode = 2
	c := b
	c.Scene.Episode = 3
	for _, tc := range []struct {
		name      string
		links     xem.Mappings
		err, want error
		ambiguous xem.Mappings
	}{
		{name: "empty", want: xem.ErrNoMapping},
		{name: "no map", err: xem.ErrNoMapping, want: xem.ErrNoMapping},
		{name: "failed", links: xem.Mappings{a}, err: xem.ErrUnavailable, want: xem.ErrUnavailable},
		{name: "unknown position", links: xem.Mappings{a, {Canonical: xem.Numbering{Season: 9, Episode: 1}, Scene: b.Scene}}, want: xem.ErrInvalidResponse},
		{name: "wrong absolute", links: xem.Mappings{{Canonical: xem.Numbering{Season: 1, Episode: 1, Absolute: 42}, Scene: b.Scene}}, want: xem.ErrInvalidResponse},
		{name: "shared scene", links: xem.Mappings{a, b}, ambiguous: xem.Mappings{a, b}},
		{name: "shared absolute", links: xem.Mappings{a, c}, ambiguous: xem.Mappings{a, c}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := metadatarepo.New(db).ApplyXEMMappings(ctx, 900, sceneSource(func(context.Context, int64) (xem.Mappings, error) { return tc.links, tc.err }))
			if !errors.Is(err, tc.want) || !reflect.DeepEqual(got, tc.ambiguous) {
				t.Fatalf("links %v (%v)", got, err)
			}
			if !reflect.DeepEqual(before, catalogRows(t, db)) {
				t.Fatal("catalog changed")
			}
		})
	}
}

func TestXEMRejectsMappingAcrossRenumber(t *testing.T) {
	ctx := t.Context()
	db := openTVTestStore(t)
	input := ingestFixture()
	mustIngest(t, db, input, true)
	link := xem.Mapping{Canonical: xem.Numbering{Season: 1, Episode: 1}, Scene: xem.Numbering{Season: 3, Episode: 7}}
	_, err := metadatarepo.New(db).ApplyXEMMappings(ctx, 900, sceneSource(func(context.Context, int64) (xem.Mappings, error) {
		input.FetchStartedAt = time.Now()
		input.Seasons[1].Episodes[0].Number = 2
		input.Seasons[1].Episodes[1].Number = 1
		if _, err := RefreshTVSeries(ctx, db, input); err != nil {
			t.Fatal(err)
		}
		return xem.Mappings{link}, nil
	}))
	if !errors.Is(err, metadatarepo.ErrStaleSceneMapping) {
		t.Fatalf("expected stale lookup, got %v", err)
	}
	for _, id := range []int64{930, 931} {
		if got := mustEpisode(t, db, id); got.SceneEpisode != nil {
			t.Fatalf("stale link applied to %d", id)
		}
	}
	_, err = metadatarepo.New(db).ApplyXEMMappings(ctx, 900, sceneSource(func(context.Context, int64) (xem.Mappings, error) { return xem.Mappings{link}, nil }))
	if err != nil {
		t.Fatal(err)
	}
	if got := mustEpisode(t, db, 931); got.EpisodeNumber != 1 || !equalPtr(got.SceneEpisode, new(7)) {
		t.Fatalf("fresh mapping = %+v", got)
	}
}

func TestXEMRejectsMappingAcrossSceneUpdate(t *testing.T) {
	ctx := t.Context()
	db := openTVTestStore(t)
	mustIngest(t, db, ingestFixture(), true)

	old := xem.Mapping{Canonical: xem.Numbering{Season: 1, Episode: 1}, Scene: xem.Numbering{Season: 3, Episode: 7}}
	newer := old
	newer.Scene.Episode = 8
	_, err := metadatarepo.New(db).ApplyXEMMappings(ctx, 900, sceneSource(func(context.Context, int64) (xem.Mappings, error) {
		_, err := metadatarepo.New(db).ApplyXEMMappings(ctx, 900, sceneSource(func(context.Context, int64) (xem.Mappings, error) {
			return xem.Mappings{newer}, nil
		}))
		if err != nil {
			t.Fatal(err)
		}
		return xem.Mappings{old}, nil
	}))
	if !errors.Is(err, metadatarepo.ErrStaleSceneMapping) {
		t.Fatalf("expected stale lookup, got %v", err)
	}
	if got := mustEpisode(t, db, 930); !equalPtr(got.SceneEpisode, new(8)) {
		t.Fatalf("newer scene mapping was overwritten: %+v", got)
	}
}
