package app

import (
	"context"
	"errors"
	"net/url"
	"testing"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/grabdecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexerdiscoveredrelease"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexersearch"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexersession"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexerstate"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/ircchannel"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pendinggrab"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/schedule"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func TestIndexerDeletionClearsOwnedDataAndDrainsJobs(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		ctx := t.Context()
		cfg := indexerTestConfig(t)
		cfg.Database = database
		app := openTestApp(t, cfg)
		catalog := app.store.Catalog
		enabled := true
		resource, tag, err := app.CreateIndexer(ctx, gen.IndexerCreate{
			Name: "Deleted tracker", Driver: "torznab", BaseUrl: "http://127.0.0.1:1", EnableRss: &enabled,
		})
		if err != nil {
			t.Fatal(err)
		}
		id := resource.Id.String()
		row := catalog.Indexer.GetX(ctx, id)
		now := time.Now().UTC()
		release := model.IndexerRelease{Title: "Synthetic.release", Protocol: model.ProtocolTorrent}
		state := catalog.IndexerState.Query().Where(indexerstate.IndexerIDEQ(id)).OnlyX(ctx)
		state.Update().SetRssGUID("last-guid").SaveX(ctx)
		session := catalog.IndexerSession.Create().SetIndexerID(id).SetFingerprint("fixture").SaveX(ctx)
		search := catalog.IndexerSearch.Create().SetIndexerID(id).SetSearchID("fixture-search").
			SetReleases([]model.Release{{Title: release.Title}}).SetOutcome(model.Outcome{}).SetExpiresAt(now.Add(time.Hour)).SaveX(ctx)
		feed := catalog.IndexerDiscoveredRelease.Create().SetIndexerID(id).SetReleaseKey("feed").SetRelease(release).SaveX(ctx)
		announce := catalog.IndexerDiscoveredRelease.Create().SetIndexerID(id).SetReleaseKey("irc").SetRelease(release).SaveX(ctx)
		network := catalog.IrcNetwork.Create().SetID("irc-fixture").SetName("Fixture").SetServer("127.0.0.1").SetNick("test").SaveX(ctx)
		channel := catalog.IrcChannel.Create().SetNetworkID(network.ID).SetName("#fixture").SetIndexerID(id).SaveX(ctx)
		scheduleID := managed.RSSScheduleKey(id)
		catalog.Schedule.GetX(ctx, scheduleID)

		item := newTestMovie(t, app.store, moviecatalog.MovieInput{Title: "Synthetic release", Year: 2026})
		hold := catalog.PendingGrab.Create().SetIndexerID(id).SetReleaseKey("held").SetRelease(release).SetTitle(release.Title).
			SetItemID(item.ID).SetSlot("movie").SetSource(pendinggrab.SourceRss).SetReason(pendinggrab.ReasonDelay).
			SetDueAt(now.Add(time.Hour)).SetWindowStart(now).SetFirstSeenAt(now).SaveX(ctx)
		obligation := model.SeedObligation{Source: "indexer", Mode: "both", MinRatio: 2, MinSeconds: 86400}
		torrent := catalog.Download.Create().SetID("fixture-torrent").SetReleaseID("fixture-release").
			SetReleaseTitle(release.Title).SetNzbURL("magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567").
			SetIndexerID(id).SetPhase(download.PhaseImported).SetRetention(download.RetentionSeeding).
			SetClientID("synthetic-torrent").SetSeedObligation(&obligation).SaveX(ctx)
		history := catalog.GrabDecision.Create().SetIndexerID(id).SetItemID(item.ID).SetSlot("movie").SetSlotVersion(1).
			SetReleaseKey("grabbed").SetTitle(release.Title).SetProtocol("torrent").SetSource(grabdecision.SourceRss).
			SetVerdict(grabdecision.VerdictGrabbed).SetCodes([]string{}).SetFindings([]model.EvaluationFinding{}).
			SetDownloadID(torrent.ID).SaveX(ctx)

		var jobs []int64
		for _, args := range []river.JobArgs{
			managed.IndexerCapsArgs{ID: id, Version: row.Version},
			managed.IndexerRSSArgs{ID: id},
			managed.IndexerEvaluateArgs{IDs: []int{feed.ID}, Links: map[string]string{"fixture": "https://unused.invalid/feed"}},
			managed.IndexerEvaluateArgs{IDs: []int{announce.ID}},
		} {
			job, err := app.store.Queue.Insert(ctx, args, nil)
			if err != nil {
				t.Fatal(err)
			}
			jobs = append(jobs, job.Job.ID)
		}
		query := url.Values{"q": {"fixture"}}
		_, err = app.managed.QueryMemo(ctx, row, query, 0, 25, now, func() (acquisition.Page, error) {
			return acquisition.Page{Count: 1}, nil
		})
		if err != nil {
			t.Fatal(err)
		}

		publish := app.store.OnPublish
		publishFailure := errors.New("synthetic publish failure")
		app.store.OnPublish = func(ctx context.Context, tx *store.Tx, event *ent.Event) error {
			if event.Type == "indexer.changed" {
				return publishFailure
			}
			return publish(ctx, tx, event)
		}
		err = app.DeleteIndexer(ctx, id, tag)
		app.store.OnPublish = publish
		if !errors.Is(err, publishFailure) {
			t.Fatalf("deletion with failing publish: %v", err)
		}
		catalog.Indexer.GetX(ctx, id)
		catalog.IndexerState.GetX(ctx, state.ID)
		catalog.IndexerSession.GetX(ctx, session.ID)
		catalog.Schedule.GetX(ctx, scheduleID)
		catalog.IndexerSearch.GetX(ctx, search.ID)
		catalog.IndexerDiscoveredRelease.GetX(ctx, feed.ID)
		catalog.IndexerDiscoveredRelease.GetX(ctx, announce.ID)
		catalog.IrcChannel.GetX(ctx, channel.ID)
		catalog.PendingGrab.GetX(ctx, hold.ID)

		if err := app.DeleteIndexer(ctx, id, tag); err != nil {
			t.Fatal(err)
		}
		for _, check := range []struct {
			name    string
			remains bool
		}{
			{"state", catalog.IndexerState.Query().Where(indexerstate.IDEQ(state.ID)).ExistX(ctx)},
			{"session", catalog.IndexerSession.Query().Where(indexersession.IDEQ(session.ID)).ExistX(ctx)},
			{"schedule", catalog.Schedule.Query().Where(schedule.IDEQ(scheduleID)).ExistX(ctx)},
			{"feed and IRC memory", catalog.IndexerDiscoveredRelease.Query().Where(indexerdiscoveredrelease.IDIn(feed.ID, announce.ID)).ExistX(ctx)},
			{"search results", catalog.IndexerSearch.Query().Where(indexersearch.IDEQ(search.ID)).ExistX(ctx)},
			{"queued grab candidate", catalog.PendingGrab.Query().Where(pendinggrab.IDEQ(hold.ID)).ExistX(ctx)},
			{"IRC channel", catalog.IrcChannel.Query().Where(ircchannel.IDEQ(channel.ID)).ExistX(ctx)},
		} {
			if check.remains {
				t.Errorf("%s remains after deletion", check.name)
			}
		}
		if _, err := catalog.Indexer.Get(ctx, id); !ent.IsNotFound(err) {
			t.Fatalf("indexer after deletion: %v", err)
		}
		if got := catalog.Download.GetX(ctx, torrent.ID); got.IndexerID == nil || *got.IndexerID != id ||
			got.Retention != download.RetentionSeeding || got.SeedObligation == nil || *got.SeedObligation != obligation {
			t.Fatal("download lost its tracker reference or seeding obligation")
		}
		if got := catalog.GrabDecision.GetX(ctx, history.ID); got.IndexerID != id || got.DownloadID == nil || *got.DownloadID != torrent.ID {
			t.Fatal("grab history lost the tracker or download reference")
		}
		catalog.IrcNetwork.GetX(ctx, network.ID)
		_, err = app.managed.QueryMemo(ctx, row, query, 0, 25, now, func() (acquisition.Page, error) {
			return acquisition.Page{}, managed.ErrIndexerChanged
		})
		if !errors.Is(err, managed.ErrIndexerChanged) {
			t.Fatal("the deleted indexer's query memo returned cached results")
		}

		if err := app.store.Queue.Start(ctx); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := app.store.Queue.StopAndCancel(ctx); err != nil {
				t.Error(err)
			}
		})
		deadline := time.Now().Add(15 * time.Second)
		for _, id := range jobs {
			for {
				job, err := app.store.Queue.JobGet(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				if job.State == rivertype.JobStateCompleted && job.Attempt == 1 {
					break
				}
				if len(job.Errors) != 0 || job.Attempt > 1 || time.Now().After(deadline) {
					t.Fatalf("job %s ended in %s after %d attempts (%d errors)", job.Kind, job.State, job.Attempt, len(job.Errors))
				}
				time.Sleep(50 * time.Millisecond)
			}
		}
	})
}
