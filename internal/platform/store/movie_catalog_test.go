package store

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"entgo.io/ent/dialect"
	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfilelink"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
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

// CreateMovie places a movie in the unified catalog: it reuses a movie
// request's item, records TMDb and IMDb ids, and creates the Title,
// TitleSlot and ItemSlot (D20, DOM-027, DOM-043, RDM-005). Imports record
// catalog files and cover the slot (DOM-047).
func TestCreateMovie(t *testing.T) {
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

		create := func(in MovieInput) (*Movie, error) {
			var m *Movie
			err := s.Transact(ctx, func(tx *Tx) (err error) {
				m, err = CreateMovie(ctx, tx, in)
				return err
			})
			return m, err
		}
		monitored, err := create(MovieInput{Title: "Synthetic Movie", Year: 2024, Slot: "1080p", ExternalIDs: []string{"tmdb:7", "imdb:tt0000007", "other:1"}})
		if err != nil {
			t.Fatal(err)
		}
		if monitored.ID != requested.ID {
			t.Fatalf("monitored movie item = %d, want the requested item %d", monitored.ID, requested.ID)
		}
		// A movie is added once, whichever of its ids names it.
		if _, err := create(MovieInput{Title: "Again", Year: 2024, Slot: "1080p", ExternalIDs: []string{"imdb:tt0000007"}}); !errors.Is(err, ErrMovieExists) {
			t.Fatalf("same movie again: %v", err)
		}
		adopted, err := create(MovieInput{Title: "Adopted Movie", Year: 2020, Slot: "720p", ExternalIDs: []string{"library:tmdb:8"},
			Placement: &MoviePlacement{RootID: "adopted", Folder: "Adopted Movie (2020)"}})
		if err != nil {
			t.Fatal(err)
		}
		if n := c.Item.Query().Where(item.KindEQ(item.KindMovie)).CountX(ctx); n != 2 {
			t.Fatalf("movie items = %d, want 2", n)
		}
		defer func() {
			// Another movie is monitored beside the first (multi-movie library).
			second, err := create(MovieInput{Title: "Second", Year: 2024, Slot: "1080p", ExternalIDs: []string{"tmdb:9"}})
			if err != nil || !second.Monitored {
				t.Fatalf("second monitored movie: %+v %v", second, err)
			}
			if movies, err := MonitoredMovies(ctx, c); err != nil || len(movies) != 2 {
				t.Fatalf("monitored movies = %d %v", len(movies), err)
			}
		}()
		if !c.ExternalID.Query().Where(externalid.ItemIDEQ(requested.ID), externalid.ProviderEQ("imdb"), externalid.ValueEQ("tt0000007")).ExistX(ctx) {
			t.Error("the IMDb alias was not recorded on the item")
		}
		if c.ExternalID.Query().Where(externalid.ProviderEQ("other")).ExistX(ctx) {
			t.Error("an unknown provider id was recorded")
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
		adoptedSlot := c.ItemSlot.Query().Where(itemslot.ItemIDEQ(adopted.ID)).WithTitleSlot().OnlyX(ctx)
		// DOM-043: the title slot path is relative to its root folder.
		if adoptedSlot.Monitored || adoptedSlot.Coverage != itemslot.CoverageNone || adoptedSlot.SlotDefinitionID != "movie-720p" ||
			adoptedSlot.Edges.TitleSlot.RootFolderID != "adopted" || adoptedSlot.Edges.TitleSlot.Path != "Adopted Movie (2020)" {
			t.Errorf("adopted item slot = %+v, title slot %+v", adoptedSlot, adoptedSlot.Edges.TitleSlot)
		}

		// DOM-065: adding a movie is manual, adopting one is disk_import.
		adoptedTitle := c.Title.Query().Where(title.ItemIDEQ(adopted.ID)).OnlyX(ctx)
		for owner, want := range map[*ent.Title]intent.Origin{owner: intent.OriginManual, adoptedTitle: intent.OriginDiskImport} {
			rows := c.Intent.Query().Where(intent.TitleIDEQ(owner.ID)).AllX(ctx)
			if len(rows) != 1 || rows[0].Origin != want || rows[0].Status != intent.StatusApproved || rows[0].FulfilledAt == nil ||
				rows[0].ItemID == nil || *rows[0].ItemID != *owner.ItemID {
				t.Errorf("title %d intents = %+v, want one %s", owner.ID, rows, want)
			}
		}

		// The catalog view reads the item, ids and slots.
		view, err := MonitoredMovie(ctx, c)
		if err != nil || view.ID != requested.ID || view.Title != "Synthetic Movie" ||
			view.Year != 2024 || view.MetadataID != "tmdb:7" || view.Slot != "1080p" || !view.Monitored || view.SlotPath != "" ||
			view.RootID != "movies" || view.Folder != "Synthetic Movie (2024)" || view.ItemSlotID != slot.ID || view.TitleID != owner.ID ||
			strings.Join(view.ExternalIds, ",") != "tmdb:7,imdb:tt0000007" {
			t.Errorf("monitored view = %+v, %v", view, err)
		}
		view, err = MovieByID(ctx, c, adopted.ID)
		if err != nil || view.Monitored || view.MetadataID != "library:tmdb:8" || view.Slot != "720p" ||
			view.SlotPath != filepath.Join("/library/adopted", "Adopted Movie (2020)") || view.Folder != "Adopted Movie (2020)" || view.TitleID != adoptedTitle.ID {
			t.Errorf("adopted view = %+v, %v", view, err)
		}
		if _, err := MovieByID(ctx, c, 9999); !ent.IsNotFound(err) {
			t.Errorf("view of a missing movie: %v", err)
		}

		// An import records the monitored movie's file in the catalog,
		// links it and covers the slot.
		var added *ent.CatalogFile
		if err := s.Transact(ctx, func(tx *Tx) (err error) {
			added, err = AddMovieFile(ctx, tx, requested.ID, MovieFileInput{
				RootID: "movies", Path: "Synthetic Movie (2024)/movie.mkv", SizeBytes: 42, MtimeNs: 7,
				Source: catalogfile.SourceImport,
			})
			if err != nil {
				return err
			}
			_, err = MovieFilesChanged(ctx, tx, requested.ID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if *added.TitleSlotID != ts.ID {
			t.Errorf("added file = %+v", added)
		}
		covered := c.ItemSlot.GetX(ctx, slot.ID)
		if covered.Coverage != itemslot.CoverageComplete || covered.Version <= slot.Version {
			t.Errorf("covered slot = %+v, before %+v", covered, slot)
		}
		if !c.CatalogFileLink.Query().Where(catalogfilelink.FileIDEQ(added.ID), catalogfilelink.ItemSlotIDEQ(slot.ID)).ExistX(ctx) {
			t.Error("imported file is not linked to the item slot")
		}
		files, err := MovieFilesOf(ctx, c, requested.ID)
		if err != nil || len(files) != 1 || files[0].ID != added.ID {
			t.Errorf("MovieFilesOf = %+v, %v", files, err)
		}
		all, err := MovieFiles(ctx, c)
		if err != nil || len(all) != 1 {
			t.Errorf("MovieFiles = %d files, %v", len(all), err)
		}
		if got, err := MovieFileByID(ctx, c, added.ID); err != nil || got.ItemID != requested.ID {
			t.Errorf("MovieFileByID = %+v, %v", got, err)
		}

		// Deleting the catalog file uncovers the slot.
		c.CatalogFile.DeleteOneID(added.ID).ExecX(ctx)
		if err := s.Transact(ctx, func(tx *Tx) error {
			_, err := MovieFilesChanged(ctx, tx, requested.ID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if got := c.ItemSlot.GetX(ctx, slot.ID); got.Coverage != itemslot.CoverageNone || got.Version <= covered.Version {
			t.Errorf("slot after delete = %+v", got)
		}
		// A missing movie is not an error.
		if err := s.Transact(ctx, func(tx *Tx) error {
			_, err := MovieFilesChanged(ctx, tx, 9999)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	})
}

// Without a movie root the monitored movie cannot be placed, and nothing is
// created.
func TestCreateMovieWithoutRoot(t *testing.T) {
	ctx := context.Background()
	s, err := OpenConfigured(ctx, t.TempDir(), DatabaseConfig{}, BackupOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	err = s.Transact(ctx, func(tx *Tx) error {
		_, err := CreateMovie(ctx, tx, MovieInput{Title: "Rootless", Year: 2021, Slot: "1080p", ExternalIDs: []string{"tmdb:9"}})
		return err
	})
	if !errors.Is(err, ErrMovieHasNoSlot) {
		t.Fatalf("create without a root: %v", err)
	}
	if n := s.Catalog.Item.Query().CountX(ctx); n != 0 {
		t.Errorf("items = %d, want 0", n)
	}
}

const movieCatalogFilesMigration = "_movie_catalog_files.sql"

// The catalog_files columns and extras table are expand-only too.
func TestMovieCatalogFilesMigrationIsExpandOnly(t *testing.T) {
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
			if strings.HasSuffix(file.Name(), movieCatalogFilesMigration) {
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
			t.Errorf("%s: missing the movie catalog files migration", engine)
		}
	}
}
