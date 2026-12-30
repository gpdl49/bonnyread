package app

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/importing"

	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"

	"github.com/oapi-codegen/nullable"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/event"
)

func TestRecycleBinRetireAndPurge(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, db store.DatabaseConfig) {
		ctx := t.Context()
		config := indexerTestConfig(t)
		config.Database = db
		app := openTestApp(t, config)
		root, err := libraryroots.DefaultMovieRoot(ctx, app.store.Catalog)
		if err != nil {
			t.Fatal(err)
		}
		base := filepath.Dir(root.Path)
		bin := filepath.Join(base, "recycle")
		if err := os.Mkdir(bin, 0o700); err != nil {
			t.Fatal(err)
		}

		// Defaults: no bin, seven days.
		got, err := app.GetRecycleBinSettings(ctx)
		if err != nil || !got.Path.IsNull() || got.RetentionDays != 7 || len(got.Roots) != 0 {
			t.Fatalf("default settings = %+v, %v", got, err)
		}
		invalid := map[string]gen.RecycleBinSettings{
			"relative":     {Path: nullable.NewNullableWithValue("recycle"), RetentionDays: 7},
			"missing":      {Path: nullable.NewNullableWithValue(filepath.Join(base, "missing")), RetentionDays: 7},
			"inside root":  {Path: nullable.NewNullableWithValue(root.Path), RetentionDays: 7},
			"downloads":    {Path: nullable.NewNullableWithValue(app.downloadDir), RetentionDays: 7},
			"retention":    {Path: nullable.NewNullNullable[string](), RetentionDays: 0},
			"unknown root": {Path: nullable.NewNullNullable[string](), RetentionDays: 7, Roots: []gen.RecycleBinRootSettings{{RootId: "nope", Path: nullable.NewNullNullable[string](), RetentionDays: 1}}},
		}
		for name, input := range invalid {
			var p *httpapi.Problem
			_, err := app.ReplaceRecycleBinSettings(ctx, input)
			if !errors.As(err, &p) || p.Status != http.StatusUnprocessableEntity {
				t.Errorf("%s: %v", name, err)
			}
		}
		saved, err := app.ReplaceRecycleBinSettings(ctx, gen.RecycleBinSettings{Path: nullable.NewNullableWithValue(bin), RetentionDays: 30,
			Roots: []gen.RecycleBinRootSettings{{RootId: root.ID, Path: nullable.NewNullableWithValue(bin), RetentionDays: 2}}})
		if err != nil || saved.Path.MustGet() != bin || saved.RetentionDays != 30 || len(saved.Roots) != 1 || saved.Roots[0].RetentionDays != 2 {
			t.Fatalf("saved settings = %+v, %v", saved, err)
		}

		rel := "Movie (2024)/Movie (2024).mkv"
		if err := os.MkdirAll(filepath.Join(root.Path, "Movie (2024)"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root.Path, filepath.FromSlash(rel)), []byte("old file"), 0o644); err != nil {
			t.Fatal(err)
		}
		retiredAt := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
		err = app.store.Transact(ctx, func(tx *store.Tx) error {
			entry, err := importing.RetireLibraryFile(ctx, tx, root, rel, retiredAt)
			if err == nil && (entry == nil || entry.BinPath != filepath.Join(bin, root.ID, "Movie (2024)", "Movie (2024).mkv")) {
				t.Errorf("entry = %+v", entry)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(root.Path, filepath.FromSlash(rel))); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("retired file is still in the root: %v", err)
		}
		entry := app.store.Catalog.RecycleEntry.Query().OnlyX(ctx)

		// The root's two days have not passed yet.
		if n, err := importing.PurgeRecycleBins(ctx, app.store, retiredAt.Add(47*time.Hour)); err != nil || n != 0 {
			t.Fatalf("early purge = %d, %v", n, err)
		}
		if n, err := importing.PurgeRecycleBins(ctx, app.store, retiredAt.Add(48*time.Hour)); err != nil || n != 1 {
			t.Fatalf("due purge = %d, %v", n, err)
		}
		if _, err := os.Stat(entry.BinPath); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("purged file remains: %v", err)
		}
		if app.store.Catalog.RecycleEntry.Query().CountX(ctx) != 0 {
			t.Fatal("purged entry remains")
		}
		purged := app.store.Catalog.Event.Query().Where(event.TopicEQ("library"), event.TypeEQ(string(gen.RecyclePurgedEvent))).OnlyX(ctx)
		var body gen.LibraryEvent
		if err := json.Unmarshal(purged.Data, &body); err != nil || body.RootId != root.ID || *body.Path != rel || *body.ContentKey != entry.ContentKey || entry.ContentKey == "" {
			t.Fatalf("recycle.purged = %s, %v", purged.Data, err)
		}

		// Without a bin, retire reports that the caller must delete.
		if _, err := app.ReplaceRecycleBinSettings(ctx, gen.RecycleBinSettings{Path: nullable.NewNullNullable[string](), RetentionDays: 7}); err != nil {
			t.Fatal(err)
		}
		err = app.store.Transact(ctx, func(tx *store.Tx) error {
			entry, err := importing.RetireLibraryFile(ctx, tx, root, rel, retiredAt)
			if entry != nil {
				t.Errorf("retired without a bin: %+v", entry)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	})
}
