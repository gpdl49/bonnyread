package policy

import (
	"slices"
	"testing"
	"time"

	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/importing/fileclass"
)

var torrentCaps = dlclient.Caps{Protocol: dlclient.Torrent, TrackerStatus: true, SwarmCounts: true, Progress: true}

func boolPtr(v bool) *bool { return &v }

func TestSelectKeepsHighestPriorityPerConditionInScope(t *testing.T) {
	public := Download{Protocol: dlclient.Torrent, Private: boolPtr(false)}
	private := Download{Protocol: dlclient.Torrent, Private: boolPtr(true)}
	unknown := Download{Protocol: dlclient.Torrent}
	policies := Defaults()
	if got := Select(policies, public, torrentCaps, 40)[NoProgress].ID; got != DefaultStallPublicID {
		t.Fatalf("public stall policy = %q", got)
	}
	if got := Select(policies, private, torrentCaps, 40)[NoProgress].ID; got != DefaultStallPrivateID {
		t.Fatalf("private stall policy = %q", got)
	}
	// Unknown privacy takes the private (longer) threshold.
	if got := Select(policies, unknown, torrentCaps, 40)[NoProgress].ID; got != DefaultStallPrivateID {
		t.Fatalf("unknown-privacy stall policy = %q", got)
	}
	// Higher priority wins; disabled never selects.
	extra := Policy{ID: "mine", Enabled: true, Priority: 500, Condition: NoProgress, AfterSeconds: 60, Action: Notify}
	off := Policy{ID: "off", Enabled: false, Priority: 900, Condition: NoProgress, Action: Fail}
	sel := Select(append(policies, extra, off), public, torrentCaps, 40)
	if sel[NoProgress].ID != "mine" {
		t.Fatalf("selected %q, want the higher priority policy", sel[NoProgress].ID)
	}
	if _, ok := sel[SlowSpeed]; ok {
		t.Fatal("the disabled default slow_speed policy was selected")
	}
}

func TestScopeMatchesEveryFilter(t *testing.T) {
	lo, hi := 10.0, 90.0
	minSize, maxSize := int64(100), int64(1000)
	scope := Scope{Protocols: []dlclient.Protocol{dlclient.Usenet}, IndexerIDs: []string{"i1"}, ClientIDs: []string{"nzbfast"},
		Tags: []string{"anime"}, MediaKinds: []string{"tv"}, CompletionMin: &lo, CompletionMax: &hi, MinSize: &minSize, MaxSize: &maxSize}
	d := Download{Protocol: dlclient.Usenet, IndexerID: "i1", ClientID: "nzbfast", Tags: []string{"x", "anime"}, MediaKind: "tv", Size: 500}
	if !scope.Matches(d, 50) {
		t.Fatal("matching download rejected")
	}
	if scope.Matches(d, 10) || !scope.Matches(d, 90) {
		t.Fatal("completion band is not (min, max]")
	}
	for name, change := range map[string]func(*Download){
		"protocol": func(d *Download) { d.Protocol = dlclient.Torrent },
		"indexer":  func(d *Download) { d.IndexerID = "i2" },
		"client":   func(d *Download) { d.ClientID = "torrent" },
		"tags":     func(d *Download) { d.Tags = nil },
		"kind":     func(d *Download) { d.MediaKind = "movie" },
		"small":    func(d *Download) { d.Size = 10 },
		"large":    func(d *Download) { d.Size = 10000 },
	} {
		copy := d
		change(&copy)
		if scope.Matches(copy, 50) {
			t.Errorf("%s: mismatching download accepted", name)
		}
	}
}

func TestCapabilitiesGateConditions(t *testing.T) {
	usenet := dlclient.Caps{Protocol: dlclient.Usenet}
	d := Download{Protocol: dlclient.Usenet}
	sel := Select(Defaults(), d, usenet, 0)
	for _, c := range []Condition{NoProgress, Metadata, Unregistered, NoSeeders, SlowSpeed} {
		if _, ok := sel[c]; ok {
			t.Errorf("%s selected for a Usenet client without progress", c)
		}
	}
	if _, ok := sel[ImportBlocked]; !ok {
		t.Error("import_blocked applies to every client")
	}
	blackhole := Select(Defaults(), Download{Protocol: dlclient.Torrent, Blackhole: true}, torrentCaps, 0)
	if _, ok := blackhole[MaxAge]; !ok || len(blackhole) != 2 {
		t.Fatalf("blackhole selection = %v, want max_age and import_blocked only", blackhole)
	}
	if _, ok := Select(Defaults(), Download{Protocol: dlclient.Torrent}, torrentCaps, 0)[MaxAge]; ok {
		t.Fatal("the blackhole max_age default applied to a client torrent")
	}
}

func step(obs dlclient.Observation, elapsed time.Duration) Step {
	return Step{Obs: obs, Caps: torrentCaps, Elapsed: elapsed, Poll: 5 * time.Second}
}

func TestAdvanceNoProgressAndMetadataClocks(t *testing.T) {
	sel := Select(Defaults(), Download{Protocol: dlclient.Torrent, Private: boolPtr(false)}, torrentCaps, 0)
	c := Clocks{}
	obs := dlclient.Observation{State: dlclient.StateDownloading, Downloaded: 10, Seeders: 3, Tracker: dlclient.TrackerOK}
	c = Advance(c, step(obs, 5*time.Second), sel)
	if c.NoProgress != 5 {
		t.Fatalf("no_progress = %d, want 5", c.NoProgress)
	}
	// An outage gap counts as at most two poll intervals.
	c = Advance(c, step(obs, time.Hour), sel)
	if c.NoProgress != 15 {
		t.Fatalf("no_progress after gap = %d, want 15", c.NoProgress)
	}
	// Degraded health: Δ = 0.
	degraded := step(obs, 5*time.Second)
	degraded.Health.ClientDegraded = true
	if c = Advance(c, degraded, sel); c.NoProgress != 15 {
		t.Fatalf("no_progress advanced while degraded: %d", c.NoProgress)
	}
	// Paused freezes without reset, even with progress.
	paused := obs
	paused.State, paused.Downloaded = dlclient.StatePaused, 100<<20
	if c = Advance(c, step(paused, 5*time.Second), sel); c.NoProgress != 15 {
		t.Fatalf("paused changed no_progress: %d", c.NoProgress)
	}
	// Progress of at least min_progress resets.
	obs.Downloaded = 60 << 20
	if c = Advance(c, step(obs, 5*time.Second), sel); c.NoProgress != 0 || c.ProgressMark != 60<<20 {
		t.Fatalf("progress did not reset: %+v", c)
	}
	meta := dlclient.Observation{State: dlclient.StateMetadata, Downloaded: 60 << 20, Seeders: 1}
	c = Advance(c, step(meta, 5*time.Second), sel)
	c = Advance(c, step(meta, 5*time.Second), sel)
	if c.Metadata != 10 {
		t.Fatalf("metadata = %d", c.Metadata)
	}
	if c = Advance(c, step(obs, 5*time.Second), sel); c.Metadata != 0 {
		t.Fatal("metadata did not reset once metadata arrived")
	}
}

func TestAdvanceTrackerSwarmSlowAndETA(t *testing.T) {
	policies := Defaults()
	for i := range policies {
		if policies[i].Condition == SlowSpeed || policies[i].Condition == SlowETA {
			policies[i].Enabled = true
		}
		if policies[i].Condition == SlowSpeed {
			policies[i].Params.WindowSeconds = 20
		}
	}
	if sel := Select(policies, Download{Protocol: dlclient.Torrent}, torrentCaps, 0); len(sel) != 4 {
		t.Fatalf("slow policies selected for a client without rates: %v", sel)
	}
	sel := Select(policies, Download{Protocol: dlclient.Torrent, Rates: true}, torrentCaps, 0)
	obs := dlclient.Observation{State: dlclient.StateDownloading, Tracker: dlclient.TrackerUnregistered, Seeders: 0,
		DownRate: 1 << 10, ETA: 3 * 24 * time.Hour}
	c := Clocks{}
	for range 5 {
		c = Advance(c, step(obs, 5*time.Second), sel)
	}
	if c.Unregistered != 25 || c.NoSeeders != 25 || c.SlowETA != 25 {
		t.Fatalf("clocks = %+v", c)
	}
	// slow waits until the window is full (20 s), then counts.
	if c.Slow != 10 {
		t.Fatalf("slow = %d, want 10", c.Slow)
	}
	// Alternative speed limit active and ignore_when_alt_speed: reset.
	obs.AltSpeedActive = true
	if c = Advance(c, step(obs, 5*time.Second), sel); c.Slow != 0 {
		t.Fatal("slow ran while the alternative speed limit was active")
	}
	// Without the capability the clock never runs.
	noCaps := step(obs, 5*time.Second)
	noCaps.Caps = dlclient.Caps{Protocol: dlclient.Torrent}
	if c = Advance(c, noCaps, sel); c.Unregistered != 0 || c.NoSeeders != 0 {
		t.Fatalf("capability-less clocks ran: %+v", c)
	}
}

func TestSpeedWindowIsBoundedAndAveraged(t *testing.T) {
	var w SpeedWindow
	for range 1000 {
		w = w.Add(2, 100, 600)
	}
	if len(w.Buckets) > speedBuckets+1 {
		t.Fatalf("window kept %d buckets", len(w.Buckets))
	}
	if w.Seconds() < 600 || w.Seconds() > 600+600/speedBuckets {
		t.Fatalf("window covers %d s", w.Seconds())
	}
	if w.Mean() != 100 {
		t.Fatalf("mean = %d", w.Mean())
	}
}

func TestEvaluateFiresOncePerEpisodeAndFailWins(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	notify := Policy{ID: "n", Enabled: true, Condition: SlowETA, AfterSeconds: 60, Action: Notify}
	fail := Policy{ID: "f", Enabled: true, Condition: NoProgress, AfterSeconds: 100, Action: Fail}
	sel := Selection{SlowETA: notify, NoProgress: fail}
	timing := Timing{Now: now, Downloading: true}
	r := Evaluate(sel, Clocks{SlowETA: 60, NoProgress: 10}, timing, nil, false, false)
	if len(r.Decisions) != 1 || r.Decisions[0].Action != Notify || !r.Episodes[SlowETA] {
		t.Fatalf("first evaluation = %+v", r)
	}
	r = Evaluate(sel, Clocks{SlowETA: 70, NoProgress: 10}, timing, r.Episodes, false, false)
	if len(r.Decisions) != 0 {
		t.Fatalf("notify repeated within the episode: %+v", r.Decisions)
	}
	// The clock resets: the episode ends and notify may fire again.
	r = Evaluate(sel, Clocks{SlowETA: 0}, timing, r.Episodes, false, false)
	if r.Episodes[SlowETA] {
		t.Fatal("episode survived a clock reset")
	}
	r = Evaluate(sel, Clocks{SlowETA: 80, NoProgress: 100}, timing, r.Episodes, false, false)
	d, ok := r.Fail()
	if !ok || d.Policy.ID != "f" || len(r.Decisions) != 1 {
		t.Fatalf("fail did not win: %+v", r.Decisions)
	}
}

func TestEvaluateSimulateRecordsWouldActions(t *testing.T) {
	fail := Policy{ID: "f", Enabled: true, Condition: NoProgress, AfterSeconds: 100, Action: Fail}
	timing := Timing{Now: time.Now(), Downloading: true}
	r := Evaluate(Selection{NoProgress: fail}, Clocks{NoProgress: 100}, timing, nil, false, true)
	if _, ok := r.Fail(); ok || len(r.Decisions) != 1 || r.Decisions[0].EventType() != "would_fail" {
		t.Fatalf("global simulate = %+v", r.Decisions)
	}
	// A simulated decision is recorded once per episode.
	if again := Evaluate(Selection{NoProgress: fail}, Clocks{NoProgress: 110}, timing, r.Episodes, false, true); len(again.Decisions) != 0 {
		t.Fatalf("simulated decision repeated: %+v", again.Decisions)
	}
	fail.Simulate = true
	r = Evaluate(Selection{NoProgress: fail}, Clocks{NoProgress: 100}, timing, nil, false, false)
	if _, ok := r.Fail(); ok || r.Decisions[0].EventType() != "would_fail" {
		t.Fatalf("per-policy simulate = %+v", r.Decisions)
	}
}

func TestEvaluateStopRespectsStoppedByPolicy(t *testing.T) {
	stop := Policy{ID: "s", Enabled: true, Condition: NoSeeders, AfterSeconds: 10, Action: Stop}
	timing := Timing{Now: time.Now(), Downloading: true}
	if r := Evaluate(Selection{NoSeeders: stop}, Clocks{NoSeeders: 20}, timing, nil, true, false); len(r.Decisions) != 0 {
		t.Fatalf("stop repeated on a stopped item: %+v", r.Decisions)
	}
}

func TestEvaluateWallClockConditions(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	blocked := now.Add(-time.Minute)
	sel := Select(Defaults(), Download{Protocol: dlclient.Torrent, Blackhole: true}, torrentCaps, 0)
	old := Timing{Now: now, GrabbedAt: now.Add(-8 * 24 * time.Hour), Downloading: true}
	if r := Evaluate(sel, Clocks{}, old, nil, false, false); len(r.Decisions) != 1 || r.Decisions[0].Condition != MaxAge {
		t.Fatalf("max_age = %+v", r.Decisions)
	}
	userSel := Select(Defaults(), Download{Protocol: dlclient.Usenet}, dlclient.Caps{Protocol: dlclient.Usenet}, 0)
	needsUser := Timing{Now: now, BlockedSince: &blocked, ReasonClass: "needs_user"}
	if r := Evaluate(userSel, Clocks{}, needsUser, nil, false, false); len(r.Decisions) != 1 || r.Decisions[0].Action != Notify {
		t.Fatalf("import_blocked(needs_user) = %+v", r.Decisions)
	}
	transient := needsUser
	transient.ReasonClass = "transient"
	if r := Evaluate(userSel, Clocks{}, transient, nil, false, false); len(r.Decisions) != 0 {
		t.Fatalf("import_blocked fired for another reason class: %+v", r.Decisions)
	}
	// Observed clocks fire only while downloading.
	stall := Select(Defaults(), Download{Protocol: dlclient.Torrent, Private: boolPtr(false)}, torrentCaps, 0)
	if r := Evaluate(stall, Clocks{NoProgress: 7 * 3600}, Timing{Now: now}, nil, false, false); len(r.Decisions) != 0 {
		t.Fatal("no_progress fired outside downloading")
	}
}

func TestDefaultsMatchDLD059(t *testing.T) {
	byID := map[string]Policy{}
	for _, p := range Defaults() {
		byID[p.ID] = p
	}
	check := func(id string, condition Condition, after int64, action Action, enabled bool) {
		t.Helper()
		p, ok := byID[id]
		if !ok || p.Condition != condition || p.AfterSeconds != after || p.Action != action || p.Enabled != enabled {
			t.Errorf("%s = %+v", id, p)
		}
	}
	check(DefaultMetadataID, Metadata, 3600, Fail, true)
	check(DefaultStallPublicID, NoProgress, 6*3600, Fail, true)
	check(DefaultStallPrivateID, NoProgress, 24*3600, Fail, true)
	check(DefaultUnregisteredID, Unregistered, 3600, Fail, true)
	check(DefaultSlowSpeedID, SlowSpeed, 2*3600, Notify, false)
	check(DefaultSlowETAID, SlowETA, 2*3600, Notify, false)
	check(DefaultBlackholeAgeID, MaxAge, 7*24*3600, Notify, true)
	check(DefaultNeedsUserBlockID, ImportBlocked, 0, Notify, true)
	if byID[DefaultStallPublicID].ActionParams.ClientDisposition != DispositionRemoveData ||
		byID[DefaultStallPrivateID].ActionParams.ClientDisposition != DispositionKeep {
		t.Error("stall dispositions differ from DLD-059")
	}
	if byID[DefaultStallPublicID].Params.MinProgressBytes != 50<<20 {
		t.Error("min progress differs from DLD-059")
	}
}

func TestFailOptionsDefaultDisposition(t *testing.T) {
	p := Policy{Action: Fail, ActionParams: ActionParams{Blocklist: true}}
	cases := []struct {
		d    Download
		want Disposition
	}{
		{Download{Protocol: dlclient.Torrent, Private: boolPtr(false)}, DispositionRemoveData},
		{Download{Protocol: dlclient.Torrent, Private: boolPtr(true)}, DispositionKeep},
		{Download{Protocol: dlclient.Torrent}, DispositionKeep},
		{Download{Protocol: dlclient.Usenet}, DispositionRemoveData},
	}
	for _, c := range cases {
		if got := FailOptions(p, c.d).ClientDisposition; got != c.want {
			t.Errorf("%+v: disposition %q, want %q", c.d, got, c.want)
		}
	}
}

func TestImmediateConditions(t *testing.T) {
	if r, ok := Immediate(dlclient.Observation{FailReason: dlclient.FailEncrypted}, false); !ok || r != "encrypted" {
		t.Fatal("encrypted")
	}
	if r, ok := Immediate(dlclient.Observation{FailReason: dlclient.FailMissingArticles}, false); !ok || r != "usenet_missing_articles" {
		t.Fatal("client fail reason")
	}
	if r, ok := Immediate(dlclient.Observation{Done: true, Total: 10, Wanted: 0}, true); !ok || r != "all_files_skipped" {
		t.Fatal("all files skipped")
	}
	if _, ok := Immediate(dlclient.Observation{Done: true, Total: 10, Wanted: 0}, false); ok {
		t.Fatal("unknown file list treated as all skipped")
	}
}

func TestRunningClocksForTheQueue(t *testing.T) {
	sel := Select(Defaults(), Download{Protocol: dlclient.Torrent, Private: boolPtr(false)}, torrentCaps, 0)
	running := RunningClocks(sel, Clocks{NoProgress: 5 * 3600}, Timing{Now: time.Now(), Downloading: true}, false)
	if len(running) != 1 || running[0].Condition != NoProgress || running[0].AfterSeconds != 6*3600 {
		t.Fatalf("running = %+v", running)
	}
}

func TestContentPolicyChecksAndCheckpoints(t *testing.T) {
	rules, err := ParseList("# malware\n*.lnk\n\nregex:(?i)password\\.txt$\n*.iso\n")
	if err != nil {
		t.Fatal(err)
	}
	p := ContentPolicy{MediaKind: "movie", Mode: Denylist, Rules: rules, OnBlocked: SkipFiles}
	files := []dlclient.File{
		{Index: 0, Path: "Movie/movie.mkv", Size: 1000},
		{Index: 1, Path: "Movie/Sample/movie-sample.mkv", Size: 10},
		{Index: 2, Path: "Movie/setup.exe", Size: 5},
		{Index: 3, Path: "Movie/Password.txt", Size: 1},
		{Index: 4, Path: "Movie/movie.srt", Size: 2},
	}
	check, err := p.Check(files, false)
	if err != nil {
		t.Fatal(err)
	}
	verdicts := map[int]Verdict{}
	for _, f := range check.Files {
		verdicts[f.Index] = f.Verdict
	}
	want := map[int]Verdict{0: Allow, 1: Skip, 2: Deny, 3: Deny, 4: Allow}
	for i, v := range want {
		if verdicts[i] != v {
			t.Errorf("file %d verdict %q, want %q", i, verdicts[i], v)
		}
	}
	if check.WantedBytes != 1002 || check.AllMediaBlocked() || !check.AnyBlocked {
		t.Fatalf("check = %+v", check)
	}
	if out := Checkpoint1(check); out.Fail != "" || !slices.Equal(out.Skip, []int{1, 2, 3}) {
		t.Fatalf("checkpoint 1 = %+v", out)
	}
	if out := Checkpoint2(p, check, false); out.Fail != "" || out.Skip != nil {
		t.Fatalf("checkpoint 2 without selection = %+v", out)
	}
	p.OnBlocked = FailIfAny
	if out := Checkpoint2(p, check, true); out.Fail != "content_blocked" {
		t.Fatalf("fail_if_any = %+v", out)
	}
	// Every media file blocked: the grab fails.
	iso, _ := p.Check([]dlclient.File{{Index: 0, Path: "movie.iso", Size: 1}}, false)
	if out := Checkpoint1(iso); out.Fail != "grab_content_blocked" {
		t.Fatalf("all-blocked checkpoint 1 = %+v", out)
	}
}

func TestContentArchivesComicsAndAllowlist(t *testing.T) {
	p := ContentPolicy{MediaKind: "movie", Mode: Denylist, Rules: []string{"*.rar"}, OnBlocked: SkipFiles}
	rar := []dlclient.File{{Index: 0, Path: "movie.rar", Size: 1}}
	if c, _ := p.Check(rar, true); c.AnyBlocked {
		t.Fatal("archive blocked while extraction is enabled")
	}
	if c, _ := p.Check(rar, false); !c.AnyBlocked {
		t.Fatal("archive rule ignored without extraction")
	}
	comic := ContentPolicy{MediaKind: "comic", Mode: Denylist, Rules: []string{"*.rar"}}
	if c, _ := comic.Check([]dlclient.File{{Index: 0, Path: "issue.cbr"}}, false); c.Media != 1 || c.AnyBlocked {
		t.Fatalf("comic archive = %+v", c)
	}
	allow := ContentPolicy{MediaKind: "tv", Mode: Allowlist, Rules: []string{"*.mkv"}}
	c, _ := allow.Check([]dlclient.File{{Index: 0, Path: "e.mkv"}, {Index: 1, Path: "e.avi"}}, false)
	if c.Files[0].Verdict != Allow || c.Files[1].Verdict != Deny {
		t.Fatalf("allowlist = %+v", c.Files)
	}
	if _, err := ParseList("regex:(\n"); err == nil {
		t.Fatal("invalid regex accepted")
	}
	if _, err := Compile([]string{"[a-"}); err == nil {
		t.Fatal("invalid glob accepted")
	}
}

func TestFileClassRegistry(t *testing.T) {
	cases := map[string]fileclass.Class{
		"a/movie.mkv": fileclass.Media, "movie.sample.mkv": fileclass.Sample, "Sample/x.mkv": fileclass.Sample,
		"movie.mkv.exe": fileclass.Executable, "x.lnk": fileclass.Dangerous, "x.r01": fileclass.Archive,
		"x.part01.rar": fileclass.Archive, "x.001": fileclass.Archive, "x.srt": fileclass.Extra, "x.xyz": fileclass.Other,
	}
	for name, want := range cases {
		if got := fileclass.Of(name, fileclass.Movie); got != want {
			t.Errorf("%s = %s, want %s", name, got, want)
		}
	}
	if fileclass.Of("track.flac", fileclass.Music) != fileclass.Media || fileclass.Of("track.flac", fileclass.Movie) != fileclass.Other {
		t.Error("media classes do not depend on kind")
	}
	if fileclass.Of("issue.cbz", fileclass.Comic) != fileclass.Media || fileclass.Of("issue.cbz", fileclass.Movie) != fileclass.Archive {
		t.Error("comic archives")
	}
}

func TestNZBFilesReadsQuotedSubjects(t *testing.T) {
	doc := []byte(`<?xml version="1.0"?><nzb xmlns="http://www.newzbin.com/DTD/2003/nzb">
<file subject="[1/3] - &quot;Movie.2024.mkv&quot; yEnc (1/2)"><segments><segment bytes="100">a</segment><segment bytes="50">b</segment></segments></file>
<file subject="[2/3] - &quot;Movie.2024.par2&quot; yEnc (1/1)"><segments><segment bytes="5">c</segment></segments></file>
<file subject="no name here"><segments><segment bytes="5">d</segment></segments></file>
</nzb>`)
	files, err := NZBFiles(doc)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 || files[0].Path != "Movie.2024.mkv" || files[0].Size != 150 || files[1].Index != 1 {
		t.Fatalf("files = %+v", files)
	}
	if _, err := NZBFiles([]byte("not xml <")); err == nil {
		t.Fatal("garbage accepted")
	}
}
