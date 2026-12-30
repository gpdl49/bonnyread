package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent/qbtest"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	moviework "github.com/gpdl49/bonnyread/internal/kinds/movie"
	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"

	"context"
	"crypto/sha256"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/grabdecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pendinggrab"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/releasedecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotprofile"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// Automatic grab, delay holds and the grab transaction. Every release title
// is invented for Bonnyread.

type autograbHarness struct {
	t       *testing.T
	app     *App
	ctx     context.Context
	movie   int64
	indexer string
	now     time.Time
}

func newAutograbHarness(t *testing.T) *autograbHarness {
	t.Helper()
	return newAutograbHarnessFor(t, openIndexerTestApp(t))
}

func newAutograbHarnessFor(t *testing.T, app *App) *autograbHarness {
	t.Helper()
	ctx := t.Context()
	runtime := 118
	movie := newTestMovie(t, app.store, moviecatalog.MovieInput{Title: "Lantern Harbor", Year: 2024, RuntimeMinutes: &runtime})
	return &autograbHarness{t: t, app: app, ctx: ctx, movie: movie.ID, indexer: uuid.NewString(),
		now: time.Now().UTC().Truncate(time.Second)}
}

// useUpgradeProfile links the slot to a profile allowing WEBDL-1080p and
// Bluray-1080p with the Blu-ray cutoff and upgrades allowed.
func (h *autograbHarness) useUpgradeProfile() {
	h.t.Helper()
	profile, err := h.app.store.Catalog.QualityProfile.Create().SetName("Autograb HD").SetItems([]model.QualityProfileItem{
		{Name: "WEBDL-1080p", Qualities: []string{"WEBDL-1080p"}, Allowed: true},
		{Name: "Bluray-1080p", Qualities: []string{"Bluray-1080p"}, Allowed: true},
	}).SetCutoff("Bluray-1080p").SetUpgradesAllowed(true).Save(h.ctx)
	if err != nil {
		h.t.Fatal(err)
	}
	if err := h.app.store.Catalog.SlotProfile.Update().Where(slotprofile.SlotEQ(Slot)).SetQualityProfileID(profile.ID).Exec(h.ctx); err != nil {
		h.t.Fatal(err)
	}
	// The slot profile API refreshes movies; so does the fixture.
	if err := h.app.store.Transact(h.ctx, func(tx *store.Tx) error {
		_, err := moviecatalog.RefreshMovie(h.ctx, tx, h.movie)
		return err
	}); err != nil {
		h.t.Fatal(err)
	}
}

func (h *autograbHarness) useDelay(usenet time.Duration) {
	h.t.Helper()
	profile, err := h.app.store.Catalog.DelayProfile.Create().SetName("Delay").SetUsenetDelaySeconds(int64(usenet / time.Second)).
		SetTorrentDelaySeconds(int64(usenet / time.Second)).Save(h.ctx)
	if err != nil {
		h.t.Fatal(err)
	}
	if err := h.app.store.Catalog.DelaySlot.Create().SetMediaKind("movie").SetSlot(Slot).SetDelayProfileID(profile.ID).Exec(h.ctx); err != nil {
		h.t.Fatal(err)
	}
}

func (h *autograbHarness) candidate(title string, published time.Time) moviework.Candidate {
	key := fmt.Sprintf("%x", sha256.Sum256([]byte(title)))
	release := acquisition.Release{Protocol: model.ProtocolUsenet, Key: key, Title: title, Size: 6 << 30,
		PublishedAt: published, Priority: 25, Download: "http://indexer.invalid/api?t=get&id=" + key[:8]}
	return moviework.NewCandidate(managed.ManagedResultID(h.indexer, key), h.indexer, release, pendinggrab.SourceRss, published)
}

func (h *autograbHarness) run(source grabdecision.Source, at time.Time, offered ...moviework.Candidate) moviework.AutograbResult {
	h.t.Helper()
	var result moviework.AutograbResult
	if err := h.app.store.Transact(h.ctx, func(tx *store.Tx) error {
		var err error
		result, err = h.app.movieSearch().Autograb(h.ctx, tx, h.movie, source, offered, evaluate.Space{}, at)
		return err
	}); err != nil {
		h.t.Fatal(err)
	}
	return result
}

func (h *autograbHarness) downloads() []*ent.Download {
	h.t.Helper()
	rows, err := h.app.store.Catalog.Download.Query().Where(download.HasTargetsWith(downloadtarget.ItemIDEQ(h.movie))).All(h.ctx)
	if err != nil {
		h.t.Fatal(err)
	}
	return rows
}

func (h *autograbHarness) holds() map[string]*ent.PendingGrab {
	h.t.Helper()
	rows, err := h.app.store.Catalog.PendingGrab.Query().All(h.ctx)
	if err != nil {
		h.t.Fatal(err)
	}
	out := map[string]*ent.PendingGrab{}
	for _, row := range rows {
		out[row.Title] = row
	}
	return out
}

// latest returns the newest decision for title.
func (h *autograbHarness) latest(title string) *ent.GrabDecision {
	h.t.Helper()
	row, err := h.app.store.Catalog.GrabDecision.Query().Where(grabdecision.TitleEQ(title)).
		Order(ent.Desc(grabdecision.FieldID)).First(h.ctx)
	if err != nil {
		h.t.Fatalf("decision for %s: %v", title, err)
	}
	return row
}

func (h *autograbHarness) file(name string) {
	h.t.Helper()
	if err := h.app.store.Transact(h.ctx, func(tx *store.Tx) error {
		return moviework.WriteFile(h.ctx, tx, h.movie, "Lantern Harbor (2024)/"+name+".mkv", 6<<30, catalogfile.SourceImport)
	}); err != nil {
		h.t.Fatal(err)
	}
}

const (
	webAlpha   = "Lantern.Harbor.2024.1080p.WEB-DL.H264-Alpha"
	webBeta    = "Lantern.Harbor.2024.1080p.WEB-DL.H264-Beta"
	blurayBeta = "Lantern.Harbor.2024.1080p.BluRay.x264-Beta"
	blurayZeta = "Lantern.Harbor.2024.1080p.BluRay.x264-Zeta"
)

func TestAutograbGrabsOnceWhenTwoJobsRaceOnOneSlot(t *testing.T) {
	h := newAutograbHarness(t)
	published := h.now.Add(-48 * time.Hour)
	first, second := h.candidate(webAlpha, published), h.candidate(webBeta, published)
	// Two jobs (an RSS batch and an automatic search) evaluate different
	// releases for the one slot at the same moment.
	var wg sync.WaitGroup
	results := make([]moviework.AutograbResult, 2)
	errs := make([]error, 2)
	for i, offered := range [][]moviework.Candidate{{first}, {second}} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			source := []grabdecision.Source{grabdecision.SourceRss, grabdecision.SourceAutomatic}[i]
			errs[i] = h.app.store.Transact(h.ctx, func(tx *store.Tx) error {
				var err error
				results[i], err = h.app.movieSearch().Autograb(h.ctx, tx, h.movie, source, offered, evaluate.Space{}, h.now)
				return err
			})
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	rows := h.downloads()
	if len(rows) != 1 {
		t.Fatalf("grabbed %d times", len(rows))
	}
	grabs := 0
	for _, r := range results {
		if r.Grabbed != nil {
			grabs++
		}
	}
	if grabs != 1 {
		t.Fatalf("results reported %d grabs", grabs)
	}
	// The grab is also recorded in the release decision history (EVL-097).
	history, err := h.app.store.Catalog.ReleaseDecision.Query().
		Where(releasedecision.VerdictEQ(releasedecision.VerdictGrabbed), releasedecision.SourceEQ(releasedecision.SourceGrab)).All(h.ctx)
	if err != nil || len(history) != 1 || history[0].DownloadID == nil || *history[0].DownloadID != rows[0].ID ||
		history[0].IndexerID != h.indexer || len(history[0].RankKey) == 0 {
		t.Fatalf("grab decision history = %+v err=%v", history, err)
	}
	// The loser saw the winner's Download as an InFlight holder.
	loser := webBeta
	if rows[0].ReleaseTitle == webBeta {
		loser = webAlpha
	}
	decision := h.latest(loser)
	if decision.Verdict != grabdecision.VerdictRejected || !slices.Contains(decision.Codes, "CutoffMet") {
		t.Fatalf("loser decision: %s %v", decision.Verdict, decision.Codes)
	}
	if winner := h.latest(rows[0].ReleaseTitle); winner.Verdict != grabdecision.VerdictGrabbed || winner.DownloadID == nil || *winner.DownloadID != rows[0].ID {
		t.Fatalf("winner decision: %+v", winner)
	}
	// The grab enqueued the submission through the interactive grab path.
	jobs, err := h.app.store.Queue.JobList(h.ctx, river.NewJobListParams().Kinds(workflow.Args{}.Kind()))
	if err != nil || len(jobs.Jobs) != 1 {
		t.Fatalf("submit jobs: %d %v", len(jobs.Jobs), err)
	}
	// Offering the same release again does not grab it twice.
	h.run(grabdecision.SourceRss, h.now.Add(time.Minute), first, second)
	if len(h.downloads()) != 1 {
		t.Fatal("a repeated batch grabbed again")
	}
}

func TestAutograbHoldsThenReleasesOnSchedule(t *testing.T) {
	h := newAutograbHarness(t)
	h.useDelay(time.Hour)
	c := h.candidate(webAlpha, h.now.Add(-10*time.Minute))
	result := h.run(grabdecision.SourceRss, h.now, c)
	if result.Grabbed != nil || result.Held != c.Key() {
		t.Fatalf("not held: %+v", result)
	}
	due := h.now.Add(50 * time.Minute)
	hold := h.holds()[webAlpha]
	if hold == nil || hold.Reason != pendinggrab.ReasonDelay || !hold.DueAt.Equal(due) || hold.Release.Download == "" {
		t.Fatalf("hold: %+v", hold)
	}
	if d := h.latest(webAlpha); d.Verdict != grabdecision.VerdictHeld || !slices.Contains(d.Codes, "Delay") || d.Until == nil || !d.Until.Equal(due) {
		t.Fatalf("held decision: %+v", d)
	}
	// The durable resolve job is scheduled for the due time (EVL-077, EVL-080).
	jobs, err := h.app.store.Queue.JobList(h.ctx, river.NewJobListParams().Kinds(moviework.PendingResolveArgs{}.Kind()).
		States(rivertype.JobStateScheduled))
	if err != nil || len(jobs.Jobs) != 1 || jobs.Jobs[0].ScheduledAt.Before(due) {
		t.Fatalf("resolve job: %+v %v", jobs, err)
	}
	// A second batch before the due time keeps the hold and schedules no
	// second job for the same due time.
	h.run(grabdecision.SourceRss, h.now.Add(10*time.Minute), c)
	jobs, _ = h.app.store.Queue.JobList(h.ctx, river.NewJobListParams().Kinds(moviework.PendingResolveArgs{}.Kind()))
	if len(jobs.Jobs) != 1 || len(h.downloads()) != 0 {
		t.Fatalf("resolve jobs=%d downloads=%d", len(jobs.Jobs), len(h.downloads()))
	}

	// The explanation is visible to a reader of the movie.
	login, err := h.app.Login(h.ctx, "test-owner", "synthetic indexer test password")
	if err != nil {
		t.Fatal(err)
	}
	principal, err := h.app.Authenticate(h.ctx, access.CredentialSession, login.Token)
	if err != nil {
		t.Fatal(err)
	}
	body, err := h.app.ListGrabDecisions(httpapi.WithPrincipal(h.ctx, principal), fmt.Sprint(h.movie))
	if err != nil || len(body.Holds) != 1 || body.Holds[0].Reason != "delay" || len(body.Decisions) != 1 || body.Decisions[0].Verdict != "held" {
		t.Fatalf("grab decisions: %+v %v", body, err)
	}

	// The resolve job at the due time grabs it.
	result = h.run(grabdecision.SourceResolve, due.Add(time.Second))
	if result.Grabbed == nil || result.Grabbed.ReleaseTitle != webAlpha {
		t.Fatalf("not released: %+v", result)
	}
	if len(h.holds()) != 0 {
		t.Fatal("the hold was not removed")
	}
	if d := h.latest(webAlpha); d.Verdict != grabdecision.VerdictGrabbed || d.Source != grabdecision.SourceResolve {
		t.Fatalf("released decision: %+v", d)
	}
}

func TestAutograbHeldReleaseIsReplacedByABetterOne(t *testing.T) {
	h := newAutograbHarness(t)
	h.useUpgradeProfile()
	h.useDelay(time.Hour)
	web := h.candidate(webAlpha, h.now)
	if result := h.run(grabdecision.SourceRss, h.now, web); result.Held != web.Key() {
		t.Fatalf("web not held: %+v", result)
	}
	// A better release arrives during the hold. It takes over the slot's
	// window, which started with the first candidate (EVL-075).
	bluray := h.candidate(blurayBeta, h.now.Add(20*time.Minute))
	result := h.run(grabdecision.SourceRss, h.now.Add(20*time.Minute), bluray)
	if result.Held != bluray.Key() || !result.DueAt.Equal(h.now.Add(time.Hour)) {
		t.Fatalf("better release not held: %+v", result)
	}
	holds := h.holds()
	if holds[blurayBeta].Reason != pendinggrab.ReasonDelay || holds[webAlpha].Reason != pendinggrab.ReasonFallback ||
		holds[webAlpha].ReasonParams["code"] != "HeldBy" || holds[webAlpha].ReasonParams["releaseId"] != bluray.Key() {
		t.Fatalf("holds: %+v %+v", holds[blurayBeta], holds[webAlpha])
	}
	if d := h.latest(webAlpha); d.Verdict != grabdecision.VerdictFallback || !slices.Contains(d.Codes, "HeldBy") {
		t.Fatalf("replaced decision: %+v", d)
	}
	result = h.run(grabdecision.SourceResolve, h.now.Add(time.Hour+time.Second))
	if result.Grabbed == nil || result.Grabbed.ReleaseTitle != blurayBeta {
		t.Fatalf("grabbed %+v", result.Grabbed)
	}
	if rows := h.downloads(); len(rows) != 1 {
		t.Fatalf("downloads %d", len(rows))
	}
}

func TestAutograbUpgradesWhenCutoffNotMet(t *testing.T) {
	h := newAutograbHarness(t)
	h.useUpgradeProfile()
	h.file(webAlpha)
	published := h.now.Add(-48 * time.Hour)
	// A same-quality release is no upgrade; the Blu-ray is.
	result := h.run(grabdecision.SourceRss, h.now, h.candidate(webBeta, published), h.candidate(blurayBeta, published))
	if result.Grabbed == nil || result.Grabbed.ReleaseTitle != blurayBeta {
		t.Fatalf("upgrade not grabbed: %+v", result)
	}
	if d := h.latest(blurayBeta); !slices.Contains(d.Codes, "Upgrade") {
		t.Fatalf("upgrade decision: %v", d.Codes)
	}
	if d := h.latest(webBeta); d.Verdict != grabdecision.VerdictRejected || !slices.Contains(d.Codes, "CustomFormatScore") {
		t.Fatalf("same quality: %s %v", d.Verdict, d.Codes)
	}
}

func TestAutograbSkipsWhenCutoffMet(t *testing.T) {
	h := newAutograbHarness(t)
	h.useUpgradeProfile()
	h.file(blurayBeta)
	published := h.now.Add(-48 * time.Hour)
	result := h.run(grabdecision.SourceAutomatic, h.now, h.candidate(blurayZeta, published), h.candidate(webAlpha, published))
	if result.Grabbed != nil || len(h.downloads()) != 0 || len(h.holds()) != 0 {
		t.Fatalf("grabbed with the cutoff met: %+v", result)
	}
	for _, title := range []string{blurayZeta, webAlpha} {
		if d := h.latest(title); d.Verdict != grabdecision.VerdictRejected || !slices.Contains(d.Codes, "CutoffMet") {
			t.Fatalf("%s: %s %v", title, d.Verdict, d.Codes)
		}
	}
}

func TestAutograbHoldsTorrentWithoutClient(t *testing.T) {
	h := newAutograbHarness(t)
	torrent := h.candidate(webAlpha, h.now.Add(-48*time.Hour))
	torrent.FirstSeen = h.now
	torrent.Release.Protocol = model.ProtocolTorrent
	torrent.Release.Download = "magnet:?xt=urn:btih:" + qbtest.Hash
	noLink := h.candidate(webBeta, h.now.Add(-48*time.Hour))
	noLink.Release.Download = ""
	unrelated := h.candidate("Another.Film.2023.1080p.WEB-DL.H264-Alpha", h.now)
	result := h.run(grabdecision.SourceRss, h.now, torrent, noLink, unrelated)
	holds := h.holds()
	if result.Grabbed != nil || len(h.downloads()) != 0 || len(holds) != 1 || holds[webAlpha] == nil || holds[webAlpha].Reason != pendinggrab.ReasonClientUnavailable {
		t.Fatalf("result: %+v; holds: %+v", result, holds)
	}
	if d := h.latest(webAlpha); d.Verdict != grabdecision.VerdictHeld || !slices.Contains(d.Codes, acquisition.TorrentClientUnavailable) {
		t.Fatalf("torrent decision: %s %v", d.Verdict, d.Codes)
	}
	if d := h.latest(webBeta); !slices.Contains(d.Codes, evaluation.UntrustedNZBOrigin) {
		t.Fatalf("link-less decision: %v", d.Codes)
	}
	// Unmatched releases keep no decision (EVL-099).
	if n, _ := h.app.store.Catalog.GrabDecision.Query().Count(h.ctx); n != 2 {
		t.Fatalf("%d decisions", n)
	}
	fake := qbtest.New(h.app.downloadDir, qbittorrent.Cookie)
	t.Cleanup(fake.Close)
	configureFakeTorrent(t, h.app, fake)
	resolved := h.run(grabdecision.SourceResolve, result.DueAt.Add(time.Second))
	if resolved.Grabbed == nil || resolved.Grabbed.TorrentTarget == "" || len(h.holds()) != 0 {
		t.Fatalf("client hold resolution = %+v", resolved)
	}
}

func TestAutograbResolveJobReleasesHoldThroughRiver(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the real River worker")
	}
	h := newAutograbHarness(t)
	h.useDelay(2 * time.Second)
	now := time.Now().UTC()
	c := h.candidate(webAlpha, now)
	c.FirstSeen = now
	if result := h.run(grabdecision.SourceRss, now, c); result.Held != c.Key() {
		t.Fatalf("not held: %+v", result)
	}
	ctx, cancel := context.WithTimeout(h.ctx, 30*time.Second)
	defer cancel()
	if err := h.app.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() {
		stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = h.app.Stop(stop)
	}()
	waitUntil(t, ctx, func() bool {
		n, err := h.app.store.Catalog.Download.Query().Where(download.ReleaseTitleEQ(webAlpha)).Count(ctx)
		return err == nil && n == 1
	})
	if d := h.latest(webAlpha); d.Verdict != grabdecision.VerdictGrabbed || d.Source != grabdecision.SourceResolve {
		t.Fatalf("decision %+v", d)
	}
	if time.Since(now) < 2*time.Second {
		t.Fatal("released before the delay")
	}
}

func TestMovieGrabBudgetHoldResolvesFromStoredCandidate(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		config := indexerTestConfig(t)
		config.Database = database
		h := newAutograbHarnessFor(t, openTestApp(t, config))
		indexer, _, err := h.app.CreateIndexer(h.ctx, gen.IndexerCreate{Name: "Movie hold fixture", Driver: "newznab",
			BaseUrl: "http://indexer.invalid", Limits: &gen.IndexerLimits{GrabLimit: 1, GrabWindow: "hour"}})
		if err != nil {
			t.Fatal(err)
		}
		h.indexer = indexer.Id.String()
		row := h.app.store.Catalog.Indexer.GetX(h.ctx, h.indexer)
		if _, err := h.app.managed.ReserveIndexerRequest(h.ctx, row, "grab"); err != nil {
			t.Fatal(err)
		}
		result := h.run(grabdecision.SourceRss, h.now, h.candidate(webAlpha, h.now))
		hold := h.holds()[webAlpha]
		if result.Grabbed != nil || hold == nil || hold.Reason != pendinggrab.ReasonGrabBudget || !hold.DueAt.After(h.now) {
			t.Fatalf("budget hold = %+v; result = %+v", hold, result)
		}
		h.app.store.Catalog.Indexer.UpdateOneID(h.indexer).SetLimits(model.Limits{GrabLimit: 2, GrabWindow: "hour"}).ExecX(h.ctx)
		resolved := h.run(grabdecision.SourceResolve, hold.DueAt.Add(time.Second))
		if resolved.Grabbed == nil || resolved.Grabbed.ReleaseID != hold.ReleaseKey || len(h.holds()) != 0 {
			t.Fatalf("budget hold resolution = %+v", resolved)
		}
	})
}

func TestUnavailableFeedHoldsExpireFromFirstSeen(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		config := indexerTestConfig(t)
		config.Database = database
		h := newAutograbHarnessFor(t, openTestApp(t, config))
		const perPage = 50
		for page := range 3 {
			at := h.now.Add(time.Duration(page) * 24 * time.Hour)
			var candidates []moviework.Candidate
			for n := range perPage {
				candidate := h.candidate(fmt.Sprintf("Lantern.Harbor.2024.1080p.WEB-DL.H264-G%d", page*perPage+n), at)
				candidate.Release.Protocol = model.ProtocolTorrent
				candidate.Release.Download = "magnet:?xt=urn:btih:" + qbtest.Hash
				candidates = append(candidates, candidate)
			}
			h.run(grabdecision.SourceRss, at, candidates...)
			holds := h.holds()
			if len(holds) != perPage {
				t.Fatalf("page %d left %d holds, want %d", page, len(holds), perPage)
			}
			for _, hold := range holds {
				if hold.Reason != pendinggrab.ReasonClientUnavailable || hold.ExpiresAt == nil || !hold.ExpiresAt.Equal(at.Add(24*time.Hour)) {
					t.Fatalf("unexpected hold: %+v", hold)
				}
			}
		}
		h.run(grabdecision.SourceResolve, h.now.Add(72*time.Hour))
		if len(h.holds()) != 0 || len(h.downloads()) != 0 {
			t.Fatal("expired holds must clear without grabbing a release")
		}
	})
}
