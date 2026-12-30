package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/platform/backup"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
)

func TestDatabaseExportImportCommand(t *testing.T) {
	ctx := context.Background()
	source, target, directory := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("BONNYREAD_STATE_DIR", source)
	t.Setenv("BONNYREAD_ADOPTION_ROOTS", "")
	for _, name := range []string{"BONNYREAD_BACKUP_PASSPHRASE", "BONNYREAD_BACKUP_PASSPHRASE_FILE"} {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
	catalog, err := store.Open(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	createFixtureMovie(t, catalog, "Local fixture")
	if err := catalog.Close(); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, []string{"db", "export", "--directory", directory, "--sanitised"}); err != nil {
		t.Fatal(err)
	}
	archives, err := filepath.Glob(filepath.Join(directory, "export-sanitised-reenter-secrets-*.tar.zst"))
	if err != nil || len(archives) != 1 {
		t.Fatalf("expected a labelled archive, got %v (%v)", archives, err)
	}
	t.Setenv("BONNYREAD_STATE_DIR", target)
	if err := run(ctx, []string{"db", "import", "--archive", archives[0], "--confirm-sanitised"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(target, "bonnyread.sqlite3")); !os.IsNotExist(err) {
		t.Fatalf("import opened the live database before startup (%v)", err)
	}
	if _, err := backup.ApplyPendingRestore(ctx, target, time.Now()); err != nil {
		t.Fatal(err)
	}
	restored, err := store.Open(ctx, target)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	movies, err := catalogrow.AllMovies(ctx, restored.Catalog)
	if err != nil || len(movies) != 1 || movies[0].Title != "Local fixture" {
		t.Fatalf("imported movies = %+v (%v)", movies, err)
	}
}

// createFixtureMovie adds a movie root folder and the monitored movie.
func createFixtureMovie(t *testing.T, catalog *store.Store, title string) *catalogrow.Movie {
	t.Helper()
	ctx := t.Context()
	if err := catalog.Catalog.RootFolder.Create().SetID("movies").SetPath(t.TempDir()).SetMediaKind(rootfolder.MediaKindMovie).
		SetMarker(uuid.New()).SetDefaultImport(true).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	var movie *catalogrow.Movie
	if err := catalog.Transact(ctx, func(tx *store.Tx) (err error) {
		movie, err = moviecatalog.CreateMovie(ctx, tx, moviecatalog.MovieInput{Title: title, Year: 2026, Slot: "1080p"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return movie
}
