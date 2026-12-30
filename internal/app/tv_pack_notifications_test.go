package app

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	"github.com/gpdl49/bonnyread/internal/platform/notify"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/event"
)

func downloadNotices(t *testing.T, catalog *ent.Client, id, kind string) []contract.Source {
	t.Helper()
	var notices []contract.Source
	rows := catalog.Event.Query().Where(event.TopicEQ("notifications"), event.TypeEQ(kind)).Order(event.ByID()).AllX(t.Context())
	for _, row := range rows {
		var source contract.Source
		var data struct {
			DownloadID string `json:"downloadId"`
		}
		if err := json.Unmarshal(row.Data, &source); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(source.Data, &data); err != nil {
			t.Fatal(err)
		}
		if data.DownloadID == id {
			notices = append(notices, source)
		}
	}
	return notices
}

func wantDownloadNotice(t *testing.T, catalog *ent.Client, id, kind string, phrases ...string) contract.Source {
	t.Helper()
	notices := downloadNotices(t, catalog, id, kind)
	if len(notices) != 1 {
		t.Fatalf("%s events for download: got %d, want 1", kind, len(notices))
	}
	rendered, err := notify.Render(notify.DefaultTemplate(kind), contract.NewEnvelope(kind, contract.Instance{}, notices[0], time.Now()))
	if err != nil {
		t.Fatal(err)
	}
	for _, phrase := range phrases {
		if !strings.Contains(rendered.Text, phrase) || !strings.Contains(rendered.HTML, phrase) {
			t.Errorf("%s notification is missing %q: %s", kind, phrase, rendered.Text)
		}
	}
	return notices[0]
}

func TestTVPackBlockNotificationRetry(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f, ctx := readyPackFixture(t, database, 4)
		db := f.app.store.Catalog
		jobID := queueImportPack(t, f.app, ctx, f.pack.ID)
		importer := tv.NewPackImportWorker(f.app.tvPacks)
		runImport := func() {
			t.Helper()
			f.must(importer.Work(f.workCtx, startPackImport(t, f.app.store, jobID, f.pack.ID)))
		}
		retry := func() {
			t.Helper()
			web := f.http()
			web.expect(f.retryPack(web, f.currentPack().Version, web.owner), http.StatusAccepted, "")
			submission := f.startPack(f.packRecoveryJobs()[0].ID)
			f.must(json.Unmarshal(submission.EncodedArgs, &submission.Args))
			f.must(tv.NewPackWorker(f.app.tvPacks).Work(f.workCtx, submission))
			jobID = f.packRecoveryJobs()[0].ID
		}

		runImport()
		if row := f.currentPack(); row.Phase != download.PhaseImportBlocked || row.Detail != "PartialSeason" {
			t.Fatalf("expected a missing episode block, got %s/%s", row.Phase, row.Detail)
		}
		const missing = "The pack is missing one or more required episodes."
		source := wantDownloadNotice(t, db, f.pack.ID, contract.ManualInteraction, "Season 1", "retry fail ignore",
			"Episode 2: Not imported. "+missing, "Episode 3: Not imported. "+missing, "Episode 4: Not imported. "+missing)
		var data struct {
			ReasonCode string   `json:"reasonCode"`
			Actions    []string `json:"actions"`
		}
		f.must(json.Unmarshal(source.Data, &data))
		if data.ReasonCode != "PartialSeason" || !slices.Equal(data.Actions, []string{"retry", "fail", "ignore"}) {
			t.Fatalf("reason/actions = %+v", data)
		}
		retry()
		runImport()
		wantDownloadNotice(t, db, f.pack.ID, contract.ManualInteraction)

		f.must(os.Remove(filepath.Join(f.storage(), packFirst)))
		f.finish("Harbor.Signal.S01E01E02.mkv")
		retry()
		runImport()
		second := f.currentPack()
		if second.Phase != download.PhaseImportBlocked || second.Detail != "AmbiguousMatch" {
			t.Fatalf("expected a different block, got %s/%s", second.Phase, second.Detail)
		}
		notices := downloadNotices(t, db, f.pack.ID, contract.ManualInteraction)
		if len(notices) != 2 || !strings.Contains(string(notices[1].Data), `"reasonCode":"AmbiguousMatch"`) {
			t.Fatalf("expected one additional event for the new reason, got %d notices", len(notices))
		}
	})
}

func wantPackRefreshPath(t *testing.T, ctx context.Context, catalog *ent.Client, id, folder string) {
	t.Helper()
	source := wantDownloadNotice(t, catalog, id, contract.FileImported, "Season 1",
		"Episode 2: Imported", "Episode 3: Imported", "Episode 4: Imported")
	event := contract.NewEnvelope(contract.FileImported, contract.Instance{}, source, time.Now())
	paths, err := notify.RefreshPaths(ctx, catalog, event)
	if err != nil || !slices.Equal(paths, []contract.RefreshPath{{Path: filepath.ToSlash(folder), Folder: true}}) {
		t.Fatalf("refresh paths = %+v, %v, want %s", paths, err, folder)
	}
	if got := downloadNotices(t, catalog, id, contract.DownloadImported); len(got) != 0 {
		t.Fatalf("pack import also published %d download.imported events", len(got))
	}
}
