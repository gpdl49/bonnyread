package app

import (
	"context"
	"errors"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	moviework "github.com/gpdl49/bonnyread/internal/kinds/movie"

	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

type retryMoviePlacement struct {
	mediaRoots
	beforeFirstCommit func(context.Context) error
}

func (roots *retryMoviePlacement) Commit(ctx context.Context, effect placement.Effect) (placement.Transfer, error) {
	if roots.beforeFirstCommit != nil {
		before := roots.beforeFirstCommit
		roots.beforeFirstCommit = nil
		if err := before(ctx); err != nil {
			return placement.Transfer{}, err
		}
		return placement.Transfer{}, errors.New("synthetic interruption before placement")
	}
	return roots.mediaRoots.Commit(ctx, effect)
}

func TestMovieImportNamingAndConflicts(t *testing.T) {
	const (
		marker      = "018f29b0-7a50-7afe-aada-7a1bee152002"
		title       = "Café Harbor"
		destination = "Café Harbor (2024)/Café Harbor (2024).mkv"
		alias       = "CAFE\u0301 HARBOR (2024)/CAFE\u0301 HARBOR (2024).MKV"
		payload     = "synthetic incoming movie"
		incumbent   = "synthetic incumbent"
	)
	for _, scenario := range []string{"import", "retry", "filesystem conflict", "catalog conflict", "conflict failed by policy",
		"attached target", "attached target collides", "upgrade"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			config := Config{
				StateDir: filepath.Join(root, "state"), DownloadDir: filepath.Join(root, "download"), LibraryDir: filepath.Join(root, "library"),
				IndexerOrigin: "http://127.0.0.1:1", IndexerKey: "fixture-indexer",
				NZBFastOrigin: "http://127.0.0.1:1", NZBFastKey: "fixture-downloader",
				OwnerName: "fixture-owner", OwnerPasswordFile: filepath.Join(root, "owner"),
			}
			storage := filepath.Join(config.DownloadDir, nzbfast.Category, marker)
			for _, dir := range []string{storage, config.LibraryDir} {
				if err := os.MkdirAll(dir, 0755); err != nil {
					t.Fatal(err)
				}
			}
			for path, content := range map[string]string{
				config.OwnerPasswordFile:                       "fixture testing password",
				filepath.Join(storage, "CON (1900).exe.MKV"):   payload,
				filepath.Join(storage, "Spoof (2099).mkv.exe"): "ignored non-video",
			} {
				if err := os.WriteFile(path, []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
			}
			existing := filepath.Join(config.LibraryDir, destination)
			upgrading := scenario == "upgrade"
			if scenario == "filesystem conflict" || scenario == "conflict failed by policy" || upgrading {
				if err := os.Mkdir(filepath.Dir(existing), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(existing, []byte(incumbent), 0644); err != nil {
					t.Fatal(err)
				}
			}
			app, err := Open(ctx, config)
			if err != nil {
				t.Fatal(err)
			}
			defer app.Close()
			app.downloader = &fakeDownloader{root: config.DownloadDir, marker: marker}
			if scenario == "conflict failed by policy" {
				fail := gen.ImportReasonAction("fail")
				if _, err := app.ReplaceImportReasonPolicies(ctx, gen.ImportReasonPoliciesInput{Items: []gen.ImportReasonPolicy{
					{Code: "DestinationOccupied", Action: &fail}}}); err != nil {
					t.Fatal(err)
				}
			}
			// An attached target of another slot is placed under its own
			// root, or refused when it renders the first target's path
			// (EVL-090).
			var second gen.RootFolderResource
			uhdRoot := ""
			if scenario == "attached target" {
				secondDir := filepath.Join(root, "uhd")
				if err := os.Mkdir(secondDir, 0755); err != nil {
					t.Fatal(err)
				}
				if second, err = app.CreateRootFolder(ctx, gen.RootFolderCreateInput{Path: secondDir, Kind: gen.RootFolderCreateMovie}); err != nil {
					t.Fatal(err)
				}
				uhdRoot = second.Id
			}
			if scenario == "retry" {
				app.files = &retryMoviePlacement{mediaRoots: app.files, beforeFirstCommit: func(ctx context.Context) error {
					_, err := app.store.Catalog.Item.Update().Where(item.KindEQ(item.KindMovie)).SetTitle("Renamed Movie").
						SetReleaseAt(time.Date(1999, time.January, 1, 0, 0, 0, 0, time.UTC)).Save(ctx)
					return err
				}}
			}
			err = app.store.Transact(ctx, func(tx *store.Tx) error {
				movie, err := moviecatalog.CreateMovie(ctx, tx, moviecatalog.MovieInput{Title: title, Year: 2024, Slot: Slot})
				if err != nil {
					return err
				}
				if scenario == "catalog conflict" {
					if err := moviework.WriteFile(ctx, tx, movie.ID, alias, int64(len(incumbent)), catalogfile.SourceReindex); err != nil {
						return err
					}
				}
				releaseTitle := "../Downloads/CON/Spoof (1900).mp4.exe"
				if upgrading {
					// The slot's file is compared under the slot's profile
					// (IMP-032): HDTV-720p < Bluray-1080p.
					quality := "HDTV-720p"
					if err := moviework.WriteFile(ctx, tx, movie.ID, destination, int64(len(incumbent)), catalogfile.SourceReindex); err != nil {
						return err
					}
					tx.Catalog.CatalogFile.Update().Where(catalogfile.PathEQ(destination)).SetQuality(quality).ExecX(ctx)

					placed := tx.Catalog.TitleSlot.GetX(ctx, tx.Catalog.ItemSlot.GetX(ctx, movie.ItemSlotID).TitleSlotID)
					tx.Catalog.QualityProfile.UpdateOneID(placed.QualityProfileID).SetItems([]model.QualityProfileItem{
						{Name: "HDTV-720p", Qualities: []string{"HDTV-720p"}, Allowed: true},
						{Name: "Bluray-1080p", Qualities: []string{"Bluray-1080p"}, Allowed: true},
					}).SetCutoff("Bluray-1080p").ExecX(ctx)
					releaseTitle = "Cafe.Harbor.2024.1080p.BluRay.x264-GRP"

				}
				err = tx.Catalog.Download.Create().SetID(marker).SetPhase(download.PhaseDownloading).
					SetReleaseTitle(releaseTitle).SetReleaseID("fixture:spoof").
					SetNzbURL("http://127.0.0.1:1/example").SetAddIntent(true).SetClientID("NZB-fixture").Exec(ctx)
				if err != nil {
					return err
				}
				if err := targetMovie(ctx, tx, marker, movie); err != nil {
					return err
				}
				if strings.HasPrefix(scenario, "attached target") {
					placed := tx.Catalog.TitleSlot.GetX(ctx, tx.Catalog.ItemSlot.GetX(ctx, movie.ItemSlotID).TitleSlotID)
					if uhdRoot == "" {
						uhdRoot = placed.RootFolderID
					}
					tx.Catalog.SlotDefinition.Create().SetID("movie-uhd").SetName("UHD").SetMediaKind(slotdefinition.MediaKindMovie).
						SetQualityFamily(slotdefinition.QualityFamilyVideo).SetScoreDomain("movie").SetDiscriminator("UHD").ExecX(ctx)
					uhd := tx.Catalog.TitleSlot.Create().SetTitleID(placed.TitleID).SetSlotDefinitionID("movie-uhd").
						SetRootFolderID(uhdRoot).SetPath(placed.Path).SetQualityProfileID(placed.QualityProfileID).SaveX(ctx)
					extra := tx.Catalog.ItemSlot.Create().SetItemID(movie.ID).SetTitleSlotID(uhd.ID).SetSlotDefinitionID("movie-uhd").
						SetMonitored(true).SaveX(ctx)
					if _, err := downloadrow.AddDownloadTargets(ctx, tx.Catalog, marker, extra.ID); err != nil {
						return err
					}
				}
				_, err = app.enqueue(ctx, tx, workflow.Args{Action: "observe", ItemID: movie.ID, Target: marker, Owner: config.OwnerName}, 0)
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := app.Start(ctx); err != nil {
				t.Fatal(err)
			}
			defer func() {
				shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				if err := app.Stop(shutdown); err != nil {
					t.Error(err)
				}
			}()
			waitUntil(t, ctx, func() bool {
				row, err := app.store.Catalog.Download.Get(ctx, marker)
				return err == nil && (row.Phase == download.PhaseImported || row.Phase == download.PhaseImportBlocked || row.Phase == download.PhaseFailed)
			})
			journal, err := app.store.Catalog.Download.Get(ctx, marker)
			if err != nil || journal.LibraryPath != filepath.FromSlash(destination) {
				t.Fatalf("unexpected import journal: %v, %v", journal, err)
			}
			files := testMovieFiles(t, app.store, 0)
			content, readErr := os.ReadFile(existing)
			switch scenario {
			case "import", "retry":
				if journal.Phase != download.PhaseImported || len(files) != 1 || files[0].Path != journal.LibraryPath || readErr != nil || string(content) != payload {
					t.Fatalf("placement: %s, files %v, content %q, error %v", journal.Phase, files, content, readErr)
				}
				// A finished Usenet download is moved into a root in auto mode
				// (IMP-049): Clean releases the source after Record and keeps
				// the download's other files.
				file := app.store.Catalog.CatalogFile.Query().OnlyX(ctx)
				if file.Transfer == nil || *file.Transfer != catalogfile.TransferRename || file.TransferSourceKey == nil {
					t.Fatalf("recorded transfer %v from %v, want rename", file.Transfer, file.TransferSourceKey)
				}
				waitUntil(t, ctx, func() bool {
					_, err := os.Stat(filepath.Join(storage, "CON (1900).exe.MKV"))
					return errors.Is(err, os.ErrNotExist)
				})
				if _, err := os.Stat(filepath.Join(storage, "Spoof (2099).mkv.exe")); err != nil {
					t.Fatalf("Clean removed another file of the download: %v", err)
				}
				if content, err := os.ReadFile(existing); err != nil || string(content) != payload {
					t.Fatalf("library file after Clean = %q, %v", content, err)
				}
			case "attached target", "attached target collides":
				targets := app.store.Catalog.DownloadTarget.Query().Where(downloadtarget.DownloadIDEQ(marker)).
					Order(downloadtarget.ByID()).AllX(ctx)
				if journal.Phase != download.PhaseImported || len(targets) != 2 || targets[0].Outcome != downloadtarget.OutcomeImported ||
					readErr != nil || string(content) != payload {
					t.Fatalf("attached target: %s, targets %v, content %q, error %v", journal.Phase, targets, content, readErr)
				}
				extra := targets[1]
				if scenario == "attached target collides" {
					if len(files) != 1 || extra.Outcome != downloadtarget.OutcomeRejected || extra.Reason == nil || *extra.Reason != "DestinationOccupied" {
						t.Fatalf("colliding target: files %v, target %v", files, extra)
					}
					break
				}
				if len(files) != 2 || extra.Outcome != downloadtarget.OutcomeImported || extra.RootFolderID == nil || *extra.RootFolderID != second.Id ||
					extra.LibraryPath == nil || *extra.LibraryPath != destination {
					t.Fatalf("attached target: files %v, target %v", files, extra)
				}
				if content, err := os.ReadFile(filepath.Join(second.Path, destination)); err != nil || string(content) != payload {
					t.Fatalf("attached target's file = %q, %v", content, err)
				}
				// The retained copy survives Clean of the first target's
				// source.
				waitUntil(t, ctx, func() bool {
					_, err := os.Stat(filepath.Join(storage, "CON (1900).exe.MKV"))
					return errors.Is(err, os.ErrNotExist)
				})
				if content, err := os.ReadFile(filepath.Join(second.Path, destination)); err != nil || string(content) != payload {
					t.Fatalf("attached target's file after Clean = %q, %v", content, err)
				}
			case "filesystem conflict":
				if journal.Detail != "library_path_conflict" || len(files) != 0 || readErr != nil || string(content) != incumbent {
					t.Fatalf("filesystem conflict: %s, files %v, content %q, error %v", journal.Detail, files, content, readErr)
				}
			case "conflict failed by policy":
				// The reason policy fails the download and rejects its target
				// with the refusal's code (DLD-086).
				target := app.store.Catalog.DownloadTarget.Query().Where(downloadtarget.DownloadIDEQ(marker)).OnlyX(ctx)
				if journal.Phase != download.PhaseFailed || journal.Detail != "library_path_conflict" || len(files) != 0 ||
					target.Outcome != downloadtarget.OutcomeRejected || target.Reason == nil || *target.Reason != "DestinationOccupied" {
					t.Fatalf("policy failure: %s/%s, files %v, target %s %v", journal.Phase, journal.Detail, files, target.Outcome, target.Reason)
				}
			case "catalog conflict":
				// The alias row is not on disk. If the startup scan has marked
				// it missing, it covers nothing and the catalog path conflicts;
				// before that, it covers the slot and an unknown quality does
				// not upgrade it (IMP-032). Either way nothing is placed.
				if (journal.Detail != "library_path_conflict" && journal.Detail != "not_an_upgrade") || len(files) != 1 || files[0].Path != alias || !errors.Is(readErr, os.ErrNotExist) {
					t.Fatalf("catalog conflict: %s, files %v, error %v", journal.Detail, files, readErr)
				}
			case "upgrade":
				// The old file is retired from the shared path, the new one
				// linked there, and Clean deletes the retired file (no bin).
				if journal.Phase != download.PhaseImported || journal.Detail != "library_file_recorded" || len(files) != 1 ||
					files[0].Path != journal.LibraryPath || readErr != nil || string(content) != payload {
					t.Fatalf("upgrade: %s/%s, files %v, content %q, error %v", journal.Phase, journal.Detail, files, content, readErr)
				}
				retired := filepath.Join(config.LibraryDir, placement.RetiredName(filepath.FromSlash(destination), marker))
				waitUntil(t, ctx, func() bool {
					_, err := os.Stat(retired)
					return errors.Is(err, os.ErrNotExist)
				})
			}
		})
	}
}
