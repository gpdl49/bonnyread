package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	"github.com/gpdl49/bonnyread/internal/domain/profiles"
	"github.com/gpdl49/bonnyread/internal/kinds/movie"
	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/delayprofile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/grabdecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pendinggrab"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func TestVideoPolicyEditResolvesMovieHold(t *testing.T) {
	for _, tc := range []struct {
		name        string
		delay       time.Duration
		onlyTorrent bool
		want        grabdecision.Verdict
	}{
		{"release", 0, false, grabdecision.VerdictGrabbed},
		{"keep", 2 * time.Hour, false, grabdecision.VerdictHeld},
		{"refuse", 0, true, grabdecision.VerdictRejected},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkPlatformEngines(t, func(t *testing.T, db store.DatabaseConfig) {
				cfg := indexerTestConfig(t)
				cfg.Database = db
				h := newAutograbHarnessFor(t, openTestApp(t, cfg))
				h.useDelay(time.Hour)
				candidate := h.candidate(webAlpha, h.now)
				h.run(grabdecision.SourceRss, h.now, candidate)
				if got := h.latest(webAlpha); got.Verdict != grabdecision.VerdictHeld {
					t.Fatalf("initial verdict = %s", got.Verdict)
				}
				old := h.latest(webAlpha)
				changeVideoDelay(t, h, tc.delay, tc.onlyTorrent)
				ctx, cancel := context.WithTimeout(h.ctx, 25*time.Second)
				defer cancel()
				if err := h.app.Start(ctx); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					defer cancel()
					_ = h.app.Stop(stop)
				})
				waitUntil(t, ctx, func() bool { return h.latest(webAlpha).ID > old.ID })
				current := h.latest(webAlpha)
				if current.Source != grabdecision.SourceResolve || current.Verdict != tc.want ||
					current.ProfileGeneration <= old.ProfileGeneration {
					t.Fatalf("resolved decision = %+v, want %s on a newer policy generation", current, tc.want)
				}
				wantHolds := 0
				if tc.want == grabdecision.VerdictHeld {
					wantHolds = 1
				}
				if got := h.app.store.Catalog.PendingGrab.Query().CountX(h.ctx); got != wantHolds {
					t.Fatalf("pending = %d, want %d", got, wantHolds)
				}
			})
		})
	}
}

func TestVideoPolicyEditTenThousandHolds(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, db store.DatabaseConfig) {
		cfg := indexerTestConfig(t)
		cfg.Database = db
		h := newAutograbHarnessFor(t, openTestApp(t, cfg))
		h.useDelay(time.Hour)
		catalog := h.app.store.Catalog
		type slot struct {
			id      int64
			release string
		}
		slots := make([]slot, 250)
		for i := range slots {
			name := fmt.Sprintf("Lantern Fixture %03d", i)
			row := newTestMovie(t, h.app.store, moviecatalog.MovieInput{Title: name, Year: 2024})
			slots[i] = slot{id: row.ID, release: fmt.Sprintf("Lantern.Fixture.%03d.2024.1080p.WEB-DL.H264-Crew", i)}
		}
		for offset := 0; offset < 10_000; offset += 100 {
			batch := make([]*ent.PendingGrabCreate, 0, 100)
			for i := offset; i < offset+100; i++ {
				key := fmt.Sprintf("synthetic-%05d", i)
				target := slots[i%len(slots)]
				batch = append(batch, catalog.PendingGrab.Create().SetItemID(target.id).SetSlot(Slot).SetTitle(target.release).
					SetReleaseKey(key).SetRelease(model.IndexerRelease{Title: target.release, Size: 1 << 30, PublishedAt: h.now,
					Download: "http://indexer.invalid/api?t=get&id=" + key}).
					SetIndexerID(h.indexer).SetSource(pendinggrab.SourceRss).SetReason(pendinggrab.ReasonDelay).
					SetFirstSeenAt(h.now).SetWindowStart(h.now).SetDueAt(h.now.Add(time.Hour)))
			}
			if err := catalog.PendingGrab.CreateBulk(batch...).Exec(h.ctx); err != nil {
				t.Fatal(err)
			}
		}
		start := time.Now()
		changeVideoDelay(t, h, 2*time.Hour, false)
		t.Logf("delay profile edit with 10,000 holds committed in %s", time.Since(start))
		jobs, err := h.app.store.Queue.JobList(h.ctx, river.NewJobListParams().Kinds("profile_holds_changed"))
		if err != nil || len(jobs.Jobs) != 1 {
			t.Fatalf("expected one sweep job, got %+v, %v", jobs, err)
		}
		if count := catalog.PendingGrab.Query().CountX(h.ctx); count != 10_000 {
			t.Fatalf("policy write touched holds: %d left", count)
		}

		// A hang guard: SQLite needs about 90 seconds under the race detector.
		ctx, cancel := context.WithTimeout(h.ctx, 4*time.Minute)
		defer cancel()
		if err := h.app.Start(ctx); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = h.app.Stop(stop)
		})
		active := river.NewJobListParams().Kinds("profile_holds_changed").States(
			rivertype.JobStateAvailable, rivertype.JobStateScheduled, rivertype.JobStateRunning,
			rivertype.JobStateRetryable, rivertype.JobStatePending,
		).First(1)
		waitUntil(t, ctx, func() bool {
			batches, err := h.app.store.Queue.JobList(ctx, active)
			return err == nil && len(batches.Jobs) == 0
		})
		waitUntil(t, ctx, func() bool {
			var completed int
			err := h.app.store.State.DB.QueryRowContext(ctx, `SELECT count(*) FROM river_job
				WHERE kind = 'pending_resolve' AND state = 'completed' AND args ->> 'policyGeneration' IS NOT NULL`).Scan(&completed)
			return err == nil && completed >= len(slots)
		})
		var wakeups int
		if err := h.app.store.State.DB.QueryRowContext(ctx, `SELECT count(*) FROM river_job
			WHERE kind = 'pending_resolve' AND args ->> 'policyGeneration' IS NOT NULL`).Scan(&wakeups); err != nil || wakeups != len(slots) {
			t.Fatalf("policy edit scheduled %d resolves for %d slots: %v", wakeups, len(slots), err)
		}

	})
}

func changeVideoDelay(t *testing.T, h *autograbHarness, d time.Duration, onlyTorrent bool) {
	t.Helper()
	row := h.app.store.Catalog.DelayProfile.Query().Where(delayprofile.NameEQ("Delay")).OnlyX(h.ctx)
	preferred := delayprofile.PreferredProtocolUsenet
	if onlyTorrent {
		preferred = delayprofile.PreferredProtocolTorrent
	}
	if _, err := h.app.profileService().ReplaceDelayProfile(h.ctx, row.ID, func(v int) bool { return v == int(row.Version) },
		profiles.DelayProfileInput{Name: row.Name, UsenetDelaySeconds: int64(d / time.Second),
			PreferredProtocol: preferred, OnlyProtocol: &onlyTorrent}); err != nil {
		t.Fatal(err)
	}
}

func TestVideoPolicyEditResolvesTVHolds(t *testing.T) {
	for _, tc := range []struct {
		name, title string
		delay       time.Duration
		onlyTorrent bool
		want        grabdecision.Verdict
	}{
		{"episode release", "Quiet.Harbor.S01E01.1080p.WEB-DL.H264-Crew", 0, false, grabdecision.VerdictGrabbed},
		{"pack refuse", "Quiet.Harbor.S01.1080p.WEB-DL.H264-Crew", 0, true, grabdecision.VerdictRejected},
		{"pack keep", "Quiet.Harbor.S01.1080p.WEB-DL.H264-Crew", 2 * time.Hour, false, grabdecision.VerdictHeld},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkPlatformEngines(t, func(t *testing.T, cfg store.DatabaseConfig) {
				upstream := httptest.NewServer(http.NotFoundHandler())
				t.Cleanup(upstream.Close)
				f := newTVGrabFixture(t, cfg, upstream.URL)
				db := f.app.store.Catalog
				placement := db.TitleSlot.Query().OnlyX(f.ctx)
				delay := db.DelayProfile.Create().SetName("Delay").SetUsenetDelaySeconds(3600).SaveX(f.ctx)
				db.QualityProfile.UpdateOneID(placement.QualityProfileID).SetDelayProfileID(delay.ID).ExecX(f.ctx)
				now := time.Now().UTC()
				offer := f.offer(tc.title, model.ProtocolUsenet, upstream.URL+"/api?t=get&id=fixture", now)
				f.grab(t, 1, grabdecision.SourceAutomatic, now, offer)
				old := f.decision(t, offer)
				if old.Verdict != grabdecision.VerdictHeld {
					t.Fatalf("initial decision = %+v", old)
				}
				changeVideoDelay(t, &autograbHarness{app: f.app, ctx: t.Context()}, tc.delay, tc.onlyTorrent)
				ctx, cancel := context.WithTimeout(f.ctx, 25*time.Second)
				defer cancel()
				if err := f.app.Start(ctx); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					defer cancel()
					_ = f.app.Stop(stop)
				})
				waitUntil(t, ctx, func() bool { return f.decision(t, offer).ID > old.ID })
				current := f.decision(t, offer)
				if current.Source != grabdecision.SourceResolve || current.Verdict != tc.want ||
					current.ProfileGeneration <= old.ProfileGeneration {
					t.Fatalf("resolved decision = %+v, want %s on a newer policy generation", current, tc.want)
				}
			})
		})
	}
}

func TestVideoPolicyEditRefusesGrabFromOlderSnapshot(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, cfg store.DatabaseConfig) {
		config := indexerTestConfig(t)
		config.Database = cfg
		h := newAutograbHarnessFor(t, openTestApp(t, config))
		h.useDelay(0)
		catalog := h.app.store.Catalog
		row, err := catalogrow.MovieByID(h.ctx, catalog, h.movie)
		if err != nil {
			t.Fatal(err)
		}
		snapshot, err := movie.LoadEvaluation(h.ctx, h.app.releaseParser, catalog, row, evaluate.Interactive)
		if err != nil {
			t.Fatal(err)
		}
		offered := h.candidate(webAlpha, h.now)
		snapshotReady, policyCommitted := make(chan struct{}), make(chan struct{})
		verdict := make(chan model.Release, 1)
		go func() {
			close(snapshotReady)
			<-policyCommitted
			verdict <- snapshot.SearchVerdict(h.ctx, "fixture-result", h.indexer, offered.Release)
		}()
		<-snapshotReady
		defer func() {
			if policyCommitted != nil {
				close(policyCommitted)
			}
		}()
		changeVideoDelay(t, h, 0, true)
		close(policyCommitted)
		selected := <-verdict
		policyCommitted = nil
		if !selected.Accepted {
			t.Fatalf("old snapshot rejected the release: %+v", selected)
		}
		search := catalog.Search.Create().SetID("video-policy-race").SetItemID(h.movie).SetState("succeeded").
			SetReleases([]model.Release{selected}).SaveX(h.ctx)
		err = h.app.store.Transact(h.ctx, func(tx *store.Tx) error {
			_, err := h.app.movieSearch().Grab(h.ctx, tx, access.Principal{Grants: []string{"*"}},
				search.ID, selected.ID, evaluate.Space{})
			return err
		})
		var refusal *movie.Problem
		if !errors.As(err, &refusal) || refusal.Code != "release_rejected" || len(h.downloads()) != 0 {
			t.Fatalf("grab after policy edit: %v, downloads=%v", err, h.downloads())
		}
	})
}
