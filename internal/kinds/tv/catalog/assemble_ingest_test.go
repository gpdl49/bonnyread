package catalog

import (
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tvassemble"

	"errors"
	"testing"
	"time"

	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"

	"github.com/gpdl49/bonnyread/internal/domain/metadata"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
)

func openStore(t *testing.T) *store.Store {
	t.Helper()
	db, err := store.Open(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func TestIngestAssembledSnapshot(t *testing.T) {
	ctx := t.Context()
	db := openStore(t)
	snapshot, err := assemble(t, fixtures())
	if err != nil {
		t.Fatal(err)
	}
	series, created, err := ingestAssembled(ctx, db, snapshot)
	if err != nil || !created {
		t.Fatalf("first ingestion: created %v (%v)", created, err)
	}
	if got, err := db.TVSeriesByTVDBID(ctx, 101); err != nil || got.ID != series.ID || got.Title != "The Lantern Cartographers" {
		t.Fatalf("series = %v (%v)", got, err)
	}
	if season, err := db.TVSeason(ctx, series.ID, 2); err != nil || season.Title != "Season 2" {
		t.Fatalf("nameless season = %v (%v)", season, err)
	}
	episode, err := db.TVEpisodeByTVDBID(ctx, 502)
	if err != nil {
		t.Fatal(err)
	}
	if at := episode.Edges.Item.ReleaseAt; episode.AirDate == nil || *episode.AirDate != "2024-11-04" ||
		at == nil || at.UTC().Format(time.RFC3339) != "2024-11-05T04:30:00Z" {
		t.Errorf("episode 502: air date %v, release %v", episode.AirDate, at)
	}
	if runtime := episode.Edges.Item.RuntimeMin; runtime == nil || *runtime != 42 {
		t.Errorf("episode 502 item = %v, want runtime of 42 minutes", episode.Edges.Item)
	}
	special, err := db.TVEpisodeByTVDBID(ctx, 511)
	if err != nil || special.AiredBeforeSeason == nil || *special.AiredBeforeSeason != 1 ||
		special.AiredBeforeEpisode == nil || *special.AiredBeforeEpisode != 2 || special.AiredAfterSeason != nil {
		t.Errorf("special placement = %v (%v)", special, err)
	} else if special.Edges.Item.RuntimeMin != nil {
		t.Errorf("episode 511 runtime = %d, want unknown", *special.Edges.Item.RuntimeMin)
	}

	// Assemble again, as a repeated job would.
	again, err := assemble(t, fixtures())
	if err != nil {
		t.Fatal(err)
	}
	if replayed, created, err := ingestAssembled(ctx, db, again); err != nil || created || replayed.ID != series.ID {
		t.Fatalf("replay = %v, created %v (%v)", replayed, created, err)
	}
	again.Seasons[1].Episodes[0].Name = "Retitled"
	if _, _, err := ingestAssembled(ctx, db, again); !errors.Is(err, ErrTVCatalogDiffers) {
		t.Fatalf("changed snapshot: %v", err)
	}
}

func TestIngestRejectsUnusableSnapshots(t *testing.T) {
	db := openStore(t)
	for _, test := range []struct {
		name   string
		change func(*tvassemble.Snapshot)
	}{
		{"another authority", func(s *tvassemble.Snapshot) { s.Series.Ref.Source = "other" }},
		{"no schedule", func(s *tvassemble.Snapshot) { s.Series.Airing = nil }},
		{"season reference kind", func(s *tvassemble.Snapshot) { s.Seasons[1].Ref.Kind = metadata.Episode }},
		{"non-canonical episode ID", func(s *tvassemble.Snapshot) { s.Seasons[1].Episodes[1].Ref.ID = "0502" }},
		{"episode in another season", func(s *tvassemble.Snapshot) { s.Seasons[1].Episodes[1].SeasonNumber = 2 }},
	} {
		t.Run(test.name, func(t *testing.T) {
			snapshot, err := assemble(t, fixtures())
			if err != nil {
				t.Fatal(err)
			}
			test.change(&snapshot)
			if series, created, err := ingestAssembled(t.Context(), db, snapshot); err == nil || series != nil || created {
				t.Fatalf("got %v, %v, %v, want an error", series, created, err)
			}
			if count, err := db.Catalog.ExternalID.Query().Count(t.Context()); err != nil || count != 0 {
				t.Fatalf("rejected snapshot left %d identifiers (%v)", count, err)
			}
		})
	}
}

func TestIngestIMDbLinkAlreadyOwned(t *testing.T) {
	ctx := t.Context()
	db := openStore(t)
	snapshot := tvassemble.Snapshot{Series: tvassemble.Series{
		Ref: ref(metadata.Series, 111), Name: "Indigo Crossing",
		IMDbID: "tt0000111", Airing: &metadatarepo.TVDBAiring{},
	}}
	first, created, err := ingestAssembled(ctx, db, snapshot)
	if err != nil || !created {
		t.Fatalf("first ingest: created %v (%v)", created, err)
	}
	snapshot.Series.Ref = ref(metadata.Series, 222)
	snapshot.Series.Name = "Cobalt Crossing"
	second, created, err := ingestAssembled(ctx, db, snapshot)
	if err != nil || !created || first.ID == second.ID {
		t.Fatalf("second ingest: created %v (%v)", created, err)
	}
	link, err := db.Catalog.ExternalID.Query().Where(externalid.ProviderEQ("imdb")).Only(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if link.EntityID == nil || *link.EntityID != first.ID || link.Value != snapshot.Series.IMDbID {
		t.Fatalf("IMDb link changed owner: %+v", link)
	}
}
