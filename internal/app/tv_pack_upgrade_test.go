package app

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"github.com/google/uuid"
	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	"github.com/riverqueue/river"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/searchintent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
)

func TestTVPackKeepsNonGainFiles(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
	}{
		{"late incumbent", string(evaluate.CutoffMet)},
		{"mixed payload video", "PackFileIncludesNonGainEpisode"},
		{"incumbent covers another episode", string(evaluate.SameItems)},
		{"incumbent used by another slot", string(evaluate.SameItems)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
				f, ctx := readyPackFixture(t, database, 3)
				s, db := f.app.store, f.app.store.Catalog
				first := db.CatalogFile.Query().OnlyX(ctx)
				content := []byte("unchanged first episode")
				first.Sha256 = new(fmt.Sprintf("%x", sha256.Sum256(content)))
				db.CatalogFile.UpdateOneID(first.ID).SetSha256(*first.Sha256).SetSizeBytes(int64(len(content))).ExecX(ctx)
				f.must(os.WriteFile(filepath.Join(f.library, first.Path), content, 0600))
				var second *ent.CatalogFile
				switch tc.name {
				case "late incumbent":
					second = f.seedEpisodeFile("Harbor.Signal.S01E02.1080p.BluRay.mkv", "Bluray-1080p")
				case "mixed payload video":
					f.must(os.Remove(filepath.Join(f.storage(), packFirst)))
					f.finish("Harbor.Signal.S01E01E02.mkv")
				case "incumbent covers another episode":
					link := first.QueryLinks().OnlyX(ctx)
					second = f.seedEpisodeFile("Harbor.Signal.S01E01E02.720p.HDTV.mkv", "HDTV-720p")
					db.CatalogFileLink.Create().SetFileID(second.ID).SetItemSlotID(link.ItemSlotID).ExecX(ctx)
				case "incumbent used by another slot":
					second = f.seedEpisodeFile("Harbor.Signal.S01E02.720p.HDTV.mkv", "HDTV-720p")
					other := db.SlotDefinition.Create().SetID("other").SetName("Other").SetMediaKind(slotdefinition.MediaKindTv).
						SetQualityFamily(slotdefinition.QualityFamilyVideo).SetScoreDomain("tv").SetDiscriminator("Other").SaveX(ctx)
					title := db.TitleSlot.Create().SetTitleID(f.place.TitleID).SetSlotDefinitionID(other.ID).
						SetRootFolderID(f.place.RootFolderID).SetQualityProfileID(f.place.QualityProfileID).SetPath("Other").SaveX(ctx)
					slot := db.ItemSlot.Create().SetItemID(f.slot.ItemID).SetTitleSlotID(title.ID).
						SetSlotDefinitionID(other.ID).SetCoverage(itemslot.CoverageComplete).SaveX(ctx)
					db.CatalogFileLink.Create().SetFileID(second.ID).SetItemSlotID(slot.ID).ExecX(ctx)
				}
				if tc.name != "mixed payload video" {
					f.finish("Harbor.Signal.S01E02.mkv")
				}
				f.finish("Harbor.Signal.S01E03.mkv")
				id := queueImportPack(t, f.app, ctx, f.pack.ID)
				f.must(tv.NewPackImportWorker(f.app.tvPacks).Work(f.workCtx, startPackImport(t, s, id, f.pack.ID)))
				row := f.currentPack()
				if row.Phase != download.PhaseImported || row.Detail != "partial_library_files_recorded" {
					t.Fatalf("pack ended %s(%s)", row.Phase, row.Detail)
				}
				for _, target := range row.Edges.Targets {
					if target.ItemSlotID == f.slot.ID {
						wantTarget(t, target, downloadtarget.OutcomeRejected, tc.reason)
					} else if target.Outcome != downloadtarget.OutcomeImported || target.MediaFileID == nil {
						t.Fatalf("wanted episode did not import: %v", target)
					}
				}
				verify := func(file *ent.CatalogFile, want string) {
					t.Helper()
					saved := db.CatalogFile.GetX(ctx, file.ID)
					got, err := os.ReadFile(filepath.Join(f.library, saved.Path))
					f.must(err)
					if saved.Path != file.Path || valueOf(saved.Sha256) != valueOf(file.Sha256) || string(got) != want {
						t.Fatalf("kept file changed: %s/%q", saved.Path, got)
					}
				}
				verify(first, string(content))
				if second != nil {
					verify(second, upgradeOldContent)
				}
				if db.SearchIntent.Query().Where(searchintent.LaneEQ(searchintent.LaneRedownload)).ExistX(ctx) {
					t.Fatal("a skipped episode unexpectedly redownloaded")
				}
			})
		})
	}
}

func TestTVPackUndoRestoresIncumbent(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f, ctx := readyPackFixture(t, database, 3)
		f.finish("Harbor.Signal.S01E02.mkv")
		f.finish("Harbor.Signal.S01E03.mkv")
		db := f.app.store.Catalog
		first := db.CatalogFile.Query().OnlyX(ctx).QueryLinks().OnlyX(ctx)
		// Keep the payload name so the upgrade and restoration use the same path.
		tvKind := gen.NamingSchemeInputTV
		scheme, err := f.app.CreateNamingScheme(ctx, gen.NamingSchemeInput{Name: "Keep pack filenames", Kind: &tvKind,
			Options:   gen.NamingOptions{Rename: false, ColonMode: gen.NamingOptionsColonModeSmart, IllegalMode: gen.NamingOptionsIllegalModeReplace},
			Templates: gen.NamingTemplates{ContainerFolder: "{Series Title}", File: "{Series Title} - S{season:00}E{episode:00}"},
		})
		f.must(err)
		f.must(f.place.Update().SetNamingSchemeID(scheme.Id).Exec(ctx))
		old := f.seedEpisodeFile(filepath.ToSlash(filepath.Join(f.place.Path, "Season 1", "Harbor.Signal.S01E02.mkv")), "HDTV-720p")
		id := queueImportPack(t, f.app, ctx, f.pack.ID)
		work, journal := f.planPackImport(id)
		op := journal[0]
		if old.Path != op.LibraryPath {
			t.Fatal("fixture must replace the file at the same path")
		}
		_, err = work.PreparePlacement(f.workCtx, op.ID)
		f.must(err)
		hidden := filepath.Join(f.library, placement.RetiredName(old.Path, oldEffectID(op)))
		content, err := os.ReadFile(hidden)
		f.must(err)
		if string(content) != upgradeOldContent {
			t.Fatalf("retired file = %q", content)
		}
		db.CatalogFileLink.Create().SetFileID(old.ID).SetItemSlotID(first.ItemSlotID).ExecX(ctx)
		f.must(tv.NewPackImportWorker(f.app.tvPacks).Work(f.workCtx, startPackImport(t, f.app.store, id, f.pack.ID)))
		got, err := os.ReadFile(filepath.Join(f.library, old.Path))
		f.must(err)
		if string(got) != upgradeOldContent || db.CatalogFile.GetX(ctx, old.ID).QueryLinks().CountX(ctx) != 2 {
			t.Fatalf("undo did not restore both episodes' file: %q", got)
		}
		if _, err := os.Stat(hidden); !os.IsNotExist(err) {
			t.Fatalf("hidden file after undo: %v", err)
		}
	})
}

func oldEffectID(op *ent.TVPackPlacement) string {
	return fmt.Sprintf("%s-p%d", op.DownloadID, op.Ordinal)
}

func TestTVPackFailureQueuesOnlyWantedGains(t *testing.T) {
	for _, name := range []string{"encrypted", "native failure", "recurrence limit", "manual", "cancelled", "removed"} {
		t.Run(name, func(t *testing.T) {
			checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
				f, ctx := newTVPackFixtureEpisodes(t, database, 4)
				s, db := f.app.store, f.app.store.Catalog
				if name != "manual" {
					reservation := db.TVPackDownload.UpdateOneID(f.pack.Edges.TvPack.ID)
					reservation.Mutation().ClearRequesterID()
					reservation.Mutation().ClearSearchJobID()
					reservation.Mutation().ClearSearchCreatedAt()
					reservation.ExecX(ctx)
				}
				db.Indexer.UpdateOneID(f.indexerID).SetEnableAutoSearch(true).ExecX(ctx)
				id := f.queuePack(ctx)
				worker := tv.NewPackWorker(f.app.tvPacks)
				requirePackSnooze(t, worker.Work(f.workCtx, f.startPack(id)))
				row := f.currentPack()
				var wanted *ent.DownloadTarget
				for _, target := range row.Edges.Targets {
					if target.ItemSlotID == f.slot.ID {
						wanted = target
						continue
					}
					db.ItemSlot.UpdateOneID(target.ItemSlotID).SetSearchHold(true).ExecX(ctx)
				}
				if name == "recurrence limit" {
					for i := 0; i < downloads.RedownloadLimit-1; i++ {
						failure := db.Download.Create().SetID(uuid.NewString()).SetReleaseID(uuid.NewString()).SetReleaseTitle("Failed prior attempt").SetNzbURL(f.pack.NzbURL).SetDetail("native_failed").
							SetPhase(download.PhaseFailed).SetFailedAt(time.Now().UTC()).SaveX(ctx)
						db.DownloadTarget.Create().SetDownloadID(failure.ID).SetItemID(wanted.ItemID).
							SetItemSlotID(wanted.ItemSlotID).SetSlotDefinitionID(wanted.SlotDefinitionID).ExecX(ctx)
					}
				}
				switch name {
				case "cancelled":
					web := f.http()
					response := web.call(http.MethodPost, "/api/v1/downloads/"+row.ID+"/ignore",
						fmt.Sprintf(`{"version":%d}`, row.Version), web.owner)
					web.expect(response, http.StatusOK, "")
				case "removed":
					owner := db.User.Query().OnlyX(ctx)
					principal, err := f.app.credentials.PrincipalFor(ctx, owner, access.CredentialSession, "")
					f.must(err)
					f.must(f.app.RemoveLibraryTitle(httpapi.WithPrincipal(ctx, principal), f.place.TitleID, gen.RemoveLibraryTitleParams{}))
				default:
					f.mu.Lock()
					f.locked, f.historyStatus = name != "native failure", "Failed"
					f.mu.Unlock()
					f.finish("")
				}
				err := worker.Work(f.workCtx, f.startPack(id))
				if name == "removed" {
					var cancelled *river.JobCancelError
					if !errors.As(err, &cancelled) {
						t.Fatalf("removed title left a usable pack job: %v", err)
					}
				} else {
					f.must(err)
				}
				count := 0
				if name == "encrypted" || name == "native failure" {
					count = 1
				}
				if name == "recurrence limit" {
					state, err := downloads.LoadTargetState(ctx, db, wanted, time.Now().UTC())
					f.must(err)
					if state.RecentFailures != downloads.RedownloadLimit {
						t.Fatalf("fixture recorded %d failures, want %d (pack failed at %v, clock %v)",
							state.RecentFailures, downloads.RedownloadLimit, f.currentPack().FailedAt, time.Now().UTC())
					}
				}
				intents := db.SearchIntent.Query().Where(searchintent.LaneEQ(searchintent.LaneRedownload)).AllX(ctx)
				if len(intents) != count || count != 0 && intents[0].ItemID != wanted.ItemID {
					t.Fatalf("failure queued %v, want %d intent for item %d", intents, count, wanted.ItemID)
				}
				if name != "cancelled" && name != "removed" {
					if f.currentPack().Phase != download.PhaseFailed || db.Blocklist.Query().CountX(ctx) != 1 {
						t.Fatal("client failure did not record one blocklist entry")
					}
					replay, err := s.Queue.Insert(ctx, tv.PackArgs{GrabID: row.ID}, nil)
					f.must(err)
					f.must(worker.Work(f.workCtx, f.startPack(replay.Job.ID)))
					if db.SearchIntent.Query().Where(searchintent.LaneEQ(searchintent.LaneRedownload)).CountX(ctx) != count ||
						db.Blocklist.Query().CountX(ctx) != 1 {
						t.Fatal("a repeated failure duplicated the intent or blocklist entry")
					}
				}
			})
		})
	}
}
