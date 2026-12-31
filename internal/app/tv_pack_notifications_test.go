package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	"github.com/gpdl49/bonnyread/internal/platform/notify"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/event"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/notificationdelivery"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/notificationtarget"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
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
	notices := slices.DeleteFunc(downloadNotices(t, catalog, id, kind), func(source contract.Source) bool { return source.RefreshOnly })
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

		f.finish("Harbor.Signal.S01E02.mkv")
		f.finish("Harbor.Signal.S01E02.1080p.mkv")
		retry()
		runImport()
		second := f.currentPack()
		if second.Phase != download.PhaseImportBlocked || second.Detail != "AmbiguousMatch" {
			t.Fatalf("expected a different block, got %s/%s", second.Phase, second.Detail)
		}
		notices := downloadNotices(t, db, f.pack.ID, contract.ManualInteraction)
		if len(notices) != 2 {
			t.Fatalf("expected one additional event for the new reason, got %d notices", len(notices))
		}
		f.must(json.Unmarshal(notices[1].Data, &data))
		if data.ReasonCode != "AmbiguousMatch" {
			t.Fatalf("the additional event has reason %q", data.ReasonCode)
		}
	})
}

func wantPackRefreshPath(t *testing.T, catalog *ent.Client, id, folder string) {
	t.Helper()
	source := wantDownloadNotice(t, catalog, id, contract.FileImported, "Season 1",
		"Episode 2: Imported", "Episode 3: Imported", "Episode 4: Imported")
	wantSeriesRefresh(t, catalog, source, folder)
	if got := downloadNotices(t, catalog, id, contract.DownloadImported); len(got) != 0 {
		t.Fatalf("pack import also published %d download.imported events", len(got))
	}
}

func wantSeriesRefresh(t *testing.T, catalog *ent.Client, source contract.Source, folder string) {
	t.Helper()
	event := contract.NewEnvelope(contract.FileImported, contract.Instance{}, source, time.Now())
	paths, err := notify.RefreshPaths(t.Context(), catalog, event)
	if err != nil || !slices.Equal(paths, []contract.RefreshPath{{Path: filepath.ToSlash(folder), Folder: true}}) {
		t.Fatalf("refresh paths = %+v, %v, want %s", paths, err, folder)
	}
}

func TestTVPackRefreshesRecordedEpisodes(t *testing.T) {
	for _, disposition := range []string{"complete", "fail", "ignore before recovery"} {
		t.Run(disposition, func(t *testing.T) {
			checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
				f, ctx := readyPackFixture(t, database, 4, notify.Queue)
				db := f.app.store.Catalog
				f.finish("Harbor.Signal.S01E02.mkv")
				f.finish("Harbor.Signal.S01E03.mkv")
				f.finish(packLast)
				jobID := queueImportPack(t, f.app, ctx, f.pack.ID)
				work, journal := f.planPackImport(jobID)
				if len(journal) != 3 {
					t.Fatalf("pack journal = %v, want three files", journal)
				}
				folder := filepath.ToSlash(filepath.Join(f.library, f.pack.Edges.TvPack.PlacementPath))
				deliveries := newPackDeliveryFixture(f, folder)

				for _, op := range journal[:2] {
					f.must(work.Apply(f.workCtx, op.ID, false))
					f.must(work.Apply(f.workCtx, op.ID, true))
				}
				if got := downloadNotices(t, db, f.pack.ID, contract.FileImported); len(got) != 0 {
					t.Fatalf("recording two journal entries queued %d premature refreshes", len(got))
				}
				f.setJob(jobID, rivertype.JobStateDiscarded)
				web := f.http()

				if disposition == "ignore before recovery" {
					row := f.currentPack()
					web.expect(web.call(http.MethodPost, "/api/v1/downloads/"+row.ID+"/ignore",
						fmt.Sprintf(`{"version":%d}`, row.Version), web.owner), http.StatusOK, "")
					deliveries.wait(f, 1, 0)
				} else {
					f.must(f.recoverImports())
					f.must(f.recoverImports())
					row := f.currentPack()
					if row.Phase != download.PhaseImportBlocked || row.Detail != tv.ImportRetriesExhausted {
						t.Fatalf("recovery left the pack in %s (%s)", row.Phase, row.Detail)
					}
					wantDownloadNotice(t, db, row.ID, contract.ManualInteraction,
						"Episode 2: Imported", "Episode 3: Imported", "Episode 4: Not imported")
					deliveries.wait(f, 1, 1)
					if disposition == "fail" {
						web.expect(web.call(http.MethodPost, "/api/v1/downloads/"+row.ID+"/fail",
							fmt.Sprintf(`{"version":%d,"blocklist":false,"search":false}`, row.Version), web.owner), http.StatusOK, "")
						wantDownloadNotice(t, db, row.ID, contract.DownloadFailed, "Episode 2: Imported", "Episode 3: Imported")
						deliveries.wait(f, 1, 2)
					} else {
						web.expect(f.retryPack(web, row.Version, web.owner), http.StatusAccepted, "")
						runTVAutomationJob(f, f.packRecoveryJobs()[0].ID, tv.NewPackWorker(f.app.tvPacks))
						importJob := startPackImport(t, f.app.store, f.packRecoveryJobs()[0].ID, f.pack.ID)
						f.must(tv.NewPackImportWorker(f.app.tvPacks).Work(f.workCtx, importJob))
						wantPackRefreshPath(t, db, f.pack.ID, folder)
						deliveries.wait(f, 2, 2)
					}
				}

				notices := downloadNotices(t, db, f.pack.ID, contract.FileImported)
				want := 1
				if disposition == "complete" {
					want = 2
				}
				if len(notices) != want || !notices[0].RefreshOnly {
					t.Fatalf("import events = %d, want %d starting with a refresh-only event", len(notices), want)
				}
				wantSeriesRefresh(t, db, notices[0], folder)
			})
		})
	}
}

type packDeliveryFixture struct {
	refreshes, messages atomic.Int32
}

func newPackDeliveryFixture(f *tvWorkerFixture, folder string) *packDeliveryFixture {
	f.Helper()
	fixture := new(packDeliveryFixture)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/Library/Media/Updated":
			var data struct {
				Updates []struct{ Path, UpdateType string }
			}
			err := json.NewDecoder(r.Body).Decode(&data)
			if err != nil || len(data.Updates) != 1 || data.Updates[0].Path != folder || data.Updates[0].UpdateType != "Modified" {
				f.Errorf("refresh payload = %+v, %v", data, err)
			}
			fixture.refreshes.Add(1)
		case "/webhook":
			fixture.messages.Add(1)
		default:
			f.Errorf("unexpected delivery path: %s", r.URL.Path)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	f.Cleanup(server.Close)
	ctx, db := f.Context(), f.app.store.Catalog
	db.NotificationTarget.Create().SetID("pack-refresh").SetName("Pack server").SetImpl(notificationtarget.ImplJellyfin).
		SetUrls([]string{server.URL}).SetScriptArgs([]string{}).SetAccessToken("fixture").ExecX(ctx)
	db.NotificationTarget.Create().SetID("pack-message").SetName("Pack notices").SetImpl(notificationtarget.ImplWebhook).
		SetUrls([]string{server.URL + "/webhook"}).SetScriptArgs([]string{}).SetSigningSecret("fixture-hook").ExecX(ctx)
	db.NotificationSubscription.Create().SetTargetID("pack-refresh").SetEventPattern("file.*").SetFilter(contract.Filter{}).ExecX(ctx)
	db.NotificationSubscription.Create().SetTargetID("pack-message").SetEventPattern("*").SetFilter(contract.Filter{}).ExecX(ctx)
	return fixture
}

func (delivery *packDeliveryFixture) wait(f *tvWorkerFixture, refreshes, messages int32) {
	f.Helper()
	ctx, s := f.Context(), f.app.store
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
		// The test exercises the real route and workers without waiting for
		// the full refresh debounce after every separately committed event.
		jobs, err := s.Queue.JobList(ctx, river.NewJobListParams().Kinds("notify.deliver").States(rivertype.JobStateScheduled))
		f.must(err)
		for _, job := range jobs.Jobs {
			_, err := s.Queue.JobRetry(ctx, job.ID)
			f.must(err)
		}
		sent := s.Catalog.NotificationDelivery.Query().Where(notificationdelivery.StatusEQ(notificationdelivery.StatusSent)).CountX(ctx)
		if sent >= int(refreshes+messages) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if gotRefreshes, gotMessages := delivery.refreshes.Load(), delivery.messages.Load(); gotRefreshes != refreshes || gotMessages != messages {
		f.Fatalf("sent %d refreshes and %d messages, want %d and %d", gotRefreshes, gotMessages, refreshes, messages)
	}
}
