package app

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/importing"
	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/importop"
)

func TestMovieImportRetryQueuesRecordedCleanup(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f := newTVWorkerServices(newTVImportFixture(t, database))
		ctx := t.Context()
		movie := newTestMovie(t, f.app.store, moviecatalog.MovieInput{Title: "Retry Film", Year: 2026})
		id := uuid.NewString()
		f.must(f.app.store.Transact(ctx, func(tx *store.Tx) error {
			if err := tx.Catalog.Download.Create().SetID(id).SetReleaseTitle("Retry Film").SetReleaseID("fixture").
				SetNzbURL("https://indexer.invalid/fixture").SetPhase(download.PhaseImported).
				SetDetail(importing.CleanupConflictDetail).Exec(ctx); err != nil {
				return err
			}
			if _, err := downloadrow.AddDownloadTargets(ctx, tx.Catalog, id, movie.ItemSlotID); err != nil {
				return err
			}
			return tx.Catalog.ImportOp.Create().SetID(uuid.NewString()).SetOwner(id).
				SetPlan([]byte("{}")).SetState(importop.StateRecorded).Exec(ctx)
		}))
		web := f.http()
		version := f.app.store.Catalog.Download.GetX(ctx, id).Version
		response := web.call(http.MethodPost, "/api/v1/downloads/"+id+"/retry-import", fmt.Sprintf(`{"version":%d}`, version), web.owner)
		web.expect(response, http.StatusAccepted, "")
		if job := decode[gen.Job](t, response); job.Type != importing.RetireCleanAction {
			t.Fatalf("retry queued %s, want cleanup", job.Type)
		}
	})
}
