package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/housekeeping"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent/qbtest"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
)

const orphanJobID = "SABnzbd_nzo_nzbfast123"

type orphanNZBFixture struct {
	mu                                       sync.Mutex
	queue                                    []string
	uptime                                   int
	incomplete, incompleteHistory, loseReply bool
	markerReads                              int
	historyHook                              func(int)
	historyName, hiddenName                  string
}

func (f *orphanNZBFixture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	q := r.URL.Query()
	switch q.Get("mode") {
	case "addfile":
		if f.loseReply {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintf(w, `{"status":true,"nzo_ids":[%q],"held":[]}`, orphanJobID)
	case "version":
		fmt.Fprintf(w, `{"nzbfast":%q}`, nzbfast.Version)
	case "queue":
		rows := make([]map[string]string, 0, len(f.queue))
		for i, marker := range f.queue {
			rows = append(rows, map[string]string{"filename": marker, "nzo_id": fmt.Sprintf("SABnzbd_nzo_nzbfast%d", i+1), "status": "Paused"})
		}
		total := len(rows)
		if f.incomplete {
			total++
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"queue": map[string]any{
			"slots": rows, "noofslots": len(rows), "noofslots_total": total,
		}})
	case "history":
		if q.Get("search") != "" {
			f.markerReads++
			if f.historyHook != nil {
				f.historyHook(f.markerReads)
			}
		}
		if f.incompleteHistory {
			fmt.Fprint(w, `{"history":{"noofslots":1,"slots":[]}}`)
		} else if f.historyName != "" {
			fmt.Fprintf(w, `{"history":{"noofslots":1,"slots":[{"name":%q,"nzo_id":%q,"status":"Completed"}]}}`, f.historyName, orphanJobID)
		} else {
			fmt.Fprint(w, `{"history":{"noofslots":0,"slots":[]}}`)
		}
	default:
		var call struct{ Method string }
		if r.URL.Path != "/jsonrpc" || json.NewDecoder(r.Body).Decode(&call) != nil {
			http.NotFound(w, r)
			return
		}
		switch call.Method {
		case "status":
			fmt.Fprintf(w, `{"id":1,"result":{"UpTimeSec":%d},"error":null}`, f.uptime)
		case "history":
			if f.hiddenName != "" {
				fmt.Fprintf(w, `{"id":1,"result":[{"NZBID":123,"NZBName":%q}],"error":null}`, f.hiddenName)
			} else {
				fmt.Fprint(w, `{"id":1,"result":[],"error":null}`)
			}
		default:
			http.NotFound(w, r)
		}
	}
}

func (f *orphanNZBFixture) change(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn()
}

func newOrphanNZBApp(t *testing.T, keepFailed bool) (*App, *orphanNZBFixture, string) {
	t.Helper()
	native := &orphanNZBFixture{uptime: 600}
	server := httptest.NewServer(native)
	t.Cleanup(server.Close)
	config := indexerTestConfig(t)
	config.NZBFastOrigin = server.URL
	config.NZBFastKeepFailed = keepFailed
	app := openTestApp(t, config)
	return app, native, config.LibraryDir
}

func addOrphanNZB(t *testing.T, app *App, marker string, phase download.Phase, acknowledged bool, edit func(*ent.DownloadCreate)) {
	t.Helper()
	movie := newTestMovie(t, app.store, moviecatalog.MovieInput{Title: marker, Year: 2020})
	err := app.store.Transact(t.Context(), func(tx *store.Tx) error {
		create := tx.Catalog.Download.Create().SetID(marker).SetNzbURL("fixture").SetReleaseTitle(marker).SetReleaseID(marker).
			SetAddIntent(true).SetUsenetTarget(app.nzbfastTarget).SetPhase(phase).SetRetention(download.RetentionRemoved).
			SetRemoval(download.RemovalRemoveData)
		if acknowledged {
			create.SetClientID(orphanJobID)
		}
		if edit != nil {
			edit(create)
		}
		if err := create.Exec(t.Context()); err != nil {
			return err
		}
		_, err := downloadrow.AddDownloadTargets(t.Context(), tx.Catalog, marker, movie.ItemSlotID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func orphanNZBFile(t *testing.T, root string, parts ...string) string {
	t.Helper()
	path := filepath.Join(append([]string{root}, parts...)...)
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestNZBFastQuarantinesAndPurgesAnAcknowledgedReleasedPayload(t *testing.T) {
	app, native, _ := newOrphanNZBApp(t, false)
	marker := uuid.NewString()
	addOrphanNZB(t, app, marker, download.PhaseFailed, true, nil)
	path := orphanNZBFile(t, app.downloadDir, nzbfast.Category, marker, "video.mkv")
	external := orphanNZBFile(t, app.downloadDir, nzbfast.Category, "external-with-erased-history", "video.mkv")
	unknown := orphanNZBFile(t, app.downloadDir, nzbfast.Category, uuid.NewString(), "video.mkv")
	collision := orphanNZBFile(t, app.downloadDir, nzbfast.Category, marker+".2", "video.mkv")
	other := orphanNZBFile(t, app.downloadDir, "another-app", "video.mkv")
	now := time.Now()
	old := now.Add(-48 * time.Hour)
	for _, changed := range []string{path, filepath.Dir(path)} {
		if err := os.Chtimes(changed, old, old); err != nil {
			t.Fatal(err)
		}
	}
	workers := app.downloadWorkers()
	if _, err := workers.CleanOrphans(t.Context(), now); !errors.Is(err, housekeeping.ErrIncomplete) {
		t.Fatalf("first run: %v", err)
	}
	if report, err := workers.CleanOrphans(t.Context(), now.Add(time.Hour)); err != nil || report.Quarantined != 0 {
		t.Fatalf("moved too young: %+v, %v", report, err)
	}
	movedAt := now.Add(25 * time.Hour)
	report, err := workers.CleanOrphans(t.Context(), movedAt)
	if err != nil || report.Quarantined != 1 || report.Unidentified[filepath.Dir(filepath.Dir(path))].Entries != 3 {
		t.Fatalf("quarantine: %+v, %v", report, err)
	}
	quarantined, err := filepath.Glob(filepath.Join(app.downloadDir, ".bonnyread-quarantine", "identified", "orphan-*", marker, "video.mkv"))
	if err != nil || len(quarantined) != 1 {
		t.Fatalf("quarantine path = %v, %v", quarantined, err)
	}
	assertFile(t, path, false)
	for _, path := range []string{external, unknown, collision, other} {
		assertFile(t, path, true)
	}
	if report, err = workers.CleanOrphans(t.Context(), movedAt.Add(6*24*time.Hour)); err != nil || report.Purged != 0 {
		t.Fatalf("purged too young: %+v, %v", report, err)
	}
	native.change(func() { native.historyName = marker })
	if report, err = workers.CleanOrphans(t.Context(), movedAt.Add(8*24*time.Hour)); err != nil || report.Purged != 0 {
		t.Fatalf("purged an item restored by the client: %+v, %v", report, err)
	}
	native.change(func() { native.historyName = "" })
	if report, err = workers.CleanOrphans(t.Context(), movedAt.Add(8*24*time.Hour)); err != nil || report.Purged != 1 {
		t.Fatalf("purge: %+v, %v", report, err)
	}
	assertFile(t, quarantined[0], false)
}

func TestNZBFastOrphanCleanupKeepsProtectedPayloads(t *testing.T) {
	for _, capture := range []string{
		"submitting", "submission_unknown", "downloading", "duplicate_held", "extracting",
		"processing", "import_blocked", "importing", "lost reply", "client queue", "client history",
		"hidden history", "removed without data", "kept retention", "removal turned off", "ignored",
		"wrong category", "changed client", "blocked cleanup", "missing target", "library hardlink", "library symlink", "source symlink",
		"library overlap", "other staging claim", "import evidence missing", "symlink in payload", "running temporary directory",
	} {
		t.Run(capture, func(t *testing.T) {
			app, native, library := newOrphanNZBApp(t, capture == "removal turned off")
			marker := uuid.NewString()
			category := nzbfast.Category
			phase := download.PhaseFailed
			if capture == "wrong category" {
				category = nzbfast.TVCategory
			}
			if capture == "import evidence missing" {
				phase = download.PhaseImported
			}
			if capture == "ignored" {
				phase = download.PhaseAbandoned
			}
			for _, live := range []download.Phase{download.PhaseSubmitting, download.PhaseSubmissionUnknown,
				download.PhaseDownloading, download.PhaseDuplicateHeld, download.PhaseExtracting,
				download.PhaseProcessing, download.PhaseImportBlocked, download.PhaseImporting} {
				if capture == string(live) {
					phase = live
				}
			}
			if capture == "lost reply" {
				native.change(func() { native.loseReply = true })
				if _, err := app.downloader.Add(t.Context(), marker, []byte("<nzb/>")); !errors.Is(err, nzbfast.ErrUncertain) {
					t.Fatalf("lost add: %v", err)
				}
			}
			addOrphanNZB(t, app, marker, phase, capture != "lost reply", func(create *ent.DownloadCreate) {
				switch capture {
				case "removed without data":
					create.SetRemoval(download.RemovalRemove)
				case "kept retention":
					create.SetRetention(download.RetentionStopped)
				case "ignored":
					create.SetDetail("user_ignored")
				case "changed client":
					create.SetUsenetTarget("different-target")
				case "blocked cleanup":
					create.SetRetentionDetail(downloads.DetailClientTargetChanged)
				}
			})
			if capture == "missing target" {
				if err := app.store.Catalog.Download.UpdateOneID(marker).ClearUsenetTarget().Exec(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			dir := marker
			if capture == "running temporary directory" {
				dir += ".partial"
			}
			path := orphanNZBFile(t, app.downloadDir, category, dir, "video.mkv")
			switch capture {
			case "client queue":
				native.change(func() { native.queue = []string{marker} })
			case "client history":
				native.change(func() { native.historyName = marker })
			case "hidden history":
				native.change(func() { native.hiddenName = marker })
			case "library hardlink":
				if err := os.Link(path, filepath.Join(library, "linked.mkv")); err != nil {
					t.Fatal(err)
				}
			case "library symlink":
				if err := os.Symlink(path, filepath.Join(library, "linked.mkv")); err != nil {
					t.Fatal(err)
				}
			case "source symlink":
				if err := os.Symlink(path, filepath.Join(app.downloadDir, category, "alias")); err != nil {
					t.Fatal(err)
				}
			case "symlink in payload":
				external := orphanNZBFile(t, app.downloadDir, "another-app", "video.mkv")
				if err := os.Symlink(external, filepath.Join(filepath.Dir(path), "linked.mkv")); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { assertFile(t, external, true) })
			case "library overlap":
				root := app.store.Catalog.RootFolder.Query().OnlyX(t.Context())
				if err := app.store.Catalog.RootFolder.UpdateOne(root).SetPath(filepath.Dir(path)).Exec(t.Context()); err != nil {
					t.Fatal(err)
				}
			case "other staging claim":
				addOrphanNZB(t, app, uuid.NewString(), download.PhaseExtracting, false, func(create *ent.DownloadCreate) {
					create.SetStagingPath(filepath.Dir(path))
				})
			}
			now := time.Now().Add(48 * time.Hour)
			workers := app.downloadWorkers()
			_, _ = workers.CleanOrphans(t.Context(), now)
			report, err := workers.CleanOrphans(t.Context(), now)
			if capture == "library overlap" {
				if !errors.Is(err, housekeeping.ErrLibraryOverlap) {
					t.Fatalf("overlap: %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if capture == "missing target" && report.Unidentified[filepath.Dir(filepath.Dir(path))].Entries != 0 {
				t.Fatalf("known Download reported as unidentified: %+v", report)
			}
			if report.Quarantined != 0 {
				t.Fatalf("changed: %+v", report)
			}
			assertFile(t, path, true)
		})
	}
}

func TestNZBFastOrphanCleanupRechecksListingsAndDownload(t *testing.T) {
	for _, failure := range []string{"incomplete queue", "incomplete history", "collapsed queue", "restart", "unresolved during run", "Download changed during run", "added during run", "file changed during run"} {
		t.Run(failure, func(t *testing.T) {
			app, native, _ := newOrphanNZBApp(t, false)
			marker := uuid.NewString()
			addOrphanNZB(t, app, marker, download.PhaseFailed, true, nil)
			path := orphanNZBFile(t, app.downloadDir, nzbfast.Category, marker, "video.mkv")
			if failure == "collapsed queue" {
				native.change(func() { native.queue = []string{"one", "two", "three"} })
			}
			now := time.Now().Add(48 * time.Hour)
			workers := app.downloadWorkers()
			if _, err := workers.CleanOrphans(t.Context(), now); !errors.Is(err, housekeeping.ErrIncomplete) {
				t.Fatalf("baseline: %v", err)
			}
			var actionErr error
			switch failure {
			case "incomplete queue":
				native.change(func() { native.incomplete = true })
			case "incomplete history":
				native.change(func() { native.incompleteHistory = true })
			case "collapsed queue":
				native.change(func() { native.queue = nil })
			case "restart":
				native.change(func() { native.uptime = 1 })
			default:
				native.change(func() {
					native.historyHook = func(read int) {
						if failure == "added during run" && read == 1 {
							native.queue = []string{marker}
						}
						if read != 2 {
							return
						}
						switch failure {
						case "unresolved during run":
							unresolved := uuid.NewString()
							actionErr = app.store.Catalog.Download.Create().SetID(unresolved).SetNzbURL("fixture").
								SetReleaseID(unresolved).SetReleaseTitle(unresolved).SetAddIntent(true).
								SetPhase(download.PhaseSubmissionUnknown).SetOutputPath(filepath.Dir(path)).Exec(t.Context())
						case "Download changed during run":
							actionErr = app.store.Catalog.Download.UpdateOneID(marker).SetRemoval(download.RemovalRemove).AddVersion(1).Exec(t.Context())
						case "file changed during run":
							actionErr = os.WriteFile(path, []byte("new contents"), 0o600)
						}
					}
				})
			}
			report, err := workers.CleanOrphans(t.Context(), now)
			var reads int
			native.change(func() { reads = native.markerReads })
			if actionErr != nil {
				t.Fatal(actionErr)
			}
			wantSkip := failure == "restart" || strings.HasSuffix(failure, "queue") || failure == "incomplete history"
			if (wantSkip && !errors.Is(err, housekeeping.ErrIncomplete)) || (!wantSkip && err != nil) || report.Quarantined != 0 {
				t.Fatalf("unsafe run: %+v, %v", report, err)
			}
			if !wantSkip && reads != 2 {
				t.Fatalf("expected two marker checks, got %d", reads)
			}
			assertFile(t, path, true)
		})
	}
}

func TestNZBFastAndTorrentOrphanCleanupBothHaveAVeto(t *testing.T) {
	app, native, _ := newOrphanNZBApp(t, false)
	client := qbtest.New(app.downloadDir, qbittorrent.Cookie)
	t.Cleanup(client.Close)
	configureFakeTorrent(t, app, client)
	marker := uuid.NewString()
	addOrphanNZB(t, app, marker, download.PhaseFailed, true, nil)
	path := orphanNZBFile(t, app.downloadDir, nzbfast.Category, marker, "video.mkv")
	connection, err := app.torrentClient(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	torrentMarker := uuid.NewString()
	movie := newTestMovie(t, app.store, moviecatalog.MovieInput{Title: "Orphan test", Year: 2020})
	err = app.store.Transact(t.Context(), func(tx *store.Tx) error {
		if err := tx.Catalog.Download.Create().SetID(torrentMarker).SetNzbURL("fixture").SetReleaseTitle("Torrent fixture").
			SetReleaseID("fixture:torrent").SetClientID(qbtest.Hash).SetTorrentTarget(connection.Target).
			SetPhase(download.PhaseFailed).SetRetention(download.RetentionRemoved).SetRemoval(download.RemovalRemoveData).
			Exec(t.Context()); err != nil {
			return err
		}
		_, err := downloadrow.AddDownloadTargets(t.Context(), tx.Catalog, torrentMarker, movie.ItemSlotID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	torrentPath := orphanNZBFile(t, app.downloadDir, nzbfast.Category, torrentMarker, "torrent.mkv")
	now := time.Now().Add(48 * time.Hour)
	workers := app.downloadWorkers()
	for range 2 {
		if _, err := workers.CleanOrphans(t.Context(), now); !errors.Is(err, housekeeping.ErrIncomplete) {
			t.Fatalf("baseline: %v", err)
		}
	}
	client.FailList(true)
	if _, err := workers.CleanOrphans(t.Context(), now); !errors.Is(err, housekeeping.ErrIncomplete) {
		t.Fatalf("torrent veto: %v", err)
	}
	client.FailList(false)
	native.change(func() { native.incomplete = true })
	if _, err := workers.CleanOrphans(t.Context(), now); !errors.Is(err, housekeeping.ErrIncomplete) {
		t.Fatalf("NZBFast veto: %v", err)
	}
	assertFile(t, path, true)
	native.change(func() { native.incomplete = false })
	report, err := workers.CleanOrphans(t.Context(), now)
	if err != nil || report.Quarantined != 2 {
		t.Fatalf("combined: %+v, %v", report, err)
	}
	assertFile(t, path, false)
	assertFile(t, torrentPath, false)
}
