package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"

	"fmt"
	stdmaps "maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/policy"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent/qbtest"
	"github.com/gpdl49/bonnyread/internal/platform/metrics/series/seriestest"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/blocklist"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/event"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/searchintent"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func setPolicies(t *testing.T, s *seedingHarness, simulate bool, policies ...policy.Policy) {
	t.Helper()
	items := make([]gen.DownloadPolicy, 0, len(policies))
	for _, p := range policies {
		items = append(items, policyToGen(p))
	}
	if _, err := s.app.ReplaceDownloadPolicies(s.ctx, gen.DownloadPolicies{Simulate: simulate, Items: items}); err != nil {
		t.Fatal(err)
	}
}

func (s *seedingHarness) events(eventType string) []*ent.DownloadEvent {
	s.t.Helper()
	rows, err := s.app.store.Catalog.DownloadEvent.Query().Where(downloadevent.DownloadIDEQ(s.id), downloadevent.TypeEQ(eventType)).All(s.ctx)
	if err != nil {
		s.t.Fatal(err)
	}
	return rows
}

func (s *seedingHarness) waitEvent(eventType string) *ent.DownloadEvent {
	s.t.Helper()
	var found *ent.DownloadEvent
	waitUntil(s.t, s.ctx, func() bool {
		if rows := s.events(eventType); len(rows) > 0 {
			found = rows[0]
			return true
		}
		return false
	})
	return found
}

var stalledFast = policy.Policy{ID: "stall", Name: "Stall", Enabled: true, Priority: 1, Condition: policy.NoProgress,
	Scope: policy.Scope{Protocols: []dlclient.Protocol{dlclient.Torrent}}, AfterSeconds: 3,
	Action: policy.Fail, ActionParams: policy.ActionParams{Blocklist: true, Search: true}}

// Global simulate mode records would_fail and leaves the download alone
// (DLD-060): no phase change, no blocklist entry.
func TestDownloadPolicySimulateRecordsWouldFail(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, db store.DatabaseConfig) {
		s := newSeedingHarnessOn(t, db, nil, boolPointer(false), nil)
		setPolicies(t, s, true, stalledFast)
		firings := map[string]string{"condition": "no_progress", "action": "would_fail"}
		before := seriestest.Value("bonnyread_download_policy_firings_total", firings)
		s.fake.SetState("stalledDL", 0.4, 600)
		got := s.waitEvent("would_fail")
		if got.Reason == nil || *got.Reason != "no_progress" {
			t.Fatalf("would_fail event = %+v", got)
		}
		time.Sleep(3 * workflow.ObservationDelay)
		if row := s.row(); row.Phase != download.PhaseDownloading {
			t.Fatalf("simulated policy changed the phase to %s", row.Phase)
		}
		if n, _ := s.app.store.Catalog.Blocklist.Query().Count(s.ctx); n != 0 {
			t.Fatalf("simulated policy blocklisted %d releases", n)
		}
		if n := len(s.events("would_fail")); n != 1 {
			t.Fatalf("would_fail recorded %d times in one episode", n)
		}
		if got := seriestest.Value("bonnyread_download_policy_firings_total", firings) - before; got != 1 {
			t.Fatalf("would_fail firings metric = %v, want 1", got)
		}
	})
}

// notify publishes download.attention once per episode (DLD-057); stop
// reaches the client through the adapter's Stopper (DLD-017).
func TestDownloadPolicyNotifyOncePerEpisodeAndStops(t *testing.T) {
	s := newSeedingHarness(t, nil, boolPointer(false), nil)
	notify := stalledFast
	notify.Action, notify.ActionParams = policy.Notify, policy.ActionParams{}
	stop := policy.Policy{ID: "seedless", Name: "No seeders", Enabled: true, Condition: policy.NoSeeders, AfterSeconds: 8, Action: policy.Stop}
	// The stop freezes every clock, so it fires after the notify.
	setPolicies(t, s, false, notify, stop)
	s.fake.SetState("stalledDL", 0.4, 600)
	s.waitEvent("policy_notify")
	time.Sleep(3 * workflow.ObservationDelay)
	if n := len(s.events("policy_notify")); n != 1 {
		t.Fatalf("notify fired %d times in one episode", n)
	}
	published, err := s.app.store.Catalog.Event.Query().Where(event.TypeEQ(contract.Attention)).Count(s.ctx)
	if err != nil || published != 1 {
		t.Fatalf("download.attention published %d times (%v)", published, err)
	}
	row := s.row()
	if row.Phase != download.PhaseDownloading || len(row.PolicyEpisodes) == 0 {
		t.Fatalf("row after notify = %s, episodes %v", row.Phase, row.PolicyEpisodes)
	}
	// The fake reports no seeders; qBittorrent stops the torrent.
	if stopped := s.waitEvent("policy_stop"); stopped.Reason == nil || *stopped.Reason != "no_seeders" {
		t.Fatalf("stop event = %+v", stopped)
	}
	// The stop reaches the client through its client_action job (DLD-119).
	waitUntil(t, s.ctx, func() bool { stops, _, _, _ := s.fake.Actions(); return stops >= 1 })
	if stops, _, _, _ := s.fake.Actions(); stops != 1 {
		t.Fatalf("client stops = %d", stops)
	}
	if !s.waitFor(func(row *ent.Download) bool { return row.StoppedByPolicy }).StoppedByPolicy {
		t.Fatal("stopped_by_policy not recorded")
	}
}

// The rate and tracker conditions run now that qBittorrent reports them
// (DLD-021, DLD-054): slow_speed fires from the reported rate, unregistered
// from the classified tracker message, and relabel tags the torrent.
func TestDownloadPolicyRatesTrackerAndRelabel(t *testing.T) {
	s := newSeedingHarness(t, nil, boolPointer(false), nil)
	slow := policy.Policy{ID: "slow", Name: "Slow", Enabled: true, Condition: policy.SlowSpeed, AfterSeconds: 1,
		Params: policy.Params{MinSpeed: 1 << 20, WindowSeconds: 1}, Action: policy.Notify}
	unregistered := policy.Policy{ID: "gone", Name: "Gone", Enabled: true, Condition: policy.Unregistered, AfterSeconds: 1,
		Action: policy.Relabel, ActionParams: policy.ActionParams{Label: "bonnyread:unregistered"}}
	setPolicies(t, s, false, slow, unregistered)
	s.fake.SetState("downloading", 0.2, 600)
	s.fake.SetRates(1024, 0, 3600)
	s.fake.SetTracker(&qbtest.Tracker{Status: 4, Message: "Unregistered torrent"})
	if got := s.waitEvent("policy_notify"); got.Reason == nil || *got.Reason != "slow_speed" {
		t.Fatalf("slow event = %+v", got)
	}
	if got := s.waitEvent("policy_relabel"); got.Reason == nil || *got.Reason != "unregistered" {
		t.Fatalf("relabel event = %+v", got)
	}
	waitUntil(t, s.ctx, func() bool { _, _, tags, _ := s.fake.Actions(); return len(tags) > 0 })
	if _, _, tags, _ := s.fake.Actions(); !slices.Equal(tags, []string{"bonnyread:unregistered"}) {
		t.Fatalf("tags = %v", tags)
	}
	row := s.waitFor(func(row *ent.Download) bool {
		return row.TorrentObservation != nil && row.TorrentObservation.Tracker != ""
	})
	if row.TorrentObservation.Tracker != "unregistered" || row.TorrentObservation.DownRate != 1024 || row.TorrentObservation.ETASeconds != 3600 {
		t.Fatalf("stored observation = %+v", row.TorrentObservation)
	}
}

// A magnet's files are checked once its metadata arrives, and the files the
// content rules do not allow are skipped in the client (DLD-064).
func TestDownloadMagnetContentAfterMetadata(t *testing.T) {
	s := newSeedingHarness(t, nil, boolPointer(false), nil)
	s.fake.SetState("metaDL", 0, 0)
	time.Sleep(2 * workflow.ObservationDelay)
	if n := len(s.events(downloads.ContentAppliedEvent)); n != 0 {
		t.Fatal("content applied before the metadata arrived")
	}
	s.fake.SetFiles([]qbittorrent.File{{Index: 0, Name: "Movie/Movie.mkv", Size: 1 << 30}, {Index: 1, Name: "Movie/Free Movies.lnk", Size: 5}})
	s.fake.SetState("downloading", 0.1, 600)
	s.waitEvent(downloads.ContentAppliedEvent)
	waitUntil(t, s.ctx, func() bool { _, _, _, skipped := s.fake.Actions(); return len(skipped) > 0 })
	if _, _, _, skipped := s.fake.Actions(); !slices.Equal(skipped, []int{1}) {
		t.Fatalf("skipped files = %v", skipped)
	}
	if n := len(s.events("content_checked")); n != 1 {
		t.Fatalf("content_checked recorded %d times", n)
	}
	time.Sleep(2 * workflow.ObservationDelay)
	if n := len(s.events(downloads.ContentAppliedEvent)); n != 1 {
		t.Fatalf("content applied %d times", n)
	}
	if row := s.row(); row.Phase != download.PhaseDownloading {
		t.Fatalf("phase = %s", row.Phase)
	}
}

// A policy fail applies its own options: no blocklist, no search, keep the
// public payload (DLD-057, DLD-089).
func TestDownloadPolicyFailAppliesActionParams(t *testing.T) {
	s := newSeedingHarness(t, nil, boolPointer(false), nil)
	autoSearchIndexer(t, s.app)
	fail := stalledFast
	fail.ActionParams = policy.ActionParams{ClientDisposition: policy.DispositionKeep}
	setPolicies(t, s, false, fail)
	s.fake.SetState("stalledDL", 0.4, 600)
	row := s.waitFor(func(row *ent.Download) bool { return row.Phase == download.PhaseFailed })
	if row.Detail != "no_progress" || row.Removal != nil || row.RetentionDetail != downloads.RetentionKeptFailure {
		t.Fatalf("failed row = %s removal %v detail %s", row.Detail, row.Removal, row.RetentionDetail)
	}
	if n, _ := s.app.store.Catalog.Blocklist.Query().Where(blocklist.DownloadIDEQ(s.id)).Count(s.ctx); n != 0 {
		t.Fatal("a fail without blocklist blocklisted the release")
	}
	if n, _ := s.app.store.Catalog.SearchIntent.Query().Where(searchintent.LaneEQ(searchintent.LaneRedownload)).Count(s.ctx); n != 0 {
		t.Fatal("a fail without search queued a redownload")
	}
	if len(s.events("policy_fail")) != 1 {
		t.Fatal("the fail decision was not recorded")
	}
}

// bencodeTorrent builds a multi-file .torrent naming paths with sizes.
func bencodeTorrent(name string, files map[string]int) []byte {
	var b strings.Builder
	b.WriteString("d4:infod5:filesl")
	paths := make([]string, 0, len(files))
	for path := range files {
		paths = append(paths, path)
	}
	slices.Sort(paths)
	for _, path := range paths {
		fmt.Fprintf(&b, "d6:lengthi%de4:pathl", files[path])
		for _, part := range strings.Split(path, "/") {
			fmt.Fprintf(&b, "%d:%s", len(part), part)
		}
		b.WriteString("ee")
	}
	fmt.Fprintf(&b, "e4:name%d:%s12:piece lengthi1048576e6:pieces20:01234567890123456789ee", len(name), name)
	return []byte(b.String())
}

// The grab-time checkpoint records per-file verdicts and fails a grab
// whose media is all blocked (DLD-062, DLD-063, DLD-064, DLD-066).
func TestDownloadContentCheckpoint(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f := newTVWorkerServices(newTVImportFixture(t, database))
		fake := qbtest.New(f.app.downloadDir, qbittorrent.Cookie)
		t.Cleanup(fake.Close)
		configureFakeTorrent(t, f.app, fake)
		ctx := f.Context()
		release := model.Release{Protocol: model.ProtocolTorrent, ID: managed.ManagedResultID(f.indexerID, strings.Repeat("d", 64)),
			Title: tvImportRelease, NZBURL: "magnet:?xt=urn:btih:" + strings.Repeat("d", 40)}
		var claim tvcatalog.TVTorrentClaim
		f.must(f.app.store.Transact(ctx, func(tx *store.Tx) error {
			var err error
			if claim, err = f.app.tvSearch().TorrentClaim(ctx, tx.Catalog, release); err != nil {
				return err
			}
			f.row, _, err = tvcatalog.ClaimTVTorrentGrab(ctx, tx, f.slot.ID, release, claim)
			return err
		}))
		verdicts := func() map[string]downloadfile.Verdict {
			rows, err := f.app.store.Catalog.DownloadFile.Query().Where(downloadfile.DownloadIDEQ(f.row.ID)).All(ctx)
			f.must(err)
			out := map[string]downloadfile.Verdict{}
			for _, row := range rows {
				out[row.Path] = row.Verdict
			}
			return out
		}
		eventTypes := func() []string {
			rows, err := f.app.store.Catalog.DownloadEvent.Query().Where(downloadevent.DownloadIDEQ(f.row.ID)).Order(ent.Asc(downloadevent.FieldID)).All(ctx)
			f.must(err)
			out := []string{}
			for _, row := range rows {
				out = append(out, row.Type)
			}
			return out
		}

		mixed := downloads.TorrentFiles(bencodeTorrent("Show", map[string]int{"Show.S01E01.mkv": 1000, "Free Movies.lnk": 5, "Sample/show-sample.mkv": 10}))
		reason, err := f.startTorrent(workflow.TVSubmitAction, claim.Target).contentCheck(ctx, f.row, "tv", mixed, dlclient.Caps{})
		f.must(err)
		if reason != "" {
			t.Fatalf("mixed torrent failed with %q", reason)
		}
		want := map[string]downloadfile.Verdict{"Show/Show.S01E01.mkv": downloadfile.VerdictAllow,
			"Show/Free Movies.lnk": downloadfile.VerdictSkip, "Show/Sample/show-sample.mkv": downloadfile.VerdictSkip}
		if got := verdicts(); !stdmaps.Equal(got, want) {
			t.Fatalf("mixed verdicts = %v, want %v", got, want)
		}

		// A rule that blocks the only media file fails the grab.
		f.must(f.app.store.Catalog.FileContentPolicy.UpdateOneID("tv").SetRules(append(slices.Clone(policy.DefaultContentRules), "*.CAM.*")).Exec(ctx))
		blocked := downloads.TorrentFiles(bencodeTorrent("Show", map[string]int{"Show.S01E01.CAM.mkv": 1000, "readme.lnk": 5}))
		reason, err = f.startTorrent(workflow.TVSubmitAction, claim.Target).contentCheck(ctx, f.row, "tv", blocked, dlclient.Caps{})
		f.must(err)
		if reason != downloads.ContentBlocked {
			t.Fatalf("all-blocked torrent reason = %q", reason)
		}
		want = map[string]downloadfile.Verdict{"Show/Show.S01E01.CAM.mkv": downloadfile.VerdictDeny, "Show/readme.lnk": downloadfile.VerdictDeny}
		if got := verdicts(); !stdmaps.Equal(got, want) {
			t.Fatalf("blocked verdicts = %v, want %v", got, want)
		}
		if got := eventTypes(); !slices.Equal(got, []string{"content_checked", "content_blocked"}) {
			t.Fatalf("content events = %v", got)
		}
		if got, ok, err := downloads.PolicyFailOptions(ctx, nil, f.row.ID, downloads.ContentBlocked); err != nil || !ok || !got.Blocklist || !got.Search {
			t.Fatalf("content failure options = %+v %v %v", got, ok, err)
		}
	})
}
