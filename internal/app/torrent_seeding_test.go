package app

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"

	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/repo"

	"github.com/google/uuid"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/policy"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent/qbtest"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/blocklist"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/grabdecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/importop"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/searchintent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/torrentclient"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// seedingHarness grabs one torrent release through automatic grab and runs
// the application against the fake qBittorrent WebAPI.
type seedingHarness struct {
	*autograbHarness
	t    *testing.T
	ctx  context.Context
	fake *qbtest.Server
	id   string
}

func boolPointer(v bool) *bool { return &v }

func newSeedingHarness(t *testing.T, attributes map[string]string, private *bool, configure func(*ent.TorrentClientUpdateOne)) *seedingHarness {
	t.Helper()
	return newSeedingHarnessOn(t, store.DatabaseConfig{}, attributes, private, configure)
}

func newSeedingHarnessOn(t *testing.T, db store.DatabaseConfig, attributes map[string]string, private *bool, configure func(*ent.TorrentClientUpdateOne)) *seedingHarness {
	t.Helper()
	config := indexerTestConfig(t)
	config.Database = db
	h := newAutograbHarnessFor(t, openTestApp(t, config))
	linkImports(h.app)
	fake := qbtest.New(h.app.downloadDir, qbittorrent.Cookie)
	t.Cleanup(fake.Close)
	fake.SetPrivate(private)
	configureFakeTorrent(t, h.app, fake)
	update := h.app.store.Catalog.TorrentClient.UpdateOneID(torrenttransport.MovieClientID).SetSeedPollSeconds(1)
	if configure != nil {
		configure(update)
	}
	if err := update.Exec(t.Context()); err != nil {
		t.Fatal(err)
	}
	release := h.candidate(webAlpha, h.now)
	release.Release.Protocol = model.ProtocolTorrent
	release.Release.Download = "magnet:?xt=urn:btih:" + qbtest.Hash
	release.Release.Attributes = attributes
	result := h.run(grabdecision.SourceRss, h.now, release)
	if result.Grabbed == nil {
		t.Fatal("torrent release was not grabbed")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	t.Cleanup(cancel)
	if err := h.app.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := h.app.Stop(stop); err != nil {
			t.Error(err)
		}
	})
	s := &seedingHarness{autograbHarness: h, t: t, ctx: ctx, fake: fake, id: result.Grabbed.ID}
	waitUntil(t, ctx, func() bool {
		_, adds, _ := fake.Counts()
		return adds == 1
	})
	return s
}

func (s *seedingHarness) row() *ent.Download {
	s.t.Helper()
	row, err := s.app.store.Catalog.Download.Get(s.ctx, s.id)
	if err != nil {
		s.t.Fatal(err)
	}
	return row
}

func (s *seedingHarness) waitFor(condition func(*ent.Download) bool) *ent.Download {
	s.t.Helper()
	var last *ent.Download
	waitUntil(s.t, s.ctx, func() bool {
		row, err := s.app.store.Catalog.Download.Get(s.ctx, s.id)
		if err != nil {
			return false
		}
		last = row
		return condition(row)
	})
	return last
}

// importAndSeed completes the torrent and waits for the seeding manager to
// own the imported Download. It returns the payload and library paths.
func (s *seedingHarness) importAndSeed() (string, string) {
	s.t.Helper()
	payload := filepath.Join(s.fake.LastAdd().SavePath, "movie.mp4")
	if err := os.MkdirAll(filepath.Dir(payload), 0700); err != nil {
		s.t.Fatal(err)
	}
	if err := os.WriteFile(payload, []byte("movie payload"), 0600); err != nil {
		s.t.Fatal(err)
	}
	s.fake.SetState("uploading", 1, 0)
	row := s.waitFor(func(row *ent.Download) bool {
		return row.Phase == download.PhaseImported && row.Retention == download.RetentionSeeding && row.TorrentObservation != nil
	})
	root, err := libraryroots.DefaultMovieRoot(s.ctx, s.app.store.Catalog)
	if err != nil {
		s.t.Fatal(err)
	}
	return payload, filepath.Join(root.Path, row.LibraryPath)
}

// seedTo reports new seeding progress and waits until the manager read it.
func (s *seedingHarness) seedTo(ratio float64, seconds int64) *ent.Download {
	s.t.Helper()
	s.fake.SetSeeding(ratio, seconds)
	return s.waitFor(func(row *ent.Download) bool {
		observed := row.TorrentObservation
		return row.Retention != download.RetentionSeeding || (observed != nil && observed.Ratio == ratio && observed.SeedingSeconds == seconds)
	})
}

func TestTorrentSeedObligationCapturedAtGrab(t *testing.T) {
	h := newAutograbHarness(t)
	fake := qbtest.New(h.app.downloadDir, qbittorrent.Cookie)
	defer fake.Close()
	configureFakeTorrent(t, h.app, fake)
	if err := h.app.store.Catalog.TorrentClient.UpdateOneID(torrenttransport.MovieClientID).SetSeedMode(torrentclient.SeedModeRatioAndTime).
		SetSeedRatio(1.5).SetSeedSeconds(7200).Exec(h.ctx); err != nil {
		t.Fatal(err)
	}
	grab := func(title string, attributes map[string]string) *ent.Download {
		t.Helper()
		release := h.candidate(title, h.now)
		release.Release.Protocol = model.ProtocolTorrent
		release.Release.Download = "magnet:?xt=urn:btih:" + qbtest.Hash
		release.Release.Attributes = attributes
		result := h.run(grabdecision.SourceRss, h.now, release)
		if result.Grabbed == nil {
			t.Fatalf("%s was not grabbed", title)
		}
		return result.Grabbed
	}
	indexer := grab(webAlpha, map[string]string{"minimumratio": "0.8", "minimumseedtime": "172800", "seeders": "12"})
	want := model.SeedObligation{Mode: model.SeedRatioAndTime, MinRatio: 0.8, MinSeconds: 172800, Source: "indexer"}
	if indexer.SeedObligation == nil || *indexer.SeedObligation != want {
		t.Fatalf("indexer obligation = %+v", indexer.SeedObligation)
	}
	if indexer.TorrentTarget == "" {
		t.Fatal("torrent target was not recorded")
	}
	// Changing the client defaults later must not change the captured value.
	if err := h.app.store.Catalog.TorrentClient.UpdateOneID(torrenttransport.MovieClientID).SetSeedRatio(9).SetSeedMode(torrentclient.SeedModeTimeOnly).Exec(h.ctx); err != nil {
		t.Fatal(err)
	}
	stored, err := h.app.store.Catalog.Download.Get(h.ctx, indexer.ID)
	if err != nil || *stored.SeedObligation != want {
		t.Fatalf("captured obligation changed: %+v %v", stored.SeedObligation, err)
	}
	if _, err := h.app.store.Catalog.Download.Delete().Exec(h.ctx); err != nil {
		t.Fatal(err)
	}
	// Without indexer values, the client defaults at grab time apply.
	defaults := grab(webBeta, nil)
	if defaults.SeedObligation == nil || *defaults.SeedObligation != (model.SeedObligation{Mode: model.SeedTimeOnly, MinRatio: 9, MinSeconds: 7200, Source: "default"}) {
		t.Fatalf("default obligation = %+v", defaults.SeedObligation)
	}

	// A search verdict carries the policy to an interactive grab.
	verdict := evaluation.ReleaseVerdict(h.ctx, "id", "indexer", acquisition.Release{Protocol: model.ProtocolTorrent, Title: webAlpha,
		Attributes: map[string]string{"minimumratio": "1", "minimumseedtime": "3600"}}, h.app.releaseParser, nil, nil, evaluate.Target{}, evaluate.Options{}, 0, 0, true, downloads.TorrentEvaluationTarget)
	if verdict.Seed == nil || *verdict.Seed.MinRatio != 1 || *verdict.Seed.MinSeconds != 3600 {
		t.Fatalf("search verdict seed policy = %+v", verdict.Seed)
	}
}

func TestTorrentSeedGoalPerObligationMode(t *testing.T) {
	attributes := map[string]string{"minimumratio": "1", "minimumseedtime": "3600"}
	type step struct {
		ratio   float64
		seconds int64
		removed bool
	}
	for _, tc := range []struct {
		mode  torrentclient.SeedMode
		steps []step
	}{
		{torrentclient.SeedModeRatioOrTime, []step{{0.5, 60, false}, {1, 60, true}}},
		{torrentclient.SeedModeRatioOrTime, []step{{0.2, 1800, false}, {0.2, 3600, true}}},
		{torrentclient.SeedModeRatioAndTime, []step{{2, 60, false}, {0.5, 7200, false}, {1, 3600, true}}},
		{torrentclient.SeedModeTimeOnly, []step{{5, 60, false}, {0, 3600, true}}},
	} {
		t.Run(string(tc.mode), func(t *testing.T) {
			s := newSeedingHarness(t, attributes, boolPointer(false), func(update *ent.TorrentClientUpdateOne) {
				update.SetSeedMode(tc.mode)
			})
			s.importAndSeed()
			if got := s.row().SeedObligation; got == nil || got.Mode != string(tc.mode) || got.MinRatio != 1 || got.MinSeconds != 3600 {
				t.Fatalf("obligation = %+v", got)
			}
			for _, step := range tc.steps {
				row := s.seedTo(step.ratio, step.seconds)
				if !step.removed {
					if row.Retention != download.RetentionSeeding || !s.fake.Present() {
						t.Fatalf("ratio %v, %ds: removed before the obligation was met (%s)", step.ratio, step.seconds, row.Retention)
					}
					continue
				}
				row = s.waitFor(func(row *ent.Download) bool { return row.Retention == download.RetentionRemoved })
				if s.fake.Present() || row.DataDeleted || row.RetentionDetail != downloads.RetentionRemoved || row.Phase != download.PhaseImported {
					t.Fatalf("goal removal = %+v", row)
				}
			}
		})
	}
}

func TestTorrentRemovalPolicyAndHardlinkGuard(t *testing.T) {
	met := map[string]string{"minimumratio": "1", "minimumseedtime": "0"}
	t.Run("remove keeps data", func(t *testing.T) {
		s := newSeedingHarness(t, met, boolPointer(false), nil)
		payload, library := s.importAndSeed()
		s.fake.SetSeeding(1, 10)
		row := s.waitFor(func(row *ent.Download) bool { return row.Retention == download.RetentionRemoved })
		if _, _, deletes := s.fake.Counts(); deletes != 1 || s.fake.DataDeletes() != 0 || row.DataDeleted {
			t.Fatalf("deletes=%d data=%d", deletes, s.fake.DataDeletes())
		}
		assertFile(t, payload, true)
		assertFile(t, library, true)
	})
	t.Run("remove_data is demoted while a hardlink shares the data", func(t *testing.T) {
		s := newSeedingHarness(t, met, boolPointer(false), func(update *ent.TorrentClientUpdateOne) {
			update.SetRemoval(torrentclient.RemovalRemoveData)
		})
		payload, library := s.importAndSeed()
		assertSameFile(t, payload, library)
		s.fake.SetSeeding(1, 10)
		row := s.waitFor(func(row *ent.Download) bool { return row.Retention == download.RetentionRemoved })
		if s.fake.DataDeletes() != 0 || row.DataDeleted || row.RetentionDetail != downloads.RetentionKeptLinked {
			t.Fatalf("hardlinked data removed: %+v", row)
		}
		assertFile(t, payload, true)
		assertFile(t, library, true)
	})
	t.Run("remove_data with linked data allowed", func(t *testing.T) {
		s := newSeedingHarness(t, met, boolPointer(false), func(update *ent.TorrentClientUpdateOne) {
			update.SetRemoval(torrentclient.RemovalRemoveData).SetRemoveLinkedData(true)
		})
		payload, library := s.importAndSeed()
		s.fake.SetSeeding(1, 10)
		row := s.waitFor(func(row *ent.Download) bool { return row.Retention == download.RetentionRemoved })
		if s.fake.DataDeletes() != 1 || !row.DataDeleted || row.RetentionDetail != downloads.RetentionRemovedData {
			t.Fatalf("data removal = %+v", row)
		}
		assertFile(t, payload, false)
		// The library file is never touched: its hardlink keeps the content.
		data, err := os.ReadFile(library)
		if err != nil || string(data) != "movie payload" {
			t.Fatalf("library file changed: %q %v", data, err)
		}
	})
	t.Run("remove_data once the library no longer shares the data", func(t *testing.T) {
		s := newSeedingHarness(t, met, boolPointer(false), func(update *ent.TorrentClientUpdateOne) {
			update.SetRemoval(torrentclient.RemovalRemoveData)
		})
		payload, library := s.importAndSeed()
		// The library file was replaced by a separate copy (for example an
		// upgrade or a copy import): no storage is shared any more.
		if err := os.Remove(library); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(library, []byte("movie payload"), 0600); err != nil {
			t.Fatal(err)
		}
		// The replacing import records its own provenance, which drops the
		// file's link to this Download (DLD-096).
		if err := s.app.store.Catalog.CatalogFile.Update().Where(catalogfile.DownloadIDEQ(s.id)).ClearDownloadID().Exec(s.ctx); err != nil {
			t.Fatal(err)
		}
		s.fake.SetSeeding(1, 10)
		row := s.waitFor(func(row *ent.Download) bool { return row.Retention == download.RetentionRemoved })
		if s.fake.DataDeletes() != 1 || !row.DataDeleted {
			t.Fatalf("unlinked data was kept: %+v", row)
		}
		assertFile(t, payload, false)
		assertFile(t, library, true)
		if files, err := catalogrow.MovieFilesOf(s.ctx, s.app.store.Catalog, s.movie); err != nil || len(files) == 0 {
			t.Fatalf("library record changed: %v", err)
		}
	})
	t.Run("a removal interrupted after the client call", func(t *testing.T) {
		s := newSeedingHarness(t, map[string]string{"minimumratio": "5"}, boolPointer(false), nil)
		payload, library := s.importAndSeed()
		// The client deleted the torrent and its data, but the database
		// write was lost: only the pending removal is recorded.
		s.fake.FailList(true)
		// Like every writer, bump the version, so a seed run that read the row
		// before this write cannot overwrite it and retries with a fresh read.
		if err := s.app.store.Catalog.Download.UpdateOneID(s.id).SetRemoval(download.RemovalRemoveData).AddVersion(1).Exec(s.ctx); err != nil {
			t.Fatal(err)
		}
		s.fake.Drop()
		if err := os.Remove(payload); err != nil {
			t.Fatal(err)
		}
		s.fake.FailList(false)
		row := s.waitFor(func(row *ent.Download) bool { return row.Retention == download.RetentionRemoved })
		if !row.DataDeleted || row.RetentionDetail != downloads.RetentionRemovedData {
			t.Fatalf("recovered removal = %+v", row)
		}
		assertFile(t, library, true)
	})
	t.Run("a torrent removed in the client vanishes", func(t *testing.T) {
		s := newSeedingHarness(t, map[string]string{"minimumratio": "5"}, boolPointer(false), nil)
		s.importAndSeed()
		s.fake.Drop()
		// One missing listing only counts an absence (DLD-039).
		row := s.waitFor(func(row *ent.Download) bool { return row.AbsentPolls > 0 })
		if row.Retention != download.RetentionSeeding || row.AbsentSince == nil {
			t.Fatalf("after one absence = %+v", row)
		}
		// Backdate the run so the next checks complete the three polls
		// spanning three minutes. A check may rewrite absent_since from a read
		// taken before the backdate, so it is applied until the row vanishes.
		backdated := time.Now().Add(-repo.VanishSpan - time.Minute)
		row = s.waitFor(func(row *ent.Download) bool {
			if row.Retention != download.RetentionVanished && row.AbsentSince != nil && row.AbsentSince.After(backdated) {
				_ = s.app.store.Catalog.Download.UpdateOneID(s.id).Where(download.AbsentPollsGT(0)).SetAbsentSince(backdated).Exec(s.ctx)
			}
			return row.Retention == download.RetentionVanished
		})
		if row.RetentionDetail != repo.DetailVanished || row.Phase != download.PhaseImported || row.AbsentPolls != 0 {
			t.Fatalf("vanished = %+v", row)
		}
	})
}

// autoSearchIndexer adds an indexer that automatic search uses. Its origin
// refuses connections, so the redownload search ends quickly.
func autoSearchIndexer(t *testing.T, app *App) {
	t.Helper()
	closed := httptest.NewServer(nil)
	closed.Close()
	if err := app.store.Catalog.Indexer.Create().SetID(uuid.NewString()).SetName("Redownload").SetDriver("torznab").
		SetBaseURL(closed.URL).SetMovieCategories([]int{2000}).SetTags([]string{}).SetSearchParameters(map[string][]string{}).
		SetLimits(acquisition.Limits{}).SetEnableRss(false).Exec(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestTorrentFailuresBlocklistAndSearchAgain(t *testing.T) {
	for _, tc := range []struct {
		name     string
		private  *bool
		fail     func(*seedingHarness)
		reason   string
		expiring bool
		removal  *download.Removal
		detail   string
	}{
		{name: "public stall", private: boolPointer(false), fail: func(s *seedingHarness) { s.fake.SetState("stalledDL", 0.4, 600) },
			reason: "no_progress", expiring: true, removal: ptr(download.RemovalRemoveData), detail: downloads.RetentionRemovedData},
		{name: "private stall", private: boolPointer(true), fail: func(s *seedingHarness) { s.fake.SetState("stalledDL", 0.4, 600) },
			reason: "no_progress", detail: downloads.RetentionKeptFailure},
		{name: "public errored torrent", private: boolPointer(false), fail: func(s *seedingHarness) { s.fake.SetState("error", 0.4, 600) },
			reason: "torrent_error", removal: ptr(download.RemovalRemoveData), detail: downloads.RetentionRemovedData},
		{name: "unknown privacy errored torrent", fail: func(s *seedingHarness) { s.fake.SetState("error", 0.4, 600) },
			reason: "torrent_error", detail: downloads.RetentionKeptFailure},
		{name: "missing files", private: boolPointer(false), fail: func(s *seedingHarness) { s.fake.SetState("missingFiles", 0.4, 600) },
			reason: "missing_files", removal: ptr(download.RemovalRemove), detail: downloads.RetentionRemoved},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSeedingHarness(t, nil, tc.private, func(update *ent.TorrentClientUpdateOne) {
				update.SetStallPublicSeconds(3).SetStallPrivateSeconds(3)
			})
			// The default no-progress policies carry the stall thresholds.
			if err := s.app.store.Transact(t.Context(), func(tx *store.Tx) error { return downloads.SyncStallPolicies(t.Context(), tx, 3, 3) }); err != nil {
				t.Fatal(err)
			}
			autoSearchIndexer(t, s.app)
			before := time.Now()
			tc.fail(s)
			row := s.waitFor(func(row *ent.Download) bool { return row.Phase == download.PhaseFailed })
			if row.Detail != tc.reason || row.FailedAt == nil {
				t.Fatalf("failure = %s (%v)", row.Detail, row.FailedAt)
			}
			if tc.reason == "no_progress" && row.NoProgressSeconds < 3 {
				t.Fatalf("no-progress clock = %d", row.NoProgressSeconds)
			}
			entry, err := s.app.store.Catalog.Blocklist.Query().Where(blocklist.DownloadIDEQ(row.ID)).Only(s.ctx)
			if err != nil || entry.Reason != tc.reason || entry.Protocol != blocklist.ProtocolTorrent ||
				entry.InfoHash != strings.ToLower(qbtest.Hash) || len(entry.Targets) != 1 || entry.Targets[0].ItemID != s.movie {
				t.Fatalf("blocklist entry = %+v %v", entry, err)
			}
			if tc.expiring {
				want := before.Add(30 * 24 * time.Hour)
				if entry.ExpiresAt == nil || entry.ExpiresAt.Before(want.Add(-time.Minute)) || entry.ExpiresAt.After(want.Add(time.Minute)) {
					t.Fatalf("expiry = %v, want about %v", entry.ExpiresAt, want)
				}
			} else if entry.ExpiresAt != nil {
				t.Fatalf("permanent entry expires at %v", entry.ExpiresAt)
			}
			searches, err := s.app.store.Catalog.SearchIntent.Query().Where(searchintent.ItemIDEQ(s.movie),
				searchintent.LaneEQ(searchintent.LaneRedownload)).Count(s.ctx)
			if err != nil || searches != 1 {
				t.Fatalf("redownload searches = %d (%v)", searches, err)
			}
			if tc.removal == nil {
				if row.Retention != download.RetentionSeeding || row.Removal != nil || row.RetentionDetail != tc.detail || !s.fake.Present() {
					t.Fatalf("kept failure = %+v", row)
				}
				return
			}
			row = s.waitFor(func(row *ent.Download) bool { return row.Retention == download.RetentionRemoved })
			if *row.Removal != *tc.removal || row.RetentionDetail != tc.detail || row.DataDeleted != (*tc.removal == download.RemovalRemoveData) || s.fake.Present() {
				t.Fatalf("failure removal = %+v", row)
			}
		})
	}
}

func TestTorrentRedownloadRecurrenceGuard(t *testing.T) {
	h := newAutograbHarness(t)
	autoSearchIndexer(t, h.app)
	now := time.Now().UTC()
	// Failures count per target (DLD-048), so each failed download targets the movie's slot.
	slot, err := h.app.store.Catalog.ItemSlot.Query().Where(itemslot.ItemIDEQ(h.movie)).Only(h.ctx)
	if err != nil {
		t.Fatal(err)
	}
	for i := range downloads.RedownloadLimit {
		id := uuid.NewString()
		if err := h.app.store.Catalog.Download.Create().SetID(id).SetReleaseID(uuid.NewString()).
			SetReleaseTitle(webAlpha).SetNzbURL("magnet:?xt=urn:btih:x").SetPhase(download.PhaseFailed).
			SetFailedAt(now.Add(-time.Duration(i) * time.Hour)).Exec(h.ctx); err != nil {
			t.Fatal(err)
		}
		if err := h.app.store.Transact(h.ctx, func(tx *store.Tx) error {
			_, err := downloadrow.AddDownloadTargets(h.ctx, tx.Catalog, id, slot.ID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	// A redownload is a redownload-lane intent of the search queue (DLD-111).
	searches := func() int {
		count, err := h.app.store.Catalog.SearchIntent.Query().Where(searchintent.LaneEQ(searchintent.LaneRedownload)).Count(h.ctx)
		if err != nil {
			t.Fatal(err)
		}
		return count
	}
	if err := h.app.store.Transact(h.ctx, func(tx *store.Tx) error { return h.app.movieSearch().RequestRedownload(h.ctx, tx, h.movie, now) }); err != nil {
		t.Fatal(err)
	}
	if got := searches(); got != 0 {
		t.Fatalf("recurrence guard allowed %d searches", got)
	}
	// Outside the window the failures no longer count.
	if err := h.app.store.Transact(h.ctx, func(tx *store.Tx) error {
		return h.app.movieSearch().RequestRedownload(h.ctx, tx, h.movie, now.Add(downloads.RedownloadWindow+time.Hour))
	}); err != nil {
		t.Fatal(err)
	}
	if got := searches(); got != 1 {
		t.Fatalf("searches after the window = %d", got)
	}
}

func assertFile(t *testing.T, path string, exists bool) {
	t.Helper()
	_, err := os.Stat(path)
	if exists && err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	if !exists && !os.IsNotExist(err) {
		t.Fatalf("%s still exists (%v)", path, err)
	}
}

func assertSameFile(t *testing.T, a, b string) {
	t.Helper()
	left, leftErr := os.Stat(a)
	right, rightErr := os.Stat(b)
	if leftErr != nil || rightErr != nil || !os.SameFile(left, right) {
		t.Fatalf("%s and %s do not share an inode: %v, %v", a, b, leftErr, rightErr)
	}
}

func TestTorrentSeedingSettings(t *testing.T) {
	app := openIndexerTestApp(t)
	fake := qbtest.New(app.downloadDir, qbittorrent.Bearer)
	defer fake.Close()
	configureFakeTorrent(t, app, fake)
	got, err := app.GetTorrentClient(t.Context())
	if err != nil || got.Seeding == nil || *got.Seeding != defaultSeedingSettings() {
		t.Fatalf("defaults = %+v %v", got.Seeding, err)
	}
	custom := gen.TorrentSeedingSettings{Removal: gen.TorrentSeedingSettingsRemovalRemoveData, RemoveLinkedData: true,
		SeedMode: gen.TimeOnly, SeedRatio: 0, SeedSeconds: 3600, StallPublicSeconds: 600, StallPrivateSeconds: 7200, SeedPollSeconds: 60}
	config := fake.Config()
	input := gen.TorrentClientInput{Url: ptr(config.URL), Mode: gen.TorrentClientMode(config.Mode), Secret: &config.Secret, Seeding: &custom}
	if saved, err := app.ReplaceTorrentClient(t.Context(), input); err != nil || *saved.Seeding != custom {
		t.Fatalf("saved = %+v %v", saved.Seeding, err)
	}
	// Credentials can be replaced without resending the seeding settings.
	input.Seeding = nil
	if saved, err := app.ReplaceTorrentClient(t.Context(), input); err != nil || *saved.Seeding != custom {
		t.Fatalf("seeding settings were not kept: %+v %v", saved.Seeding, err)
	}
	if got, err := app.GetTorrentClient(t.Context()); err != nil || *got.Seeding != custom {
		t.Fatalf("read back = %+v %v", got.Seeding, err)
	}
	invalid := custom
	invalid.StallPublicSeconds = 59
	input.Seeding = &invalid
	if _, err := app.ReplaceTorrentClient(t.Context(), input); err == nil {
		t.Fatal("a stall threshold below one minute was accepted")
	}
	invalid = custom
	invalid.SeedMode = "window"
	if _, err := app.ReplaceTorrentClient(t.Context(), input); err == nil {
		t.Fatal("an unknown obligation mode was accepted")
	}
}

func TestTorrentActivityBody(t *testing.T) {
	settings := policy.Defaults()
	if downloads.TorrentBody(&ent.Download{Phase: download.PhaseImported}, settings) != nil {
		t.Fatal("a Usenet download has torrent state")
	}
	observed := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	seeding := &ent.Download{Phase: download.PhaseImported, TorrentTarget: "x", Retention: download.RetentionSeeding,
		SeedObligation:     &model.SeedObligation{Mode: model.SeedRatioOrTime, MinRatio: 1, MinSeconds: 7200, Source: "indexer"},
		TorrentObservation: &model.TorrentObservation{State: "uploading", Progress: 1, Ratio: 0.25, SeedingSeconds: 1800, Seeds: 3, Peers: 2},
		Private:            boolPointer(true), ObservedAt: &observed}
	body := downloads.TorrentBody(seeding, settings)
	if body["retention"] != download.RetentionSeeding || body["ratio"] != 0.25 || body["seedingSeconds"] != int64(1800) ||
		body["remainingRatio"] != 0.75 || body["remainingSeconds"] != int64(5400) || body["obligationMet"] != false || body["private"] != true {
		t.Fatalf("seeding body = %+v", body)
	}
	if _, ok := body["stallAfterSeconds"]; ok {
		t.Fatal("an imported download shows a stall threshold")
	}
	downloading := &ent.Download{Phase: download.PhaseDownloading, TorrentTarget: "x", Retention: download.RetentionActive,
		NoProgressSeconds: 600, Private: boolPointer(false)}
	body = downloads.TorrentBody(downloading, settings)
	if body["noProgressSeconds"] != int64(600) || body["stallAfterSeconds"] != int64(21600) {
		t.Fatalf("downloading body = %+v", body)
	}
	downloading.Private = nil
	if body = downloads.TorrentBody(downloading, settings); body["stallAfterSeconds"] != int64(86400) {
		t.Fatalf("unknown privacy threshold = %v", body["stallAfterSeconds"])
	}
}

// TestTorrentPollAbsenceAbandonsDownload covers DLD-039 from the client poll:
// a Download the listing shows again ends its absence run, and one missing
// from three complete listings over three minutes is abandoned as vanished.
func TestTorrentPollAbsenceAbandonsDownload(t *testing.T) {
	s := newSeedingHarness(t, nil, boolPointer(false), nil)
	row := s.waitFor(func(row *ent.Download) bool { return row.Phase == download.PhaseDownloading && row.TorrentTarget != "" })
	empty := dlclient.Snapshot{OK: true, Complete: true}
	listed := dlclient.Snapshot{OK: true, Complete: true, Items: []dlclient.Observation{{Ref: "other", Marker: s.id}}}
	absences := func(snapshot dlclient.Snapshot, at time.Time, want func(*ent.Download) bool) *ent.Download {
		t.Helper()
		// The observer may move the row between the read and the CAS; the
		// listing is applied until the row reflects it.
		var last *ent.Download
		waitUntil(t, s.ctx, func() bool {
			if err := s.app.downloadWorkers().RecordClientAbsences(s.ctx, row.TorrentTarget, snapshot, at); err != nil {
				t.Fatal(err)
			}
			last = s.row()
			return want(last)
		})
		return last
	}
	base := time.Now()
	absences(empty, base, func(row *ent.Download) bool { return row.AbsentPolls == 1 })
	// Presence is by marker, whatever the hash.
	absences(listed, base.Add(time.Minute), func(row *ent.Download) bool { return row.AbsentPolls == 0 && row.AbsentSince == nil })
	absences(empty, base.Add(2*time.Minute), func(row *ent.Download) bool { return row.AbsentPolls == 1 })
	absences(empty, base.Add(3*time.Minute), func(row *ent.Download) bool { return row.AbsentPolls == 2 })
	// Three polls but under three minutes: not yet.
	if got := s.row(); got.Phase != download.PhaseDownloading {
		t.Fatalf("vanished early: %+v", got)
	}
	got := absences(empty, base.Add(5*time.Minute+time.Second), func(row *ent.Download) bool { return row.Phase == download.PhaseAbandoned })
	if got.Retention != download.RetentionVanished || got.Detail != repo.DetailVanished {
		t.Fatalf("abandoned = %+v", got)
	}
}

func TestDetachedTorrentRemovesDataWithoutDeletingKeptFiles(t *testing.T) {
	for _, inPlace := range []bool{false, true} {
		name := "kept hardlink"
		if inPlace {
			name = "kept in-place file"
		}
		t.Run(name, func(t *testing.T) {
			s := newSeedingHarness(t, nil, boolPointer(false), func(update *ent.TorrentClientUpdateOne) {
				update.SetRemoval(torrentclient.RemovalRemoveData).
					SetSeedMode(torrentclient.SeedModeRatioOrTime).SetSeedRatio(2).SetSeedSeconds(0)
			})
			payload, library := s.importAndSeed()
			assertSameFile(t, payload, library)
			c := s.app.store.Catalog
			waitUntil(t, s.ctx, func() bool {
				busy, err := c.ImportOp.Query().Where(importop.OwnerEQ(s.id),
					importop.StateNotIn(importop.StateDone, importop.StateFailed)).Exist(s.ctx)
				return err == nil && !busy
			})
			original := c.CatalogFile.Query().Where(catalogfile.DownloadIDEQ(s.id)).OnlyX(s.ctx)
			owner := c.TitleSlot.GetX(s.ctx, *original.TitleSlotID).TitleID
			if inPlace {
				// A read-only in-place library already uses the client
				// path. Its file record survives removal of the Title.
				root := c.RootFolder.Create().SetID("torrent-payload-library").SetPath(filepath.Dir(payload)).
					SetMarker(uuid.New()).SetMediaKind("movie").SetReadOnly(true).SaveX(s.ctx)
				c.CatalogFile.Create().SetRootFolderID(root.ID).SetTitleSlotID(*original.TitleSlotID).
					SetPath(filepath.Base(payload)).SetSizeBytes(original.SizeBytes).SetDownloadID(s.id).
					SetTransfer(catalogfile.TransferInPlace).ExecX(s.ctx)
			}
			ctx := httpapi.WithPrincipal(s.ctx, access.Principal{UserID: "fixture-owner", Grants: []string{"*"}, CredentialKind: access.CredentialSession, CredentialID: "fixture"})
			if err := s.app.RemoveLibraryTitle(ctx, owner, gen.RemoveLibraryTitleParams{}); err != nil {
				t.Fatal(err)
			}
			if got := s.row(); got.Detail != model.DownloadTitleRemoved || got.Retention != download.RetentionSeeding {
				t.Fatalf("detached torrent: %+v", got)
			}
			s.fake.SetSeeding(2, 15)
			waitUntil(t, s.ctx, func() bool {
				_, err := c.Download.Get(s.ctx, s.id)
				return ent.IsNotFound(err)
			})
			wantDataDeletes := 1
			if inPlace {
				wantDataDeletes = 0
			}
			if got := s.fake.DataDeletes(); got != wantDataDeletes {
				t.Fatalf("client data deletes = %d", got)
			}
			assertFile(t, payload, inPlace)
			assertFile(t, library, true)
			files := c.CatalogFile.Query().Where(catalogfile.DownloadIDEQ(s.id)).AllX(s.ctx)
			for _, file := range files {
				if file.TitleSlotID != nil {
					t.Fatalf("kept file is still mapped: %+v", file)
				}
			}
		})
	}
}
