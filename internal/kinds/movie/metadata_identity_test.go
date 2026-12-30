package movie

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/domain/metadata"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/refresh"
	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"
	"github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/event"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func TestMovieIdentityFoldAndRelink(t *testing.T) {
	eachMovieMetadataEngine(t, func(t *testing.T, db *store.Store) {
		ctx := t.Context()
		now := time.Now().UTC().Truncate(time.Microsecond)
		from := seedMovieMetadataLibrary(t, db, 2, now)
		to := from + 1
		root := t.TempDir()
		db.Catalog.RootFolder.Create().SetID("fold-root").SetPath(root).SetMediaKind(rootfolder.MediaKindMovie).SetMarker(uuid.New()).ExecX(ctx)
		db.Catalog.SlotDefinition.Create().SetID("fold-slot").SetName("fold slot").SetMediaKind(slotdefinition.MediaKindMovie).
			SetQualityFamily(slotdefinition.QualityFamilyVideo).SetScoreDomain("movie").SetDiscriminator("movie").ExecX(ctx)
		slots := map[int64]*ent.ItemSlot{}
		paths := map[int64]string{}
		for i, id := range []int64{from, to} {
			title := db.Catalog.Title.Query().Where(title.ItemIDEQ(id)).OnlyX(ctx)
			layout := db.Catalog.TitleSlot.Create().SetTitleID(title.ID).SetRootFolderID("fold-root").SetSlotDefinitionID("fold-slot").
				SetPath(fmt.Sprintf("movie%d", i)).SetQualityProfileID(1).SetMonitored(i == 1).SaveX(ctx)
			slot := db.Catalog.ItemSlot.Create().SetItemID(id).SetTitleSlotID(layout.ID).SetSlotDefinitionID("fold-slot").
				SetMonitored(i == 1).SaveX(ctx)
			path := fmt.Sprintf("fixture-%d.mkv", i)
			if err := os.WriteFile(filepath.Join(root, path), []byte(path), 0600); err != nil {
				t.Fatal(err)
			}
			file := db.Catalog.CatalogFile.Create().SetRootFolderID("fold-root").SetTitleSlotID(layout.ID).
				SetPath(path).SetSizeBytes(int64(len(path))).SaveX(ctx)
			db.Catalog.CatalogFileLink.Create().SetFileID(file.ID).SetItemSlotID(slot.ID).ExecX(ctx)
			slots[id], paths[file.ID] = slot, path
		}
		request := db.Catalog.Intent.Create().SetOrigin("user_request").SetStatus("approved").SetItemID(from).
			SetTargetKey(model.ItemTargetKey(from)).SetSlotDefinitionID("fold-slot").SaveX(ctx)
		db.Catalog.Download.Create().SetID("active-movie").SetReleaseTitle("Fixture movie").SetReleaseID("fixture").
			SetNzbURL("https://example.invalid/nzb").SetPhase(download.PhaseDownloading).ExecX(ctx)
		if _, err := downloadrow.AddDownloadTargets(ctx, db.Catalog, "active-movie", slots[from].ID); err != nil {
			t.Fatal(err)
		}
		abort := errors.New("simulated fold rollback")
		err := db.Transact(ctx, func(tx *store.Tx) error {
			id, err := metadatarepo.FindIdentity(ctx, tx.Catalog, "tmdb", "movie", "1")
			if err != nil {
				return err
			}
			if err := catalog.MergeMovie(ctx, tx, id, "2", now); err != nil {
				return err
			}
			return abort
		})
		if !errors.Is(err, abort) || db.Catalog.Item.GetX(ctx, from).ID != from || db.Catalog.ItemSlot.Query().CountX(ctx) != 2 {
			t.Fatalf("fold rollback: %v", err)
		}
		target := "2"
		missing := false
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if missing {
				http.NotFound(w, r)
				return
			}
			fmt.Fprint(w, strings.Replace(movieFixture, `"id":1`, `"id":`+target, 1))
		}))
		t.Cleanup(server.Close)
		clock := func() time.Time { return now }
		worker := MetadataRefresh{Store: db, Source: testMovieTMDb(t, server.URL, clock), Now: clock}
		doRefresh := func(id int64, outcome refresh.Outcome) {
			t.Helper()
			now = now.Add(time.Second)
			got, err := worker.RefreshMovie(ctx, id)
			if err != nil || got.Outcome != outcome {
				t.Fatalf("movie %d refresh outcome: %+v, %v", id, got, err)
			}
		}
		doRefresh(from, refresh.OutcomeApplied)
		if got := db.Catalog.ItemSlot.Query().Where(itemslot.ItemIDEQ(to)).OnlyX(ctx); got.ID != slots[from].ID ||
			!got.Monitored || got.Coverage != itemslot.CoverageComplete {
			t.Fatalf("surviving slot: %+v", got)
		}
		if got := db.Catalog.Intent.GetX(ctx, request.ID); *got.ItemID != to || got.TargetKey != model.ItemTargetKey(to) {
			t.Fatalf("request did not follow fold: %+v", got)
		}
		if id, err := downloadrow.DownloadItemID(ctx, db.Catalog, "active-movie"); err != nil || id != to {
			t.Fatalf("in-flight target: %d, %v", id, err)
		}
		if got := db.Catalog.Download.GetX(ctx, "active-movie"); got.Phase != download.PhaseDownloading || got.Version <= 1 {
			t.Fatalf("in-flight download: %+v", got)
		}
		if db.Catalog.Event.Query().Where(event.TypeEQ(metadatarepo.EntityMerged)).CountX(ctx) != 1 {
			t.Fatal("fold did not publish one merge event")
		}
		for id, path := range paths {
			file := db.Catalog.CatalogFile.GetX(ctx, id)
			data, err := os.ReadFile(filepath.Join(root, path))
			if err != nil || string(data) != path || file.Path != path || db.Catalog.CatalogFileLink.Query().CountX(ctx) != 2 {
				t.Fatalf("file %d changed: %+v, %v", id, file, err)
			}
		}
		const path = "finished.mkv"
		if err := os.WriteFile(filepath.Join(root, path), []byte("fixture file"), 0600); err != nil {
			t.Fatal(err)
		}
		err = db.Transact(ctx, func(tx *store.Tx) error {
			row, err := tx.Catalog.Download.Get(ctx, "active-movie")
			if err != nil {
				return err
			}
			current, err := downloadrow.ChangeDownload(ctx, tx.Catalog, row.ID, row.Version, row.Phase, download.PhaseImporting,
				func(update *ent.DownloadUpdateOne) {
					update.SetLibraryPath(path).SetSourcePath("fixture/finished.mkv").SetSizeBytes(12).SetSha256("fixture-fingerprint")
				})
			if err != nil {
				return err
			}
			movieID, err := downloadrow.DownloadItemID(ctx, tx.Catalog, row.ID)
			if err != nil {
				return err
			}
			file, err := writeImportedFile(ctx, tx, "fold-root", movieID, path, current.SizeBytes, store.FileTransfer{})
			if err != nil {
				return err
			}
			if err := importMovieTargets(ctx, tx, row.ID, file); err != nil {
				return err
			}
			return downloadrow.TransitionDownload(ctx, tx.Catalog, row.ID, current.Version, current.Phase, download.PhaseImported, "library_file_recorded")
		})
		if err != nil {
			t.Fatalf("the movie import did not finish on its surviving target: %v", err)
		}
		target = "3"
		doRefresh(to, refresh.OutcomeApplied)
		ref := func(value string) *ent.ExternalID {
			t.Helper()
			id, err := metadatarepo.FindIdentity(ctx, db.Catalog, "tmdb", "movie", value)
			if err != nil || id == nil || *id.ItemID != to {
				t.Fatalf("resolve %s: %+v, %v", value, id, err)
			}
			return id
		}
		rekey := db.Catalog.Event.Query().Where(event.TypeEQ(metadatarepo.IdentityRekeyed)).OnlyX(ctx)
		var delta struct{ From, To string }
		if err := json.Unmarshal(rekey.Data, &delta); err != nil || delta.From != fmt.Sprint(to) || delta.To != delta.From {
			t.Fatalf("re-key event: %s, %v", rekey.Data, err)
		}
		if ref("1").State != "merged" || ref("2").State != "merged" || ref("3").State != "active" {
			t.Fatal("external identity chain was lost")
		}
		missing = true
		doRefresh(to, refresh.OutcomeNotFound)
		if ref("1").State != "deleted" || ref("3").State != "deleted" {
			t.Fatal("confirmed deletion did not retire the identifiers")
		}
		missing, target = false, "4"
		input := metadata.RelinkRequest{Kind: "movie", From: "3", To: "4"}
		preview, err := worker.RelinkMetadata(ctx, input)
		if err != nil || preview.Applied || preview.Blocked {
			t.Fatalf("re-link preview: %+v, %v", preview, err)
		}
		input.Preview = preview.Preview
		applied, err := worker.RelinkMetadata(ctx, input)
		if err != nil || !applied.Applied || ref("4").State != "active" {
			t.Fatalf("re-link apply: %+v, %v", applied, err)
		}
	})
}
