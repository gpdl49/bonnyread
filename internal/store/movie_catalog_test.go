package store

import (
	"context"
	"strings"
	"testing"

	"entgo.io/ent/dialect"
	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/store/ent/catalogfilelink"
	"github.com/gpdl49/bonnyread/internal/store/ent/externalid"
	"github.com/gpdl49/bonnyread/internal/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/store/ent/mediafile"
	"github.com/gpdl49/bonnyread/internal/store/ent/rootfolder"
	"github.com/gpdl49/bonnyread/internal/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/store/ent/titleslot"
)

const movieCatalogMigration = "_movie_catalog_projection.sql"

// The projection columns must stay expand-only without a D25 exception, so
// N-1 nodes keep running beside the new schema (ARC-049, E1.5).
func TestMovieCatalogMigrationIsExpandOnly(t *testing.T) {
	for _, engine := range []string{dialect.SQLite, dialect.Postgres} {
		dir, err := catalogMigrationDir(engine)
		if err != nil {
			t.Fatal(err)
		}
		files, err := dir.Files()
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, file := range files {
			if strings.HasSuffix(file.Name(), movieCatalogMigration) {
				found = true
				if strings.Contains(string(file.Bytes()), prereleaseException) {
					t.Errorf("%s: %s uses a D25 exception", engine, file.Name())
				}
				if err := LintCatalogMigration(file.Name(), file.Bytes(), false); err != nil {
					t.Errorf("%s: %v", engine, err)
				}
			}
		}
		if !found {
			t.Errorf("%s: missing the movie catalog migration", engine)
		}
	}
}

func TestProjectMovies(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config DatabaseConfig) {
		ctx := t.Context()
		s, err := OpenConfigured(ctx, t.TempDir(), config, BackupOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		c := s.Catalog
		c.RootFolder.Create().SetID("movies").SetPath("/library/movies").SetMediaKind(rootfolder.MediaKindMovie).
			SetMarker(uuid.New()).SetDefaultImport(true).ExecX(ctx)
		c.RootFolder.Create().SetID("adopted").SetPath("/library/adopted").SetMediaKind(rootfolder.MediaKindMovie).
			SetMarker(uuid.New()).SetReadOnly(true).ExecX(ctx)

		// A movie request already created the catalog item for TMDb 7.
		requested := c.Item.Create().SetKind(item.KindMovie).SetTitle("Synthetic Movie").SetCleanTitle("synthetic movie").
			SetSortKey(0).SaveX(ctx)
		c.ExternalID.Create().SetItemID(requested.ID).SetProvider("tmdb").SetNamespace("movie").SetValue("7").ExecX(ctx)

		monitored := c.Movie.Create().SetMetadataID("tmdb:7").SetTitle("Synthetic Movie").SetYear(2024).SetSlot("1080p").
			SetExternalIds([]string{"tmdb:7", "imdb:tt0000007"}).SaveX(ctx)
		c.Download.Create().SetID("d1").SetMovieID(monitored.ID).SetReleaseTitle("Synthetic.Movie.2024").
			SetReleaseID("r1").SetNzbURL("https://indexer.invalid/r1").ExecX(ctx)
		adopted := c.Movie.Create().SetMetadataID("library:tmdb:8").SetTitle("Adopted Movie").SetYear(2020).SetSlot("720p").
			SetSlotPath("/library/adopted/Adopted Movie (2020)").SetExternalIds([]string{"tmdb:8"}).SaveX(ctx)
		missingSince := int64(1_700_000_000_000)
		adoptedFile := c.MediaFile.Create().SetMovieID(adopted.ID).SetRootID("adopted").SetPath("Adopted Movie (2020)/adopted.mkv").
			SetSizeBytes(10).SetSource(mediafile.SourceLibraryImport).SetState(mediafile.StateMissing).
			SetMissingSinceMs(missingSince).SaveX(ctx)

		for range 2 { // idempotent
			if err := s.ProjectMovies(ctx); err != nil {
				t.Fatal(err)
			}
		}

		monitored = c.Movie.GetX(ctx, monitored.ID)
		if monitored.ItemID == nil || *monitored.ItemID != requested.ID {
			t.Fatalf("monitored movie item = %v, want the requested item %d", monitored.ItemID, requested.ID)
		}
		if n := c.Item.Query().Where(item.KindEQ(item.KindMovie)).CountX(ctx); n != 2 {
			t.Fatalf("movie items = %d, want 2", n)
		}
		if !c.ExternalID.Query().Where(externalid.ItemIDEQ(requested.ID), externalid.ProviderEQ("imdb"), externalid.ValueEQ("tt0000007")).ExistX(ctx) {
			t.Error("the IMDb alias was not recorded on the item")
		}
		owner := c.Title.Query().Where(title.ItemIDEQ(requested.ID)).OnlyX(ctx)
		if owner.Kind != title.KindMovie || owner.MediaKind != title.MediaKindMovie {
			t.Errorf("title = %+v", owner)
		}
		ts := c.TitleSlot.Query().Where(titleslot.TitleIDEQ(owner.ID)).OnlyX(ctx)
		if ts.SlotDefinitionID != "movie-1080p" || ts.RootFolderID != "movies" || ts.Path != "Synthetic Movie (2024)" || ts.QualityProfileID != 1 {
			t.Errorf("monitored title slot = %+v", ts)
		}
		slot := c.ItemSlot.Query().Where(itemslot.ItemIDEQ(requested.ID)).OnlyX(ctx)
		if !slot.Monitored || slot.Coverage != itemslot.CoverageNone || slot.TitleSlotID != ts.ID {
			t.Errorf("monitored item slot = %+v", slot)
		}
		if d := c.Download.GetX(ctx, "d1"); d.ItemSlotID == nil || *d.ItemSlotID != slot.ID {
			t.Errorf("download item slot = %v, want %d", d.ItemSlotID, slot.ID)
		}

		adopted = c.Movie.GetX(ctx, adopted.ID)
		adoptedSlot := c.ItemSlot.Query().Where(itemslot.ItemIDEQ(*adopted.ItemID)).WithTitleSlot().OnlyX(ctx)
		if adoptedSlot.Monitored || adoptedSlot.Coverage != itemslot.CoverageNone || adoptedSlot.SlotDefinitionID != "movie-720p" ||
			adoptedSlot.Edges.TitleSlot.RootFolderID != "adopted" || adoptedSlot.Edges.TitleSlot.Path != adopted.SlotPath {
			t.Errorf("adopted item slot = %+v, title slot %+v", adoptedSlot, adoptedSlot.Edges.TitleSlot)
		}
		adoptedFile = c.MediaFile.GetX(ctx, adoptedFile.ID)
		file := c.CatalogFile.GetX(ctx, *adoptedFile.CatalogFileID)
		if file.State != catalogfile.StateMissing || file.MissingSince == nil || file.MissingSince.UnixMilli() != missingSince ||
			file.Path != adoptedFile.Path || *file.TitleSlotID != adoptedSlot.TitleSlotID {
			t.Errorf("adopted catalog file = %+v", file)
		}

		// An import records the monitored movie's file; the projection
		// links it and covers the slot.
		imported := c.MediaFile.Create().SetMovieID(monitored.ID).SetRootID("movies").SetPath("Synthetic Movie (2024)/movie.mkv").
			SetSizeBytes(42).SetSource(mediafile.SourceImport).SaveX(ctx)
		project := func(id int) MovieProjection {
			t.Helper()
			var out MovieProjection
			if err := s.Transact(ctx, func(tx *Tx) (err error) {
				out, err = ProjectMovie(ctx, tx, id)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			return out
		}
		projection := project(monitored.ID)
		if projection.ItemSlotID != slot.ID || projection.TitleSlotID != ts.ID {
			t.Fatalf("projection = %+v", projection)
		}
		covered := c.ItemSlot.GetX(ctx, slot.ID)
		if covered.Coverage != itemslot.CoverageComplete || covered.Version <= slot.Version {
			t.Errorf("covered slot = %+v, before %+v", covered, slot)
		}
		imported = c.MediaFile.GetX(ctx, imported.ID)
		if !c.CatalogFileLink.Query().Where(catalogfilelink.FileIDEQ(*imported.CatalogFileID), catalogfilelink.ItemSlotIDEQ(slot.ID)).ExistX(ctx) {
			t.Error("imported file is not linked to the item slot")
		}

		// A rescan follows a rename; the catalog file keeps its id.
		c.MediaFile.UpdateOne(imported).SetPath("Synthetic Movie (2024)/renamed.mkv").ExecX(ctx)
		project(monitored.ID)
		renamed := c.CatalogFile.GetX(ctx, *imported.CatalogFileID)
		if renamed.Path != "Synthetic Movie (2024)/renamed.mkv" {
			t.Errorf("renamed catalog file = %+v", renamed)
		}

		// Deleting the legacy row removes the catalog file and uncovers the slot.
		c.MediaFile.DeleteOneID(imported.ID).ExecX(ctx)
		project(monitored.ID)
		if _, err := c.CatalogFile.Get(ctx, renamed.ID); !ent.IsNotFound(err) {
			t.Errorf("catalog file after delete: %v", err)
		}
		if got := c.ItemSlot.GetX(ctx, slot.ID); got.Coverage != itemslot.CoverageNone || got.Version <= covered.Version {
			t.Errorf("slot after delete = %+v", got)
		}

		// A missing movie is not an error.
		if got := project(9999); got != (MovieProjection{}) {
			t.Errorf("projection of a missing movie = %+v", got)
		}
	})
}

// A movie without any movie root keeps an item and title but no slot.
func TestProjectMovieWithoutRoot(t *testing.T) {
	ctx := context.Background()
	s, err := OpenConfigured(ctx, t.TempDir(), DatabaseConfig{}, BackupOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	m := s.Catalog.Movie.Create().SetMetadataID("tmdb:9").SetTitle("Rootless").SetYear(2021).SetSlot("1080p").SaveX(ctx)
	if err := s.ProjectMovies(ctx); err != nil {
		t.Fatal(err)
	}
	m = s.Catalog.Movie.GetX(ctx, m.ID)
	if m.ItemID == nil || !s.Catalog.Title.Query().Where(title.ItemIDEQ(*m.ItemID)).ExistX(ctx) {
		t.Fatalf("item or title missing: %+v", m)
	}
	if n := s.Catalog.TitleSlot.Query().CountX(ctx); n != 0 {
		t.Errorf("title slots = %d, want 0", n)
	}
}
