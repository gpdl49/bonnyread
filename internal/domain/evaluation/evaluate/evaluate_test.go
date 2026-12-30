package evaluate

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/cond"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/customformat"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/facts"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/rank"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/arr"
	"github.com/gpdl49/bonnyread/internal/platform/metrics/series/seriestest"
)

// All titles are invented for Bonnyread.

var now = time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

func single(id string, allowed bool) Item {
	return Item{Name: id, Qualities: []string{id}, Allowed: allowed}
}

// hdProfile ranks [WEBDL-1080p ≈ WEBRip-1080p] < Bluray-1080p < Remux-1080p.
func hdProfile() Profile {
	return Profile{
		ID: 1, Name: "HD", Version: 1,
		Items: []Item{
			single("WEBDL-720p", false),
			{Name: "WEB 1080p", Qualities: []string{"WEBDL-1080p", "WEBRip-1080p"}, Allowed: true},
			single("Bluray-1080p", true),
			single("Remux-1080p", true),
		},
		Cutoff: "Bluray-1080p", UpgradesAllowed: true,
		MinFormatScore: 0, UpgradeUntilScore: 100, UpgradeScoreIncrement: 10,
		Scores: map[string]int{"x265": -1000, "Atmos": 50, "Small": 5},
	}
}

func formats() []customformat.Format {
	maxSize := float64(2 << 30)
	return []customformat.Format{
		{Name: "x265", Conditions: []cond.Condition{{Name: "x265", Type: cond.ReleaseTitle, Patterns: []string{`\bx265\b`}}}},
		{Name: "Atmos", Conditions: []cond.Condition{{Name: "atmos", Type: cond.ReleaseTitle, Patterns: []string{`\bATMOS\b`}}}},
		{Name: "Small", Conditions: []cond.Condition{{Name: "small", Type: cond.Size, Max: &maxSize}}},
	}
}

func compile(t *testing.T, p Profile) *Compiled {
	t.Helper()
	c, problems, err := Compile(arr.Engine{}, p, formats(), nil)
	if err != nil || len(problems) > 0 {
		t.Fatalf("compile: %v %v", err, problems)
	}
	return c
}

func release(id, title string) Release {
	return Release{ID: id, Title: title, IndexerID: "ix", Protocol: "usenet", Size: 8 << 30,
		PublishedAt: now.Add(-48 * time.Hour), Seeders: -1, Leechers: -1}
}

func target(incumbents ...Incumbent) Target {
	return Target{MovieTitle: "Lantern Harbor", MovieYear: 2024, Monitored: true, Incumbents: incumbents}
}

func file(name string, added time.Time) Incumbent {
	return NewIncumbent(arr.Engine{}, "movie", File, "file-1", name, added, facts.Item{})
}

func evaluate(t *testing.T, c *Compiled, r Release, tg Target, opt Options) Decision {
	t.Helper()
	if opt.Mode == "" {
		opt.Mode = Interactive
	}
	opt.Now = now
	return c.Evaluate(context.Background(), r, tg, opt)
}

func codes(d Decision, outcome Outcome) []Code {
	var out []Code
	for _, f := range d.Findings {
		if f.Outcome == outcome {
			out = append(out, f.Code)
		}
	}
	return out
}

func TestCompileValidatesProfile(t *testing.T) {
	for name, mutate := range map[string]func(*Profile){
		"unknown quality":   func(p *Profile) { p.Items[0].Qualities = []string{"WEBDL-9000p"} },
		"duplicate quality": func(p *Profile) { p.Items[0].Qualities = []string{"Bluray-1080p"} },
		"cutoff not listed": func(p *Profile) { p.Cutoff = "Nope" },
		"cutoff disallowed": func(p *Profile) { p.Cutoff = "WEBDL-720p" },
		"nothing allowed": func(p *Profile) {
			for i := range p.Items {
				p.Items[i].Allowed = false
			}
		},
		"zero increment": func(p *Profile) { p.UpgradeScoreIncrement = 0 },
		"no name":        func(p *Profile) { p.Name = " " },
	} {
		t.Run(name, func(t *testing.T) {
			p := hdProfile()
			mutate(&p)
			if _, _, err := Compile(arr.Engine{}, p, nil, nil); !errors.Is(err, ErrInvalidProfile) {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func TestQualityOrderingAndGroups(t *testing.T) {
	c := compile(t, hdProfile())
	if c.QualityIndex("WEBDL-1080p") != c.QualityIndex("WEBRip-1080p") {
		t.Fatal("grouped qualities are not equal")
	}
	if !(c.QualityIndex("WEBDL-1080p") < c.QualityIndex("Bluray-1080p") && c.QualityIndex("Bluray-1080p") < c.QualityIndex("Remux-1080p")) {
		t.Fatal("item order is not the quality order")
	}
	if c.QualityIndex("CAM") != -1 || c.Allowed("WEBDL-720p") || !c.Allowed("WEBRip-1080p") {
		t.Fatal("allowed set is wrong")
	}
}

func TestProfileGates(t *testing.T) {
	c := compile(t, hdProfile())
	tests := []struct {
		title  string
		reject []Code
	}{
		{"Lantern.Harbor.2024.1080p.WEB-DL.H264-Alpha", nil},
		{"Lantern.Harbor.2024.720p.WEB-DL.H264-Alpha", []Code{QualityNotAllowed}},
		{"Lantern.Harbor.2024.2160p.WEB-DL.H264-Alpha", []Code{QualityNotAllowed}},
		{"Lantern.Harbor.2024.1080p.WEB-DL.x265-Alpha", []Code{CFBelowMinimum}},
		{"Lantern.Harbor.2024.COMPLETE.BLURAY-Alpha", []Code{QualityNotAllowed, RawDisk}},
	}
	for _, tt := range tests {
		t.Run(tt.title, func(t *testing.T) {
			d := evaluate(t, c, release("r", tt.title), target(), Options{})
			if got := codes(d, Fail); !slices.Equal(got, tt.reject) {
				t.Fatalf("fail codes = %v, want %v (%+v)", got, tt.reject, d.Findings)
			}
			if (d.Verdict == Accept) != (tt.reject == nil) {
				t.Fatalf("verdict %s", d.Verdict)
			}
		})
	}
}

func TestCFBelowMinimumNamesDominantFormat(t *testing.T) {
	c := compile(t, hdProfile())
	d := evaluate(t, c, release("r", "Lantern.Harbor.2024.1080p.WEB-DL.ATMOS.x265-Alpha"), target(), Options{})
	if d.Score != -950 {
		t.Fatalf("score = %d", d.Score)
	}
	for _, f := range d.Findings {
		if f.Code == CFBelowMinimum {
			if f.Params["format"] != "x265" || f.Params["score"] != -950 {
				t.Fatalf("params = %v", f.Params)
			}
			return
		}
	}
	t.Fatal("no CFBelowMinimum finding")
}

func TestEarlyStagesExit(t *testing.T) {
	c := compile(t, hdProfile())
	tests := []struct {
		title string
		mode  Mode
		code  Code
	}{
		{"b7e2c94f1a0d38e65c7f2a9e4d1b80c3.nzb", Interactive, Obfuscated},
		{"Lantern.Harbor.2024.Sample.1080p.WEB-DL.x264-Alpha.mkv", Interactive, Sample},
		{"Lantern.Harbor.2024.S01E02.1080p.WEB-DL.x264-Alpha", Interactive, NotWantedKind},
		{"Other.Movie.2024.1080p.WEB-DL.x264-Alpha", Interactive, SearchMismatch},
		{"Other.Movie.2024.1080p.WEB-DL.x264-Alpha", RSS, UnknownTitle},
		{"Lantern.Harbor.1080p.WEB-DL.x264-Alpha", Automatic, Unparseable},
	}
	for _, tt := range tests {
		t.Run(string(tt.code)+"/"+string(tt.mode), func(t *testing.T) {
			d := evaluate(t, c, release("r", tt.title), target(), Options{Mode: tt.mode, Explain: true})
			if got := codes(d, Fail); !slices.Equal(got, []Code{tt.code}) || d.Verdict != Reject {
				t.Fatalf("codes = %v (%+v)", got, d.Findings)
			}
			for _, f := range d.Findings {
				if f.Stage == StageProfile || f.Stage == StageIncumbent {
					t.Fatalf("profile stage ran after an early exit: %+v", f)
				}
			}
		})
	}
}

func TestItemGates(t *testing.T) {
	c := compile(t, hdProfile())
	title := "Lantern.Harbor.2024.1080p.BluRay.x264-Alpha"
	tg := target()
	tg.Blocklisted = func(r Release) (Block, bool) { return Block{ID: 7, Reason: "add_rejected"}, r.ID == "bad" }
	d := evaluate(t, c, release("bad", title), tg, Options{})
	if !slices.Equal(codes(d, Fail), []Code{Blocklisted}) || d.Findings[0].Params["blocklistId"] != int64(7) {
		t.Fatalf("blocklisted: %+v", d.Findings)
	}
	if d := evaluate(t, c, release("good", title), tg, Options{}); d.Verdict != Accept {
		t.Fatalf("other identity rejected: %+v", d.Findings)
	}

	tg = target()
	tg.Monitored = false
	if d := evaluate(t, c, release("r", title), tg, Options{Mode: RSS}); !slices.Equal(codes(d, Fail), []Code{NotMonitored}) {
		t.Fatalf("unmonitored RSS: %+v", d.Findings)
	}
	if d := evaluate(t, c, release("r", title), tg, Options{Mode: Interactive}); d.Verdict != Accept {
		t.Fatalf("interactive search ignores monitoring: %+v", d.Findings)
	}

	tg = target()
	tg.Imported = func(r Release) bool { return r.ID == "done" }
	if d := evaluate(t, c, release("done", title), tg, Options{}); !slices.Equal(codes(d, Fail), []Code{AlreadyImported}) {
		t.Fatalf("already imported: %+v", d.Findings)
	}
}

func TestUpgradeAgainstFileIncumbent(t *testing.T) {
	web := "Lantern.Harbor.2024.1080p.WEB-DL.H264-Alpha"
	bluray := "Lantern.Harbor.2024.1080p.BluRay.x264-Beta"
	remux := "Lantern.Harbor.2024.1080p.BluRay.REMUX.AVC-Gamma"
	atmos := "Lantern.Harbor.2024.1080p.BluRay.ATMOS.x264-Delta"
	webrip := "Lantern.Harbor.2024.1080p.WEBRip.H264-Epsilon"
	noUpgrades := func(p *Profile) { p.UpgradesAllowed = false }
	tests := []struct {
		name      string
		mutate    func(*Profile)
		holder    string
		candidate string
		want      Code
	}{
		{"better quality below cutoff", nil, web, bluray, Upgrade},
		{"same group quality is no upgrade", nil, web, webrip, CustomFormatScore},
		// The quality cutoff is met but the CF cutoff (100) is not, so the
		// upgrade rules run and reject the worse quality.
		{"worse quality", nil, bluray, web, BetterQuality},
		{"worse quality at both cutoffs", func(p *Profile) { p.UpgradeUntilScore = 0 }, bluray, web, CutoffMet},
		{"cutoff met by quality, no format gain", nil, bluray, remux, QualityCutoff},
		{"cutoff met, format score upgrade", nil, bluray, atmos, Upgrade},
		{"format cutoff reached", func(p *Profile) { p.UpgradeUntilScore = 0 }, bluray, atmos, CutoffMet},
		{"increment not reached", func(p *Profile) { p.Scores["Atmos"] = 5 }, bluray, atmos, MinCustomFormatScore},
		{"upgrades disabled", noUpgrades, web, bluray, CutoffMet},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := hdProfile()
			if tt.mutate != nil {
				tt.mutate(&p)
			}
			c := compile(t, p)
			d := evaluate(t, c, release("r", tt.candidate), target(file(tt.holder, now)), Options{Explain: true})
			var got Code
			for _, f := range d.Findings {
				if f.Stage == StageIncumbent {
					got = f.Code
				}
			}
			if got != tt.want {
				t.Fatalf("incumbent code = %q, want %q (%+v)", got, tt.want, d.Findings)
			}
			if (d.Verdict == Accept) != (tt.want == Upgrade) {
				t.Fatalf("verdict %s", d.Verdict)
			}
		})
	}
}

func TestUpgradeOrderUnit(t *testing.T) {
	c := compile(t, hdProfile())
	q := func(id string, version int) QualityModel {
		return QualityModel{Quality: id, Revision: Revision{Version: version}}
	}
	// Step 3 precedes step 4: a better revision upgrades even with upgrades
	// disabled; step 5 rejects a worse revision.
	p := hdProfile()
	p.UpgradesAllowed = false
	off := compile(t, p)
	if code := off.Upgrade(q("WEBDL-1080p", 1), 0, q("WEBDL-1080p", 2), 0, PreferAndUpgrade); code != "" {
		t.Fatalf("revision upgrade with upgrades off = %q", code)
	}
	if code := off.Upgrade(q("WEBDL-1080p", 1), 0, q("WEBDL-1080p", 1), 0, PreferAndUpgrade); code != UpgradesNotAllowed {
		t.Fatalf("upgrades off = %q", code)
	}
	if code := c.Upgrade(q("WEBDL-1080p", 2), 0, q("WEBDL-1080p", 1), 50, PreferAndUpgrade); code != BetterRevision {
		t.Fatalf("worse revision = %q", code)
	}
	if code := c.Upgrade(q("WEBDL-1080p", 2), 0, q("WEBDL-1080p", 1), 50, DoNotPrefer); code != "" {
		t.Fatalf("DoNotPrefer ignores revision = %q", code)
	}
	if code := c.Upgrade(q("Bluray-1080p", 1), 0, q("WEBDL-1080p", 1), 50, PreferAndUpgrade); code != BetterQuality {
		t.Fatalf("worse quality = %q", code)
	}
	// Supporting rules (EVL-065): a revision upgrade of the same quality
	// counts as cutoff not met; a WEBRip PROPER does not upgrade a WEBDL.
	if !c.QualityCutoffNotMet(q("Bluray-1080p", 1), &QualityModel{Quality: "Bluray-1080p", Revision: Revision{Version: 2}}) {
		t.Fatal("same-quality revision upgrade should not meet the cutoff")
	}
	if IsRevisionUpgrade(q("WEBDL-1080p", 1), q("WEBRip-1080p", 2)) {
		t.Fatal("cross-quality revision upgrade")
	}
	// With upgrades off the CF cutoff is min_cf_score.
	if off.FormatCutoffNotMet(0) || !off.FormatCutoffNotMet(-1) {
		t.Fatal("format cutoff with upgrades off")
	}
}

func TestPropersAndRepacks(t *testing.T) {
	c := compile(t, hdProfile())
	holder := "Lantern.Harbor.2024.1080p.WEB-DL.H264-Alpha"
	old := now.AddDate(0, 0, -30)
	tests := []struct {
		name      string
		candidate string
		added     time.Time
		mode      Mode
		propers   Propers
		want      Code
	}{
		{"proper from any group", "Lantern.Harbor.2024.PROPER.1080p.WEB-DL.H264-Other", now, Interactive, PreferAndUpgrade, Upgrade},
		{"repack from same group", "Lantern.Harbor.2024.REPACK.1080p.WEB-DL.H264-Alpha", now, Interactive, PreferAndUpgrade, Upgrade},
		{"repack from other group", "Lantern.Harbor.2024.REPACK.1080p.WEB-DL.H264-Other", now, Interactive, PreferAndUpgrade, RepackGroupMismatch},
		{"repack without group", "Lantern.Harbor.2024.REPACK.1080p.WEB-DL.H264", now, Interactive, PreferAndUpgrade, RepackGroupUnknown},
		{"propers disabled", "Lantern.Harbor.2024.PROPER.1080p.WEB-DL.H264-Other", now, Interactive, DoNotUpgrade, PropersDisabled},
		{"rss proper for old file", "Lantern.Harbor.2024.PROPER.1080p.WEB-DL.H264-Other", old, RSS, PreferAndUpgrade, ProperForOldFile},
		{"search proper for old file", "Lantern.Harbor.2024.PROPER.1080p.WEB-DL.H264-Other", old, Interactive, PreferAndUpgrade, Upgrade},
		// Revision drops out under DoNotPrefer (EVL-070); equal scores then
		// reject the proper.
		{"do not prefer", "Lantern.Harbor.2024.PROPER.1080p.WEB-DL.H264-Other", now, Interactive, DoNotPrefer, CustomFormatScore},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := hdProfile()
			p.Cutoff = "WEB 1080p"
			c = compile(t, p)
			d := evaluate(t, c, release("r", tt.candidate), target(file(holder, tt.added)),
				Options{Mode: tt.mode, Propers: tt.propers, Explain: true})
			var got Code
			for _, f := range d.Findings {
				if f.Stage == StageIncumbent {
					got = f.Code
				}
			}
			if got != tt.want {
				t.Fatalf("code = %q, want %q (%+v)", got, tt.want, d.Findings)
			}
		})
	}
}

func TestInFlightIncumbent(t *testing.T) {
	c := compile(t, hdProfile())
	inflight := NewIncumbent(arr.Engine{}, "movie", InFlight, "dl-1", "Lantern.Harbor.2024.1080p.BluRay.x264-Beta", time.Time{}, facts.Item{})
	d := evaluate(t, c, release("r", "Lantern.Harbor.2024.1080p.WEB-DL.H264-Alpha"), target(inflight), Options{})
	if !slices.Equal(codes(d, Fail), []Code{BetterQuality}) || d.Findings[0].Params["incumbent"] != "InFlight" {
		t.Fatalf("in-flight holder: %+v", d.Findings)
	}
	// The candidate must beat every holder (EVL-063).
	two := target(file("Lantern.Harbor.2024.720p.WEB-DL.H264-Old", now), inflight)
	d = evaluate(t, c, release("r", "Lantern.Harbor.2024.1080p.BluRay.REMUX.AVC-Gamma"), two, Options{})
	if d.Verdict != Reject || !slices.Contains(codes(d, Fail), QualityCutoff) {
		t.Fatalf("two holders: %+v", d.Findings)
	}
}

func TestLanguageGate(t *testing.T) {
	p := hdProfile()
	p.Language = "fr"
	c := compile(t, p)
	if d := evaluate(t, c, release("r", "Lantern.Harbor.2024.FRENCH.1080p.WEB-DL.H264-Alpha"), target(), Options{}); d.Verdict != Accept {
		t.Fatalf("french: %+v", d.Findings)
	}
	if d := evaluate(t, c, release("r", "Lantern.Harbor.2024.GERMAN.1080p.WEB-DL.H264-Alpha"), target(), Options{}); !slices.Equal(codes(d, Fail), []Code{LanguageNotWanted}) {
		t.Fatalf("german: %+v", d.Findings)
	}
	// An untagged release has an unknown language: reported, not blocking.
	d := evaluate(t, c, release("r", "Lantern.Harbor.2024.1080p.WEB-DL.H264-Alpha"), target(), Options{})
	if d.Verdict != Accept || !slices.Contains(codes(d, UnknownState), LanguageNotWanted) {
		t.Fatalf("untagged: %+v", d.Findings)
	}
}

func TestExplainAddsPassFindings(t *testing.T) {
	c := compile(t, hdProfile())
	r := release("r", "Lantern.Harbor.2024.1080p.WEB-DL.H264-Alpha")
	r.Size = 0
	quiet := evaluate(t, c, r, target(), Options{Mode: Automatic})
	if !slices.Equal(codes(quiet, Pass), []Code{Fill}) || !slices.Equal(codes(quiet, UnknownState), []Code{SizeUnknown}) {
		t.Fatalf("hot path findings: %+v", quiet.Findings)
	}
	if got := quiet.Reasons(); !slices.Equal(got, []string{"SizeUnknown", "Fill"}) {
		t.Fatalf("reasons = %v", got)
	}
	explained := evaluate(t, c, r, target(), Options{Mode: Interactive, Explain: true})
	want := []Code{Obfuscated, Sample, NotWantedKind, SearchMismatch, QualityFamilyMismatch, QualityNotAllowed, RawDisk, LanguageNotWanted, CFBelowMinimum, Fill}
	if got := codes(explained, Pass); !slices.Equal(got, want) {
		t.Fatalf("explained pass codes = %v", got)
	}
	again := evaluate(t, c, r, target(), Options{Mode: Interactive, Explain: true})
	if len(again.Findings) != len(explained.Findings) || again.Key != explained.Key {
		t.Fatal("explain mode is not deterministic")
	}
}

// TestSearchRanking evaluates a synthetic result set end to end and ranks
// the accepted releases with the movie comparer (EVL-081, EVL-100).
func TestSearchRanking(t *testing.T) {
	c := compile(t, hdProfile())
	releases := []Release{
		release("web-old", "Lantern.Harbor.2024.1080p.WEB-DL.H264-Alpha"),
		release("bluray", "Lantern.Harbor.2024.1080p.BluRay.x264-Beta"),
		release("bluray-atmos", "Lantern.Harbor.2024.1080p.BluRay.ATMOS.x264-Gamma"),
		release("web-new", "Lantern.Harbor.2024.1080p.WEBRip.H264-Delta"),
		release("sd", "Lantern.Harbor.2024.720p.WEB-DL.H264-Eta"),
		release("hevc", "Lantern.Harbor.2024.1080p.BluRay.x265-Theta"),
		release("torrent", "Lantern.Harbor.2024.1080p.WEB-DL.H264-Iota"),
	}
	releases[3].PublishedAt = now.Add(-30 * time.Minute)
	releases[6].Protocol, releases[6].Seeders, releases[6].Leechers = "torrent", 500, 20
	var keys []rank.Key
	var ids []string
	rejected := map[string][]Code{}
	for _, r := range releases {
		d := evaluate(t, c, r, target(), Options{})
		if d.Verdict == Accept {
			keys = append(keys, d.Key)
			ids = append(ids, r.ID)
		} else {
			rejected[r.ID] = codes(d, Fail)
		}
	}
	if !slices.Equal(rejected["sd"], []Code{QualityNotAllowed}) || !slices.Equal(rejected["hevc"], []Code{CFBelowMinimum}) || len(rejected) != 2 {
		t.Fatalf("rejected = %v", rejected)
	}
	placements := rank.Order(keys, rank.MovieKeys)
	var order []string
	for _, p := range placements {
		order = append(order, ids[p.Index])
	}
	// Quality first, then format score; within the WEB group the preferred
	// protocol (Usenet) beats the torrent, and the newer Usenet post wins.
	want := []string{"bluray-atmos", "bluray", "web-new", "web-old", "torrent"}
	if !slices.Equal(order, want) {
		t.Fatalf("order = %v, want %v", order, want)
	}
	lost := map[string]rank.Name{}
	for _, p := range placements[1:] {
		if p.LostTo != "bluray-atmos" {
			t.Fatalf("lost to %q", p.LostTo)
		}
		lost[ids[p.Index]] = p.Key
	}
	if lost["bluray"] != rank.Score || lost["web-new"] != rank.Quality || lost["torrent"] != rank.Quality {
		t.Fatalf("first differing keys = %v", lost)
	}
	// Against each other the WEB releases differ on protocol and age.
	if _, key := rank.Compare(keys[slices.Index(ids, "web-new")], keys[slices.Index(ids, "torrent")], rank.MovieKeys); key != rank.Protocol {
		t.Fatalf("web vs torrent key = %q", key)
	}
	if _, key := rank.Compare(keys[slices.Index(ids, "web-new")], keys[slices.Index(ids, "web-old")], rank.MovieKeys); key != rank.Age {
		t.Fatalf("new vs old key = %q", key)
	}
}

// TestEvaluationStageMetrics checks the EVL-105 stage histograms.
func TestEvaluationStageMetrics(t *testing.T) {
	c := compile(t, hdProfile())
	stages := []string{"parse", "match", "cf", "total"}
	before := map[string]float64{}
	for _, stage := range stages {
		before[stage] = seriestest.Value("bonnyread_evaluation_"+stage+"_seconds", map[string]string{})
	}
	evaluate(t, c, release("r", "Lantern.Harbor.2024.1080p.WEB-DL.H264-Alpha"), target(), Options{})
	for _, stage := range stages {
		if got := seriestest.Value("bonnyread_evaluation_"+stage+"_seconds", map[string]string{}); got != before[stage]+1 {
			t.Errorf("%s samples = %v, want %v", stage, got, before[stage]+1)
		}
	}
}

func TestTVRSSPropersAndRepacks(t *testing.T) {
	profile := hdProfile()
	profile.Cutoff = "WEB 1080p"
	c := compile(t, profile)
	episode := &EpisodeTarget{SeriesTitle: "Harbor Signal", Season: 1, Episode: 2}
	base := "Harbor.Signal.S01E02.1080p.WEB-DL.H264-Alpha"
	for _, test := range []struct {
		name, revision string
		added          time.Time
		policy         Propers
		want           Code
	}{
		{"recent proper at cutoff", "PROPER.1080p.WEB-DL.H264-Other", now, PreferAndUpgrade, Upgrade},
		{"proper outside the RSS window", "PROPER.1080p.WEB-DL.H264-Other", now.AddDate(0, 0, -8), PreferAndUpgrade, ProperForOldFile},
		{"same group repack", "REPACK.1080p.WEB-DL.H264-Alpha", now, PreferAndUpgrade, Upgrade},
		{"different group repack", "REPACK.1080p.WEB-DL.H264-Other", now, PreferAndUpgrade, RepackGroupMismatch},
		{"revisions disabled", "PROPER.1080p.WEB-DL.H264-Other", now, DoNotUpgrade, PropersDisabled},
	} {
		t.Run(test.name, func(t *testing.T) {
			snapshot := target(NewIncumbent(c.engine, "tv", File, "file", base, test.added, facts.Item{}))
			snapshot.Episode = episode
			release := release("r", "Harbor.Signal.S01E02."+test.revision)
			d := evaluate(t, c, release, snapshot, Options{Mode: RSS, Propers: test.policy, Explain: true})
			for _, f := range d.Findings {
				if f.Stage == StageIncumbent && f.Code == test.want {
					return
				}
			}
			t.Fatalf("findings = %+v, want %s", d.Findings, test.want)
		})
	}
}
