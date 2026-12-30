package app

import (
	"context"
	"errors"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/library/scanning"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	libraryscan "github.com/gpdl49/bonnyread/internal/domain/library/scan"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/subtitle"
)

type catalogSubtitleProber func(context.Context, string) (libraryscan.MediaInfo, error)

func (probe catalogSubtitleProber) Probe(ctx context.Context, name string) (libraryscan.MediaInfo, error) {
	return probe(ctx, name)
}

func TestCatalogSubtitleRescan(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		ctx := t.Context()
		f, _, journal := journaledTVFixture(t, database)
		catalog := f.app.store.Catalog
		destination := f.destination(journal)
		track := libraryscan.SubtitleStream{Index: 5, Codec: "ass", Language: "jpn", HearingImpaired: true}
		probed := libraryscan.MediaInfo{SubtitleStreams: []libraryscan.SubtitleStream{track}}
		probeErr := errors.New("synthetic probe failure")
		probes := 0
		f.app.scans.SetProber(catalogSubtitleProber(func(_ context.Context, name string) (libraryscan.MediaInfo, error) {
			probes++
			if name != destination {
				t.Fatalf("unexpected probe of %s", name)
			}
			return probed, probeErr
		}))
		f.app.scans.SetImportProber(unreadableProber{})
		f.run(workflow.TVImportAction)
		f.want(download.PhaseImported, "library_file_recorded")
		file := catalog.CatalogFile.Query().OnlyX(ctx)
		if file.SubtitleProbeKey != nil || catalog.Subtitle.Query().ExistX(ctx) {
			t.Fatal("a failed import probe recorded partial data")
		}

		// The decoy has no canonical item link.
		decoyPath := "decoy/decoy.mkv"
		f.must(os.MkdirAll(filepath.Join(f.library, "decoy"), 0700))
		f.must(os.WriteFile(filepath.Join(f.library, decoyPath), []byte("decoy"), 0600))
		catalog.CatalogFile.Create().SetRootFolderID(file.RootFolderID).SetPath(decoyPath).SetSizeBytes(5).
			SetTitleSlotID(*file.TitleSlotID).ExecX(ctx)

		folder := filepath.Dir(destination)
		subs := filepath.Join(folder, "Subs")
		f.must(os.MkdirAll(subs, 0700))
		sidecar := filepath.Join(subs, strings.TrimSuffix(filepath.Base(destination), filepath.Ext(destination))+".es.hi.forced.ass")
		f.must(os.WriteFile(sidecar, []byte("synthetic sidecar"), 0600))
		// Equal stems select no owner. Once the ambiguity disappears a
		// subsequent scan can safely index the sidecar.
		ambiguous := strings.TrimSuffix(destination, filepath.Ext(destination)) + ".avi"
		f.must(os.WriteFile(ambiguous, []byte("other video"), 0600))
		full := scanning.Args{RootID: file.RootFolderID, Mode: string(libraryscan.ModeFull), Trigger: scanning.TriggerManual}
		probeErr = nil
		f.must(f.app.scanService().Run(ctx, full))
		embedded := catalog.Subtitle.Query().Where(subtitle.OriginEQ(subtitle.OriginEmbedded)).OnlyX(ctx)
		if embedded.MediaFileID != file.ID || embedded.Language != "jpn" || !embedded.Hi || catalog.CatalogExtraFile.Query().ExistX(ctx) {
			t.Fatalf("unexpected first scan: %+v", embedded)
		}
		f.must(os.Remove(ambiguous))
		f.must(f.app.scanService().Run(ctx, full))
		external := catalog.Subtitle.Query().Where(subtitle.OriginEQ(subtitle.OriginExternal)).OnlyX(ctx)
		if probes != 2 || external.MediaFileID != file.ID || external.Format != "ass" || external.Language != "es" || !external.Hi || !external.Forced {
			t.Fatalf("sidecar on replay (%d probes): %+v", probes, external)
		}

		// A change with an unsuccessful probe retains existing tracks and
		// remains eligible on the next pass. A successful empty result
		// clears embedded tracks and gets cached.
		f.must(os.WriteFile(destination, []byte("changed synthetic video"), 0600))
		probed = libraryscan.MediaInfo{}
		probeErr = errors.New("synthetic rescan probe failure")
		light := full
		light.Mode = string(libraryscan.ModeLight)
		f.must(f.app.scanService().Run(ctx, light))
		if got := catalog.Subtitle.GetX(ctx, embedded.ID); got.MediaFileID != file.ID {
			t.Fatalf("failed rescan changed the embedded track: %+v", got)
		}
		probeErr = nil
		f.must(f.app.scanService().Run(ctx, light))
		f.must(f.app.scanService().Run(ctx, light))
		// The changed file is also probed once to re-derive its quality
		// (IMP-079 item 2), so three subtitle probes and one quality probe.
		if rows := catalog.Subtitle.Query().AllX(ctx); len(rows) != 1 || rows[0].ID != external.ID || probes != 5 {
			t.Fatalf("empty rescan after failure: %d probes, %+v", probes, rows)
		}

		f.must(os.Remove(sidecar))
		f.must(f.app.scanService().Run(ctx, full))
		if catalog.Subtitle.Query().ExistX(ctx) || catalog.CatalogExtraFile.Query().ExistX(ctx) {
			t.Fatal("sidecar removal did not cascade correctly")
		}
	})
}

func TestTVSubtitleScanLeavesRootFoldersResponsive(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f, _, _ := journaledTVFixture(t, database)
		f.app.scans.SetProber(nil)
		f.app.scans.SetImportProber(unreadableProber{})
		f.run(workflow.TVImportAction)
		f.want(download.PhaseImported, "library_file_recorded")
		movies := filepath.Join(filepath.Dir(f.library), "another-movie-root")
		f.must(os.Mkdir(movies, 0700))

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		paused, release := make(chan struct{}), make(chan struct{})
		f.app.scans.SetProber(catalogSubtitleProber(func(ctx context.Context, _ string) (libraryscan.MediaInfo, error) {
			close(paused)
			select {
			case <-release:
				return libraryscan.MediaInfo{}, nil
			case <-ctx.Done():
				return libraryscan.MediaInfo{}, ctx.Err()
			}
		}))
		scanDone := make(chan struct{})
		var scanErr error
		go func() {
			defer close(scanDone)
			scanErr = f.app.scanService().Run(ctx, scanning.Args{RootID: tv.MonitoringRootID, Mode: string(libraryscan.ModeFull), Trigger: scanning.TriggerSchedule})
		}()
		t.Cleanup(func() {
			cancel()
			<-scanDone
		})
		select {
		case <-paused:
		case <-scanDone:
			t.Fatalf("scan finished before probing: %v", scanErr)
		case <-time.After(10 * time.Second):
			t.Fatal("scan did not reach the probe")
		}

		writeDone := make(chan struct{})
		var writeErr error
		go func() {
			defer close(writeDone)
			_, writeErr = f.app.CreateRootFolder(ctx, gen.RootFolderCreateInput{Path: movies, Kind: gen.RootFolderCreateMovie})
		}()
		t.Cleanup(func() {
			cancel()
			<-writeDone
		})
		select {
		case <-writeDone:
			f.must(writeErr)
		case <-time.After(10 * time.Second):
			t.Fatal("creating a movie root waited for the paused TV probe")
		}
		close(release)
		<-scanDone
		f.must(scanErr)
		if file := f.app.store.Catalog.CatalogFile.Query().OnlyX(ctx); file.SubtitleProbeKey == nil {
			t.Fatal("the scan did not record its successful probe")
		}
	})
}
