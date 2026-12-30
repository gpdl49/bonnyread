package catalog

import (
	"github.com/gpdl49/bonnyread/internal/platform/store/model"

	"errors"
	"strings"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

func TestRefreshAssembledSnapshot(t *testing.T) {
	ctx := t.Context()
	db := openStore(t)
	snapshot, err := assemble(t, fixtures())
	if err != nil {
		t.Fatal(err)
	}
	if series, err := refreshAssembled(ctx, db, snapshot, time.Now()); !ent.IsNotFound(err) || series != nil {
		t.Fatalf("refresh of an unknown series = %v (%v)", series, err)
	}
	created, _, err := ingestAssembled(ctx, db, snapshot)
	if err != nil {
		t.Fatal(err)
	}
	before, err := db.TVEpisodeByTVDBID(ctx, 502)
	if err != nil {
		t.Fatal(err)
	}

	// Upstream moves episode 502 to season 2 and retitles it.
	replies := fixtures()
	const old, moved = `"name":"Low Tide","seasonNumber":1,"number":2`, `"name":"Ebb Tide","seasonNumber":2,"number":2`
	page := "/v4/series/101/episodes/default?page=0"
	if !strings.Contains(replies[page], old) {
		t.Fatal("fixture was not changed")
	}
	replies[page] = strings.Replace(replies[page], old, moved, 1)
	if snapshot, err = assemble(t, replies); err != nil {
		t.Fatal(err)
	}
	series, err := refreshAssembled(ctx, db, snapshot, time.Now())
	if err != nil || series.ID != created.ID {
		t.Fatalf("refresh = %v (%v)", series, err)
	}
	after, err := db.TVEpisodeByTVDBID(ctx, 502)
	if err != nil || after.ID != before.ID || after.SeasonNumber != 2 || after.EpisodeNumber != 2 || after.Edges.Item.Title != "Ebb Tide" {
		t.Fatalf("moved episode = %v (%v)", after, err)
	}
	if _, created, err := ingestAssembled(ctx, db, snapshot); err != nil || created {
		t.Fatalf("catalog does not match the refreshed snapshot: created %v (%v)", created, err)
	}

	if series, err := refreshAssembled(ctx, db, snapshot, created.CreatedAt.Add(-time.Second)); !errors.Is(err, model.ErrTVRefreshStale) || series != nil {
		t.Fatalf("snapshot fetched before the series was added = %v (%v)", series, err)
	}

	snapshot.Series.Ref.Source = "other"
	if series, err := refreshAssembled(ctx, db, snapshot, time.Now()); err == nil || series != nil {
		t.Fatalf("snapshot of another authority = %v (%v)", series, err)
	}
}

func TestRefreshAssembledEpisodeRuntime(t *testing.T) {
	ctx := t.Context()
	db := openStore(t)
	snapshot, err := assemble(t, fixtures())
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := ingestAssembled(ctx, db, snapshot); err != nil {
		t.Fatal(err)
	}

	for _, test := range []struct {
		name  string
		field string
	}{
		{"updated", `,"runtime":48`},
		{"omitted", ""},
		{"null", `,"runtime":null`},
		{"zero", `,"runtime":0`},
		{"negative", `,"runtime":-7`},
		{"malformed", `,"runtime":"52"`},
	} {
		t.Run(test.name, func(t *testing.T) {
			fetchStartedAt := time.Now()
			replies := fixtures()
			const page = "/v4/series/101/episodes/default?page=0"
			replies[page] = strings.Replace(replies[page], `,"runtime":42`, test.field, 1)
			snapshot, err := assemble(t, replies)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := refreshAssembled(ctx, db, snapshot, fetchStartedAt); err != nil {
				t.Fatal(err)
			}
			episode, err := db.TVEpisodeByTVDBID(ctx, 502)
			if err != nil {
				t.Fatal(err)
			}
			if runtime := episode.Edges.Item.RuntimeMin; runtime == nil || *runtime != 48 {
				t.Errorf("episode 502 item = %v, want runtime of 48 minutes", episode.Edges.Item)
			}
		})
	}
}
