package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"

	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent/qbtest"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// startTorrent claims a queued TV job for a torrent download, as River does.
func (f *tvWorkerFixture) startTorrent(action, target string) attempt {
	f.Helper()
	ctx, queue := f.Context(), f.app.store.Queue
	var queuedID int64
	f.must(f.app.store.Transact(ctx, func(tx *store.Tx) error {
		queued, err := f.app.enqueue(ctx, tx, workflow.Args{Action: action, Target: f.row.ID, Owner: "fixture-owner", TorrentTarget: target}, 0)
		if err == nil {
			queuedID = queued.ID
		}
		return err
	}))
	_, err := f.app.store.State.DB.ExecContext(ctx, fmt.Sprintf(
		"UPDATE river_job SET state = 'running', attempt = attempt + 1, attempted_at = CURRENT_TIMESTAMP WHERE id = %d", queuedID))
	f.must(err)
	running, err := queue.JobGet(ctx, queuedID)
	f.must(err)
	job := &river.Job[workflow.Args]{JobRow: running}
	f.must(json.Unmarshal(running.EncodedArgs, &job.Args))
	fence, err := f.app.store.Claim(ctx, workSubject(job.Args), running)
	f.must(err)
	return attempt{app: f.app, job: job, fence: fence}
}

// TestTVTorrentDownloadToJournaledImport routes a TV torrent through the
// selected torrent client (DLD-023) and the per-target import path (EVL-090).
func TestTVTorrentDownloadToJournaledImport(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f := newTVWorkerServices(newTVImportFixture(t, database))
		fake := qbtest.New(f.app.downloadDir, qbittorrent.Cookie)
		t.Cleanup(fake.Close)
		configureFakeTorrent(t, f.app, fake)
		ctx := f.Context()

		release := model.Release{Protocol: model.ProtocolTorrent, ID: managed.ManagedResultID(f.indexerID, strings.Repeat("b", 64)),
			Title: tvImportRelease, NZBURL: "magnet:?xt=urn:btih:" + qbtest.Hash}
		var claim tvcatalog.TVTorrentClaim
		f.must(f.app.store.Transact(ctx, func(tx *store.Tx) error {
			var err error
			if claim, err = f.app.tvSearch().TorrentClaim(ctx, tx.Catalog, release); err != nil {
				return err
			}
			f.row, _, err = tvcatalog.ClaimTVTorrentGrab(ctx, tx, f.slot.ID, release, claim)
			return err
		}))
		if f.row.TorrentTarget != claim.Target || f.row.SeedObligation == nil {
			t.Fatalf("claimed TV torrent = %+v", f.row)
		}
		f.must(f.work(f.startTorrent(workflow.TVSubmitAction, claim.Target)))
		// qBittorrent does not return the hash of a magnet add; the first
		// observation learns it by marker.
		if row := f.want(download.PhaseDownloading, "add_acknowledged"); !row.AddIntent {
			t.Fatalf("acknowledged TV torrent = %+v", row)
		}
		if add := fake.LastAdd(); add.SavePath != filepath.Join(f.app.downloadDir, qbittorrent.Category, f.row.ID) || add.Category != qbittorrent.Category {
			t.Fatalf("add = %+v", add)
		}
		f.must(f.work(f.startTorrent(workflow.TVObserveAction, claim.Target)))
		if row := f.want(download.PhaseDownloading, "torrent_pending"); row.ClientID != qbtest.Hash || row.Retention != download.RetentionActive {
			t.Fatalf("observed TV torrent = %+v", row)
		}

		dir := filepath.Join(f.app.downloadDir, qbittorrent.Category, f.row.ID)
		f.must(os.MkdirAll(dir, 0700))
		f.must(os.WriteFile(filepath.Join(dir, tvImportFile), []byte(tvImportContent), 0600))
		fake.SetContentPath(dir)
		fake.SetState("uploading", 1, 0)
		observe := f.startTorrent(workflow.TVObserveAction, claim.Target)
		f.app.store.Catalog.TorrentClient.UpdateOneID(torrenttransport.MovieClientID).SetURL("http://127.0.0.1:1").ExecX(ctx)
		for range 3 {
			if got := requirePackSnooze(t, f.work(observe)).Duration; got != time.Minute {
				t.Fatalf("target check snoozed for %s", got)
			}
		}
		f.want(download.PhaseDownloading, downloads.DetailClientTargetChanged)
		assertClientTargetEvents(t, f.app, f.row.ID, 1)
		f.app.store.Catalog.TorrentClient.UpdateOneID(torrenttransport.MovieClientID).SetURL(fake.URL).ExecX(ctx)
		f.must(f.work(observe))
		row := f.want(download.PhaseImporting, "torrent_complete")
		if row.LibraryPath != "shows/tvdb-101/Season 1/"+tvImportName || row.SourcePath != qbittorrent.Category+"/"+row.ID+"/"+tvImportFile {
			t.Fatalf("journal = %+v", row)
		}
		f.wantLibraryUntouched()
		f.run(workflow.TVImportAction)
		f.want(download.PhaseImported, "library_file_recorded")
		if _, adds, _ := fake.Counts(); adds != 1 {
			t.Fatalf("adds = %d", adds)
		}
	})
}

// TestTVTorrentClaimNeedsClient refuses a TV torrent without a torrent
// client.
func TestTVTorrentClaimNeedsClient(t *testing.T) {
	f := newTVWorkerServices(newTVImportFixture(t, store.DatabaseConfig{}))
	release := model.Release{Protocol: model.ProtocolTorrent, ID: managed.ManagedResultID(f.indexerID, strings.Repeat("c", 64)),
		Title: tvImportRelease, NZBURL: "magnet:?xt=urn:btih:" + qbtest.Hash}
	err := f.app.store.Transact(f.Context(), func(tx *store.Tx) error {
		_, err := f.app.tvSearch().TorrentClaim(f.Context(), tx.Catalog, release)
		return err
	})
	if err != errTorrentNotConfigured {
		t.Fatalf("claim without a torrent client = %v", err)
	}
}
