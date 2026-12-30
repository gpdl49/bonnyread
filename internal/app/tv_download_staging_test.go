package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"

	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/extract"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent/qbtest"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// tvTorrentCompleted drives a TV torrent to a settled completion whose
// payload directory holds files.
func tvTorrentCompleted(t *testing.T, database store.DatabaseConfig, files map[string][]byte, before func(*App)) (*tvWorkerFixture, string) {
	f := newTVWorkerServices(newTVImportFixture(t, database))
	fake := qbtest.New(f.app.downloadDir, qbittorrent.Cookie)
	t.Cleanup(fake.Close)
	configureFakeTorrent(t, f.app, fake)
	if before != nil {
		before(f.app)
	}
	ctx := f.Context()
	release := model.Release{Protocol: model.ProtocolTorrent, ID: managed.ManagedResultID(f.indexerID, strings.Repeat("c", 64)),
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
	f.must(f.work(f.startTorrent(workflow.TVSubmitAction, claim.Target)))
	f.must(f.work(f.startTorrent(workflow.TVObserveAction, claim.Target)))
	dir := filepath.Join(f.app.downloadDir, qbittorrent.Category, f.row.ID)
	f.must(os.MkdirAll(dir, 0700))
	for name, data := range files {
		f.must(os.WriteFile(filepath.Join(dir, name), data, 0600))
	}
	fake.SetContentPath(dir)
	fake.SetState("uploading", 1, 0)
	f.must(f.work(f.startTorrent(workflow.TVObserveAction, claim.Target)))
	return f, claim.Target
}

// TestTVTorrentArchiveIsExtractedBeforeTheJournal extracts a TV torrent's
// archive into staging and journals the import from there (DLD-068–DLD-070).
func TestTVTorrentArchiveIsExtractedBeforeTheJournal(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		archive := zipOf(t, map[string][]byte{tvImportFile: []byte(tvImportContent)})
		f, target := tvTorrentCompleted(t, database, map[string][]byte{"episode.zip": archive}, nil)
		row := f.want(download.PhaseExtracting, downloads.DetailExtracting)
		if row.OutputPath != filepath.Join(f.app.downloadDir, qbittorrent.Category, row.ID) {
			t.Fatalf("output path = %q", row.OutputPath)
		}
		f.must(f.work(f.startTorrent(downloads.ExtractAction, target)))
		row = f.want(download.PhaseImporting, downloads.DetailExtracted)
		if row.SourcePath != extract.StagingDirName+"/"+row.ID+"/"+tvImportFile || row.LibraryPath != "shows/tvdb-101/Season 1/"+tvImportName {
			t.Fatalf("journal = %+v", row)
		}
		f.wantLibraryUntouched()
	})
}

// TestTVTorrentProcessingHoldReleasesToTheJournal holds a TV payload for an
// external tool and journals the processed copy once it is ready
// (DLD-076–DLD-079).
func TestTVTorrentProcessingHoldReleasesToTheJournal(t *testing.T) {
	f, target := tvTorrentCompleted(t, store.DatabaseConfig{}, map[string][]byte{tvImportFile: []byte(tvImportContent)}, func(app *App) {
		kinds := []gen.ProcessingRuleScopeMediaKinds{gen.ProcessingKindTV}
		if _, err := app.ReplaceProcessingRules(t.Context(), gen.ProcessingRules{Items: []gen.ProcessingRule{{Id: "tv", Name: "TV",
			Enabled: true, TimeoutSeconds: 3600, OnTimeout: "import_blocked", OnFailed: "import_blocked",
			Scope: &gen.ProcessingRuleScope{MediaKinds: &kinds}}}}); err != nil {
			t.Fatal(err)
		}
	})
	f.want(download.PhaseDownloading, downloads.DetailProcessingStage)
	f.must(f.work(f.startTorrent(downloads.ExtractAction, target)))
	row := f.want(download.PhaseProcessing, "processing_requested")
	if len(row.ProcessingFiles) != 1 || row.ProcessingFiles[0].Path != tvImportFile {
		t.Fatalf("held files = %+v", row.ProcessingFiles)
	}
	manual := gen.ProcessingManualImport
	if _, err := f.app.ResolveDownloadProcessing(ownerContext(t), row.ID, gen.ProcessingCallback{Manual: &manual}); err != nil {
		t.Fatal(err)
	}
	f.must(f.work(f.startTorrent(downloads.ProcessingResumeAction, target)))
	row = f.want(download.PhaseImporting, "processing_released")
	if row.SourcePath != extract.StagingDirName+"/"+row.ID+"/"+tvImportFile {
		t.Fatalf("journal source = %q", row.SourcePath)
	}
}
