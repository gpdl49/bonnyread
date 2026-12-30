package app

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/importing"

	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	libraryscan "github.com/gpdl49/bonnyread/internal/domain/library/scan"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/arr"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/event"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
)

const upgradeOldContent = "the old episode file"

// seedEpisodeFile records a present file of the fixture episode at rel and
// writes it to disk, so the slot is covered.
func (f *tvWorkerFixture) seedEpisodeFile(rel, quality string) *ent.CatalogFile {
	f.Helper()
	ctx, catalog := f.Context(), f.app.store.Catalog
	full := filepath.Join(f.library, filepath.FromSlash(rel))
	f.must(os.MkdirAll(filepath.Dir(full), 0o755))
	f.must(os.WriteFile(full, []byte(upgradeOldContent), 0o644))
	create := catalog.CatalogFile.Create().SetRootFolderID(f.place.RootFolderID).SetPath(rel).
		SetTitleSlotID(f.slot.TitleSlotID).SetSizeBytes(int64(len(upgradeOldContent)))
	if quality != "" {
		create.SetQuality(quality)
	}
	file := create.SaveX(ctx)
	catalog.CatalogFileLink.Create().SetFileID(file.ID).SetItemSlotID(f.slot.ID).ExecX(ctx)
	catalog.ItemSlot.UpdateOneID(f.slot.ID).SetCoverage(itemslot.CoverageComplete).ExecX(ctx)
	return file
}

func TestTVFileHolderQualityEvidence(t *testing.T) {
	f := newTVWorkerFixture(t, store.DatabaseConfig{})
	if f.app.scans != nil {
		f.app.scans.SetProber(nil)
	}
	ctx, catalog := t.Context(), f.app.store.Catalog
	root := catalog.RootFolder.GetX(ctx, f.place.RootFolderID)
	const web = "Harbor.Signal.S01E01.1080p.WEB-DL-QUAY"
	const pack = "Harbor.Signal.S01.2160p.COMPLETE.UHD.BluRay.HEVC-FERRY"
	cases := []struct {
		name, filename, stored, imported, want, source, group string
		probe                                                 bool
	}{
		{name: "resolution only", filename: "Pilot 1080p", stored: "WEBDL-1080p", want: "WEBDL-1080p", source: "web_dl"},
		{name: "no quality in file name", filename: "Pilot", stored: "WEBDL-1080p", want: "WEBDL-1080p", source: "web_dl"},
		{name: "file name is the only named source", filename: "BluRay Memories 1080p", stored: "WEBDL-1080p", want: "Bluray-1080p", source: "bluray"},
		{name: "import survives resolution-only rename", filename: "Pilot A 1080p", stored: "WEBDL-1080p", imported: web, want: "WEBDL-1080p", source: "web_dl", group: "QUAY"},
		{name: "import survives rename without quality", filename: "Pilot B", stored: "WEBDL-1080p", imported: web, want: "WEBDL-1080p", source: "web_dl", group: "QUAY"},
		{name: "import beats episode title source word", filename: "BluRay Memories B 1080p", stored: "WEBDL-1080p", imported: web, want: "WEBDL-1080p", source: "web_dl", group: "QUAY"},
		{name: "Sonarr corrects stale movie quality", filename: "Pilot C", stored: "BR-DISK", imported: pack, want: "Bluray-2160p", source: "bluray", group: "FERRY"},
		{name: "stored source and measured resolution", filename: "Pilot D 1080p", stored: "WEBDL-1080p", want: "WEBDL-720p", source: "web_dl", probe: true},
		{name: "import source and measured resolution", filename: "BluRay Memories C 1080p", stored: "WEBDL-1080p", imported: web, want: "WEBDL-720p", source: "web_dl", group: "QUAY", probe: true},
		{name: "import without a source still wins over path", filename: "BluRay Memories D 1080p", stored: "WEBDL-1080p", imported: "Harbor.Signal.S01E01.1080p", want: "WEBDL-1080p", source: "web_dl"},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			file := f.seedEpisodeFile("Season 01/Harbor Signal - S01E01 - "+tc.filename+".mkv", tc.stored)
			if tc.imported != "" {
				id := "import-evidence-" + strconv.Itoa(i)
				row := catalog.Download.Create().SetID(id).SetReleaseID("fixture:" + id).SetReleaseTitle(tc.imported).
					SetLibraryPath("Season 01/name before rename.mkv").SetNzbURL("https://indexer.invalid/fixture").
					SetPhase(download.PhaseImported).SaveX(ctx)
				catalog.DownloadTarget.Create().SetDownloadID(row.ID).SetItemID(f.slot.ItemID).
					SetItemSlotID(f.slot.ID).SetSlotDefinitionID(f.slot.SlotDefinitionID).
					SetOutcome(downloadtarget.OutcomeImported).SetMediaFileID(file.ID).ExecX(ctx)
			}
			var info *libraryscan.MediaInfo
			if tc.probe {
				probe := libraryscan.MediaInfo{Width: 1280, Height: 720}
				info = &probe
				file = catalog.CatalogFile.UpdateOne(file).SetFileKey("2049:" + strconv.Itoa(i)).SetMtimeNs(1234).SaveX(ctx)
				key, err := libraryscan.ContentKey("", libraryscan.Entry{Key: *file.FileKey, Size: file.SizeBytes, MtimeNs: file.MtimeNs})
				if err != nil {
					t.Fatal(err)
				}
				data, err := json.Marshal(probe)
				if err != nil {
					t.Fatal(err)
				}
				catalog.ProbeResult.Create().SetContentKey(key).SetSchemaVersion(libraryscan.ProbeSchemaVersion).SetResult(data).
					SetProbedAt(time.Now()).ExecX(ctx)
			}
			holder, err := importing.FileHolder(ctx, arr.Engine{}, catalog, file, "tv")
			if err != nil {
				t.Fatal(err)
			}
			if holder.Quality.Quality != tc.want || holder.Facts.Quality.Value != tc.want || holder.Facts.Source.Value != tc.source || holder.Group != tc.group {
				t.Fatalf("holder name=%q quality=%q CF quality=%q source=%q group=%q", holder.Name, holder.Quality.Quality, holder.Facts.Quality.Value, holder.Facts.Source.Value, holder.Group)
			}
			if tc.imported != "" && holder.Name != tc.imported {
				t.Fatalf("holder evidence = %q, want imported release %q", holder.Name, tc.imported)
			}
			if tc.probe {
				if holder.Facts.Resolution.Value != "720p" {
					t.Fatalf("holder resolution = %q, want probed 720p", holder.Facts.Resolution.Value)
				}
				if got := (tv.Scanner{}).FileQuality(arr.Engine{}, holder.Name, file.Quality, info); got != tc.want {
					t.Fatalf("probe-derived scan quality = %q, want %q", got, tc.want)
				}
			} else {
				changes := libraryscan.Result{Updates: []libraryscan.Update{{ID: int(file.ID), Path: file.Path, Size: file.SizeBytes}}}
				if got := f.app.scanService().ExamineChanged(ctx, root, changes)[int(file.ID)]; got != tc.want {
					t.Fatalf("scan quality = %q, want %q", got, tc.want)
				}
			}
		})
	}
	movie, err := importing.FileHolder(ctx, arr.Engine{}, catalog, &ent.CatalogFile{Path: "Lantern Harbor.2024.1080p.BluRay.mkv", Quality: "WEBDL-1080p"}, "movie")
	if err != nil || movie.Quality.Quality != "WEBDL-1080p" || movie.Facts.Source.Value != "bluray" {
		t.Fatalf("movie holder quality=%q source=%q error=%v", movie.Quality.Quality, movie.Facts.Source.Value, err)
	}
}

func (f *tvWorkerFixture) setRecycleBin() string {
	f.Helper()
	bin := filepath.Join(filepath.Dir(f.library), "recycle")
	f.must(os.Mkdir(bin, 0o755))
	bin, err := filepath.EvalSymlinks(bin)
	f.must(err)
	f.app.store.Catalog.RecycleBinSettings.Create().SetID(importing.GlobalRecycleBin).SetPath(bin).ExecX(f.Context())
	return bin
}

func notificationsOf(t *testing.T, client *ent.Client, kind string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, row := range client.Event.Query().Where(event.TopicEQ("notifications"), event.TypeEQ(kind)).AllX(t.Context()) {
		var source contract.Source
		if err := json.Unmarshal(row.Data, &source); err != nil {
			t.Fatal(err)
		}
		var data map[string]any
		if err := json.Unmarshal(source.Data, &data); err != nil {
			t.Fatal(err)
		}
		out = append(out, data)
	}
	return out
}

// An upgrade retires the episode's old file only after the new one is
// staged, records the replacement in one Tx and moves the old file to the
// recycle bin in Clean (IMP-032, IMP-044, IMP-045, IMP-095).
func TestTVImportUpgradeRetiresOldFile(t *testing.T) {
	for _, binned := range []bool{true, false} {
		name := map[bool]string{true: "recycle bin", false: "no recycle bin"}[binned]
		t.Run(name, func(t *testing.T) {
			checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
				f, roots, row := journaledTVFixture(t, database)
				old := f.seedEpisodeFile("shows/tvdb-101/Season 01/Harbor.Signal.S01E02.1080p.HDTV.mkv", "")
				oldPath := filepath.Join(f.library, filepath.FromSlash(old.Path))
				var bin string
				if binned {
					bin = f.setRecycleBin()
				}
				// Crash after the new file is published, before Record.
				interrupted := errors.New("synthetic interruption")
				roots.interrupt = interrupted
				work := f.start(workflow.TVImportAction)
				if err := f.work(work); !errors.Is(err, interrupted) {
					t.Fatalf("interrupted import: %v", err)
				}
				// The new file is published, so recovery rolls forward: the old
				// file keeps its content under its retired name until Clean.
				retired := filepath.Join(f.library, placement.RetiredName(filepath.FromSlash(old.Path), row.ID))
				if content, err := os.ReadFile(retired); err != nil || string(content) != upgradeOldContent {
					t.Fatalf("retired file after the interrupted attempt = %q, %v", content, err)
				}
				if _, err := os.Stat(oldPath); !os.IsNotExist(err) {
					t.Fatalf("old file still at its original path: %v", err)
				}
				if _, err := os.Stat(f.destination(row)); err != nil {
					t.Fatalf("new file not published: %v", err)
				}
				catalog := f.app.store.Catalog
				journal := f.target(row, f.slot.ID).Retire
				if len(journal) != 1 || journal[0].FileID != old.ID {
					t.Fatalf("retire journal = %+v", journal)
				}

				f.must(f.work(work))
				f.want(download.PhaseImported, "library_file_recorded")
				if _, err := os.Stat(oldPath); !os.IsNotExist(err) {
					t.Errorf("old file still at its path after the replay: %v", err)
				}
				if content, err := os.ReadFile(retired); err != nil || string(content) != upgradeOldContent {
					t.Fatalf("retired file = %q, %v", content, err)
				}
				wantTarget(t, f.target(row, f.slot.ID), downloadtarget.OutcomeImported, "")
				if catalog.CatalogFile.Query().Where().CountX(t.Context()) != 1 {
					t.Errorf("%d library files, want only the new one", catalog.CatalogFile.Query().CountX(t.Context()))
				}
				if _, err := catalog.CatalogFile.Get(t.Context(), old.ID); !ent.IsNotFound(err) {
					t.Errorf("old MediaFile survived Record: %v", err)
				}
				if slot := catalog.ItemSlot.GetX(t.Context(), f.slot.ID); slot.Coverage != itemslot.CoverageComplete {
					t.Errorf("slot coverage = %s", slot.Coverage)
				}
				if content, err := os.ReadFile(f.destination(row)); err != nil || string(content) != tvImportContent {
					t.Errorf("new file = %q, %v", content, err)
				}
				deleted := notificationsOf(t, catalog, contract.FileDeleted)
				if len(deleted) != 1 || deleted[0]["reason"] != contract.FileDeletedUpgrade {
					t.Errorf("file.deleted = %v", deleted)
				}
				completed := notificationsOf(t, catalog, contract.ImportCompleted)
				if len(completed) != 1 || completed[0]["status"] != "imported" {
					t.Errorf("import.completed = %v", completed)
				} else if targets, _ := completed[0]["targets"].([]any); len(targets) != 1 ||
					targets[0].(map[string]any)["result"] != "imported" || targets[0].(map[string]any)["transferMethod"] == nil {
					t.Errorf("import.completed targets = %v", completed[0]["targets"])
				}
				upgraded := notificationsOf(t, catalog, contract.FileUpgraded)
				if len(upgraded) != 1 {
					t.Fatalf("file.upgraded = %v", upgraded)
				}
				retiredList, _ := upgraded[0]["retired"].([]any)
				if len(retiredList) != 1 {
					t.Fatalf("file.upgraded retired = %v", upgraded[0]["retired"])
				}
				entry := retiredList[0].(map[string]any)
				recyclePath, _ := entry["recyclePath"].(string)
				if binned != (recyclePath != "") {
					t.Errorf("recyclePath = %q, binned %v", recyclePath, binned)
				}
				// Record does not delete; Clean does.
				if _, err := os.Stat(retired); err != nil {
					t.Errorf("the retired file was removed before Clean: %v", err)
				}

				f.run(importing.RetireCleanAction)
				if _, err := os.Stat(retired); !os.IsNotExist(err) {
					t.Errorf("retired file after Clean: %v", err)
				}
				if binned {
					if content, err := os.ReadFile(recyclePath); err != nil || string(content) != upgradeOldContent {
						t.Errorf("recycled file = %q, %v", content, err)
					}
					if n := catalog.RecycleEntry.Query().CountX(t.Context()); n != 1 {
						t.Errorf("%d recycle entries, want 1", n)
					}
					if filepath.Dir(filepath.Dir(filepath.Dir(recyclePath))) != filepath.Join(bin, f.place.RootFolderID, "shows") {
						t.Errorf("recycle path %q is not under the root's bin folder", recyclePath)
					}
				} else if n := catalog.RecycleEntry.Query().CountX(t.Context()); n != 0 {
					t.Errorf("%d recycle entries without a bin", n)
				}
				// Clean replays.
				f.must(f.app.store.Transact(t.Context(), func(tx *store.Tx) error {
					_, err := f.app.enqueue(t.Context(), tx, workflow.Args{Action: importing.RetireCleanAction, Target: row.ID}, 0)
					return err
				}))
				f.run(importing.RetireCleanAction)
			})
		})
	}
}

// When the new file renders the old file's path, the old file is retired
// from that path before the new one is linked there.
func TestTVImportUpgradeReplacesSamePath(t *testing.T) {
	f, _, row := journaledTVFixture(t, store.DatabaseConfig{})
	old := f.seedEpisodeFile(row.LibraryPath, "HDTV-1080p")
	f.run(workflow.TVImportAction)
	f.want(download.PhaseImported, "library_file_recorded")
	if content, err := os.ReadFile(f.destination(row)); err != nil || string(content) != tvImportContent {
		t.Errorf("file at the shared path = %q, %v", content, err)
	}
	retired := filepath.Join(f.library, placement.RetiredName(filepath.FromSlash(old.Path), row.ID))
	if content, err := os.ReadFile(retired); err != nil || string(content) != upgradeOldContent {
		t.Errorf("retired file = %q, %v", content, err)
	}
	files := f.app.store.Catalog.CatalogFile.Query().AllX(t.Context())
	if len(files) != 1 || files[0].ID == old.ID || files[0].Path != row.LibraryPath {
		t.Errorf("library files = %+v", files)
	}
	f.run(importing.RetireCleanAction)
	if _, err := os.Stat(retired); !os.IsNotExist(err) {
		t.Errorf("retired file after Clean without a bin: %v", err)
	}
}

// A release that does not beat the slot's file leaves it in place and the
// download is imported as not an upgrade (IMP-032, DLD-086).
func TestTVImportRefusesNonUpgrade(t *testing.T) {
	f, roots, row := journaledTVFixture(t, store.DatabaseConfig{})
	// The existing file's name says WEB-DL. An old scan's stale stored
	// quality must not make an equal release look like an upgrade.
	old := f.seedEpisodeFile("shows/tvdb-101/Season 01/Harbor.Signal.S01E02.1080p.WEB-DL.mkv", "HDTV-1080p")
	f.run(workflow.TVImportAction)
	f.want(download.PhaseImported, "not_an_upgrade")
	wantTarget(t, f.target(row, f.slot.ID), downloadtarget.OutcomeNotWanted, "")
	if roots.commits != 0 {
		t.Errorf("%d placements for a refused upgrade", roots.commits)
	}
	if content, err := os.ReadFile(filepath.Join(f.library, filepath.FromSlash(old.Path))); err != nil || string(content) != upgradeOldContent {
		t.Errorf("old file = %q, %v", content, err)
	}
	if f.target(row, f.slot.ID).Retire != nil {
		t.Error("a refused upgrade journaled a retire set")
	}
	catalog := f.app.store.Catalog
	rejected := notificationsOf(t, catalog, contract.ImportRejected)
	if len(rejected) != 1 || rejected[0]["next"] != "imported" {
		t.Fatalf("import.rejected = %v", rejected)
	}
	if r, _ := rejected[0]["rejections"].([]any); len(r) != 1 || r[0].(map[string]any)["code"] != "NotCustomFormatUpgrade" ||
		r[0].(map[string]any)["class"] != "not_wanted" {
		t.Errorf("import.rejected rejections = %v", rejected[0]["rejections"])
	}
	if completed := notificationsOf(t, catalog, contract.ImportCompleted); len(completed) != 1 || completed[0]["status"] != "not_an_upgrade" {
		t.Errorf("import.completed = %v", completed)
	}
}

// failPublish refuses the link after the Retire step ran.
type failPublish struct {
	mediaRoots
	err error
}

func (roots *failPublish) Commit(ctx context.Context, effect placement.Effect) (placement.Transfer, error) {
	retire := effect.BeforePublish
	effect.BeforePublish = func(published bool) error {
		if err := retire(published); err != nil {
			return err
		}
		return roots.err
	}
	return roots.mediaRoots.Commit(ctx, effect)
}

// A placement that fails after Retire restores the old file (IMP-047).
func TestTVImportUpgradeRestoresOnFailure(t *testing.T) {
	f, roots, row := journaledTVFixture(t, store.DatabaseConfig{})
	old := f.seedEpisodeFile("shows/tvdb-101/Season 01/Harbor.Signal.S01E02.1080p.HDTV.mkv", "")
	failed := errors.New("synthetic link failure")
	roots.mediaRoots = &failPublish{mediaRoots: roots.mediaRoots, err: failed}
	if err := f.work(f.start(workflow.TVImportAction)); !errors.Is(err, failed) {
		t.Fatalf("import = %v", err)
	}
	if content, err := os.ReadFile(filepath.Join(f.library, filepath.FromSlash(old.Path))); err != nil || string(content) != upgradeOldContent {
		t.Errorf("old file after a failed upgrade = %q, %v", content, err)
	}
	if _, err := os.Stat(f.destination(row)); !os.IsNotExist(err) {
		t.Errorf("new file published: %v", err)
	}
	if _, err := f.app.store.Catalog.CatalogFile.Get(t.Context(), old.ID); err != nil {
		t.Errorf("old MediaFile: %v", err)
	}
}

func TestTVRetireCleanKeepsOnlyCopyWhenPublicationDisappears(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		t.Parallel()
		f, _, row := journaledTVFixture(t, database)
		old := f.seedEpisodeFile(row.LibraryPath, "HDTV-1080p")
		f.run(workflow.TVImportAction)
		f.must(os.Remove(f.destination(row)))

		clean := f.start(importing.RetireCleanAction)
		if err := f.work(clean); !errors.Is(err, placement.ErrConflict) {
			t.Fatalf("clean with missing publication: %v", err)
		}
		blocked := f.want(download.PhaseImported, importing.CleanupConflictDetail)
		retired := filepath.Join(f.library, placement.RetiredName(filepath.FromSlash(old.Path), row.ID))
		content, err := os.ReadFile(retired)
		if err != nil || string(content) != upgradeOldContent {
			t.Fatalf("retired file = %q, %v", content, err)
		}
		source := filepath.Join(f.app.downloadDir, filepath.FromSlash(row.SourcePath))
		content, err = os.ReadFile(source)
		if err != nil || string(content) != tvImportContent {
			t.Fatalf("source file = %q, %v", content, err)
		}
		f.must(os.WriteFile(f.destination(row), content, 0600))
		_, err = f.app.store.State.DB.ExecContext(t.Context(), store.Bind(database.IsPostgres(),
			"UPDATE river_job SET state = 'retryable' WHERE id = ?"), clean.job.ID)
		f.must(err)
		web := f.http()
		response := f.retry(web, blocked.Version, web.owner)
		web.expect(response, http.StatusAccepted, "")
		if job := decode[gen.Job](t, response); job.Type != importing.RetireCleanAction {
			t.Fatalf("retry queued %s instead of journal cleanup", job.Type)
		}
		f.run(importing.RetireCleanAction)
		f.want(download.PhaseImported, "library_file_recorded")
		if _, err := os.Stat(retired); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("retired file after the user restored the publication: %v", err)
		}
	})
}
