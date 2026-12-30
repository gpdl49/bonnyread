package app

import (
	"context"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"os"
	"path/filepath"
	"testing"
	"time"

	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"

	"github.com/oapi-codegen/nullable"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
)

func TestNamingAssignmentAppliesToObservedDownload(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	core, config := openNamingTestApp(t, SettingsPreviewSource{}, false)
	const marker = "018f29b0-7a50-7afe-aada-7a1bee152004"
	const payload = "synthetic payload"
	storage := filepath.Join(config.DownloadDir, nzbfast.Category, marker)
	if err := os.MkdirAll(storage, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(storage, "Original.MKV"), []byte(payload), 0444); err != nil {
		t.Fatal(err)
	}
	input := namingInput("Custom import")
	input.Templates.ContainerFolder = "Movies/{Movie Title}"
	input.Templates.File = "{Movie Title} ({Release Year}) Custom"
	scheme, err := core.CreateNamingScheme(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := core.SetNamingAssignment(ctx, "", gen.NamingAssignmentInput{SchemeId: nullable.NewNullableWithValue(scheme.Id)}); err != nil {
		t.Fatal(err)
	}

	core.downloader = &fakeDownloader{root: config.DownloadDir, marker: marker}
	err = core.store.Transact(ctx, func(tx *store.Tx) error {
		movie, err := moviecatalog.CreateMovie(ctx, tx, moviecatalog.MovieInput{Title: "Café Harbor", Year: 2024, Slot: Slot})
		if err != nil {
			return err
		}
		if err := tx.Catalog.Download.Create().SetID(marker).SetPhase(download.PhaseDownloading).
			SetReleaseTitle("Release title").SetReleaseID("fixture:download").SetNzbURL("http://127.0.0.1:1/example").
			SetAddIntent(true).SetClientID("NZB-fixture").Exec(ctx); err != nil {
			return err
		}
		if err := targetMovie(ctx, tx, marker, movie); err != nil {
			return err
		}
		_, err = core.enqueue(ctx, tx, workflow.Args{Action: "observe", ItemID: movie.ID, Target: marker, Owner: config.OwnerName}, 0)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := core.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() {
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := core.Stop(shutdown); err != nil {
			t.Error(err)
		}
	}()
	waitUntil(t, ctx, func() bool {
		row, err := core.store.Catalog.Download.Get(ctx, marker)
		return err == nil && row.Phase == download.PhaseImported
	})
	want := filepath.Join("Movies", "Café Harbor", "Café Harbor (2024) Custom.mkv")
	row, err := core.store.Catalog.Download.Get(ctx, marker)
	if err != nil || row.LibraryPath != want {
		t.Fatalf("journal = %v, want %s, err %v", row, want, err)
	}
	if got, err := os.ReadFile(filepath.Join(config.LibraryDir, want)); err != nil || string(got) != payload {
		t.Fatalf("placement differs from the download payload: %v", err)
	}
}
