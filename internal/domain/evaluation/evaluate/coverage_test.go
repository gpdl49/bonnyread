package evaluate

import (
	"slices"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/cond"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/customformat"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/arr"
)

func holder(id, q string) Incumbent {
	return Incumbent{Kind: File, ID: id, Name: id, Quality: QualityModel{Quality: q, Revision: Revision{Version: 1}}}
}

// season returns a three-episode season 1 of Harbor Signal, every episode
// monitored, aired and missing.
func season(mutate ...func(*SeasonTarget)) Target {
	s := &SeasonTarget{SeriesTitle: "Harbor Signal", Season: 1, Episodes: []SeasonEpisode{
		{Episode: 1, Monitored: true, Aired: true},
		{Episode: 2, Monitored: true, Aired: true},
		{Episode: 3, Monitored: true, Aired: true},
	}}
	for _, m := range mutate {
		m(s)
	}
	return Target{Season: s}
}

func TestEvaluateSeasonCoverage(t *testing.T) {
	c := compile(t, hdProfile())
	for _, test := range []struct {
		name, title string
		mutate      func(*SeasonTarget)
		episodes    []int
		full        bool
		reason      string // a match-stage rejection when not empty
	}{
		{name: "season pack", title: "Harbor.Signal.S01.1080p.BluRay.x264-GROUP", episodes: []int{1, 2, 3}, full: true},
		{name: "season pack word", title: "Harbor.Signal.Season.1.COMPLETE.1080p.BluRay.x264-GROUP", episodes: []int{1, 2, 3}, full: true},
		{name: "attached multi-episode", title: "Harbor.Signal.S01E01E02.1080p.BluRay.x264-GROUP", episodes: []int{1, 2}},
		{name: "range", title: "Harbor.Signal.S01E02-E03.1080p.BluRay.x264-GROUP", episodes: []int{2, 3}},
		{name: "approved alias", title: "Harbour.Signal.S01.1080p.BluRay.x264-GROUP", episodes: []int{1, 2, 3}, full: true,
			mutate: func(s *SeasonTarget) { s.Aliases = []string{"Harbour Signal"} }},
		{name: "unordered snapshot", title: "Harbor.Signal.S01.1080p.BluRay.x264-GROUP", episodes: []int{1, 2, 3}, full: true,
			mutate: func(s *SeasonTarget) { slices.Reverse(s.Episodes) }},
		{name: "unapproved alias", title: "Harbour.Signal.S01.1080p.BluRay.x264-GROUP", reason: "identity"},
		{name: "single episode stays with the episode flow", title: "Harbor.Signal.S01E02.1080p.BluRay.x264-GROUP", reason: "identity"},
		{name: "gap", title: "Harbor.Signal.S01E01E03.1080p.BluRay.x264-GROUP", reason: "identity"},
		{name: "multi-season", title: "Harbor.Signal.S01-S02.1080p.BluRay.x264-GROUP", reason: "identity"},
		{name: "partial season", title: "Harbor.Signal.S01.Part.1.1080p.BluRay.x264-GROUP", reason: "identity"},
		{name: "wrong season", title: "Harbor.Signal.S02.1080p.BluRay.x264-GROUP", reason: "season"},
		{name: "episode outside the season", title: "Harbor.Signal.S01E03-E04.1080p.BluRay.x264-GROUP", reason: "unknown_episode"},
		{name: "empty snapshot", title: "Harbor.Signal.S01.1080p.BluRay.x264-GROUP", reason: "season_snapshot",
			mutate: func(s *SeasonTarget) { s.Episodes = nil }},
		{name: "duplicate snapshot episode", title: "Harbor.Signal.S01.1080p.BluRay.x264-GROUP", reason: "season_snapshot",
			mutate: func(s *SeasonTarget) { s.Episodes[2].Episode = 2 }},
		{name: "invalid snapshot episode", title: "Harbor.Signal.S01E01E02.1080p.BluRay.x264-GROUP", reason: "season_snapshot",
			mutate: func(s *SeasonTarget) { s.Episodes[2].Episode = 0 }},
	} {
		t.Run(test.name, func(t *testing.T) {
			tg := season()
			if test.mutate != nil {
				test.mutate(tg.Season)
			}
			if test.reason != "" {
				tg.Blocklisted = func(Release) (Block, bool) {
					t.Fatal("item gate ran before the coverage matched")
					return Block{}, false
				}
			}
			d := evaluate(t, c, release("r", test.title), tg, Options{Mode: Automatic})
			if test.reason != "" {
				if d.Matched || d.Verdict != Reject || len(d.Findings) != 1 || d.Findings[0].Code != SearchMismatch ||
					d.Findings[0].Params["reason"] != test.reason || d.Episodes != nil || d.Gain != nil {
					t.Fatalf("expected a %s match rejection, got %+v", test.reason, d)
				}
				return
			}
			if !d.Matched || d.Verdict != Accept || d.FullSeason != test.full || !slices.Equal(d.Episodes, test.episodes) ||
				!slices.Equal(d.Gain, test.episodes) || !slices.Equal(d.Reasons(), []string{string(Fill)}) ||
				d.Quality.Quality != "Bluray-1080p" || d.Group != "GROUP" {
				t.Fatalf("expected an accepted fill of %v, got %+v", test.episodes, d)
			}
		})
	}
}

func TestEvaluateSeasonRejectsAmbiguousTarget(t *testing.T) {
	c := compile(t, hdProfile())
	tg := season()
	tg.Episode = &EpisodeTarget{SeriesTitle: "Harbor Signal", Season: 1, Episode: 2}
	d := evaluate(t, c, release("r", "Harbor.Signal.S01.1080p.BluRay.x264-GROUP"), tg, Options{})
	if d.Matched || d.Verdict != Reject || d.Findings[0].Params["reason"] != "ambiguous_target" {
		t.Fatalf("expected an ambiguous target rejection, got %+v", d)
	}
	// The single-episode flow rejects packs and multi-episode releases.
	for _, title := range []string{"Harbor.Signal.S01.1080p.BluRay.x264-GROUP", "Harbor.Signal.S01E02E03.1080p.BluRay.x264-GROUP"} {
		d := evaluate(t, c, release("r", title), Target{Episode: tg.Episode}, Options{})
		if d.Matched {
			t.Fatalf("the single-episode target matched %q", title)
		}
	}
}

func TestEvaluateSeasonItemGates(t *testing.T) {
	c := compile(t, hdProfile())
	pack := release("r", "Harbor.Signal.S01.1080p.BluRay.x264-GROUP")
	multi := release("r", "Harbor.Signal.S01E02E03.1080p.BluRay.x264-GROUP")
	unmonitored := func(s *SeasonTarget) { s.Episodes[2].Monitored = false }
	unaired := func(s *SeasonTarget) { s.Episodes[2].Aired = false }
	for _, test := range []struct {
		name    string
		r       Release
		mode    Mode
		mutate  func(*SeasonTarget)
		code    Code
		episode []int
	}{
		{name: "unmonitored episode in a pack", r: pack, mode: Automatic, mutate: unmonitored, code: NotMonitored, episode: []int{3}},
		{name: "unmonitored episode in a multi-episode release", r: multi, mode: Automatic, mutate: unmonitored, code: NotMonitored, episode: []int{3}},
		{name: "interactive ignores monitoring", r: pack, mode: Interactive, mutate: unmonitored},
		{name: "unmonitored episode outside the release", r: multi, mode: Automatic, mutate: func(s *SeasonTarget) { s.Episodes[0].Monitored = false }},
		{name: "pack before every episode aired", r: pack, mode: Interactive, mutate: unaired, code: FullSeasonNotAired, episode: []int{3}},
		{name: "pack policy allows unaired", r: pack, mode: Interactive, mutate: func(s *SeasonTarget) { unaired(s); s.Pack.BeforeAired = true }},
		{name: "multi-episode release with an unaired episode", r: multi, mode: Interactive, mutate: unaired},
	} {
		t.Run(test.name, func(t *testing.T) {
			d := evaluate(t, c, test.r, season(test.mutate), Options{Mode: test.mode})
			if test.code == "" {
				if d.Verdict != Accept {
					t.Fatalf("expected acceptance, got %+v", d)
				}
				return
			}
			if d.Verdict != Reject || !slices.Equal(codes(d, Fail), []Code{test.code}) || d.Gain != nil {
				t.Fatalf("expected %s, got %+v", test.code, d)
			}
			for _, f := range d.Findings {
				if f.Code == test.code && !slices.Equal(f.Params["episodes"].([]int), test.episode) {
					t.Fatalf("%s episodes = %v, want %v", test.code, f.Params["episodes"], test.episode)
				}
			}
		})
	}
}

func TestEvaluateSeasonPackPolicy(t *testing.T) {
	c := compile(t, hdProfile())
	pack := release("r", "Harbor.Signal.S01.1080p.BluRay.x264-GROUP")
	// Episode 3 already holds a Bluray at the cutoff; episode 2 holds a WEB-DL
	// below it, and episode 1 is missing.
	held := func(policy PackPolicy) func(*SeasonTarget) {
		return func(s *SeasonTarget) {
			s.Episodes[1].Incumbents = []Incumbent{holder("e2", "WEBDL-1080p")}
			s.Episodes[2].Incumbents = []Incumbent{holder("e3", "Bluray-1080p")}
			s.Pack = policy
		}
	}
	for _, test := range []struct {
		name   string
		policy PackPolicy
		gain   []int
	}{
		{name: "default all"},
		{name: "explicit all", policy: PackPolicy{Kind: PackAll}},
		{name: "any", policy: PackPolicy{Kind: PackAny}, gain: []int{1, 2}},
		{name: "threshold met", policy: PackPolicy{Kind: PackThreshold, Threshold: 66}, gain: []int{1, 2}},
		{name: "threshold missed", policy: PackPolicy{Kind: PackThreshold, Threshold: 67}},
		{name: "invalid threshold", policy: PackPolicy{Kind: PackThreshold}},
		{name: "unknown policy", policy: PackPolicy{Kind: "most"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			d := evaluate(t, c, pack, season(held(test.policy)), Options{Explain: true})
			if !slices.Equal(d.Episodes, []int{1, 2, 3}) || !d.FullSeason || !slices.Equal(d.Gain, test.gain) {
				t.Fatalf("episodes %v gain %v, want gain %v", d.Episodes, d.Gain, test.gain)
			}
			var pf Finding
			for _, f := range d.Findings {
				if f.Code == PackBelowThreshold {
					pf = f
				}
			}
			if pf.Params["upgradable"] != 2 || pf.Params["total"] != 3 || !slices.Equal(pf.Params["notUpgradable"].([]int), []int{3}) {
				t.Fatalf("pack finding %+v", pf)
			}
			if test.gain == nil {
				if d.Verdict != Reject || !slices.Equal(codes(d, Fail), []Code{PackBelowThreshold}) {
					t.Fatalf("expected PackBelowThreshold only, got %+v", d.Findings)
				}
				return
			}
			if d.Verdict != Accept || !slices.Equal(d.Reasons(), []string{string(Upgrade)}) {
				t.Fatalf("expected an upgrade, got %+v", d)
			}
		})
	}

	// Under All, a pack that upgrades every episode is accepted with the
	// whole season as its gain.
	d := evaluate(t, c, pack, season(func(s *SeasonTarget) {
		s.Episodes[1].Incumbents = []Incumbent{holder("e2", "WEBDL-1080p")}
	}), Options{})
	if d.Verdict != Accept || !slices.Equal(d.Gain, []int{1, 2, 3}) || !slices.Equal(d.Reasons(), []string{string(Upgrade)}) {
		t.Fatalf("expected a full upgrade, got %+v", d)
	}
}

func TestEvaluateMultiEpisodeIncumbents(t *testing.T) {
	c := compile(t, hdProfile())
	multi := release("r", "Harbor.Signal.S01E02E03.1080p.BluRay.x264-GROUP")
	// Every covered episode must be beaten (EVL-072), even under PackAny.
	d := evaluate(t, c, multi, season(func(s *SeasonTarget) {
		s.Episodes[1].Incumbents = []Incumbent{holder("e2", "WEBDL-1080p")}
		s.Episodes[2].Incumbents = []Incumbent{holder("e3", "Remux-1080p")}
		s.Pack.Kind = PackAny
	}), Options{})
	if d.Verdict != Reject || d.Gain != nil || len(codes(d, Fail)) != 1 {
		t.Fatalf("expected one incumbent rejection, got %+v", d)
	}
	for _, f := range d.Findings {
		if f.Outcome == Fail && (f.Stage != StageIncumbent || f.Params["episode"] != 3 || f.Params["id"] != "e3") {
			t.Fatalf("unexpected rejection %+v", f)
		}
	}
	// An unrelated episode's holder does not matter.
	d = evaluate(t, c, multi, season(func(s *SeasonTarget) {
		s.Episodes[0].Incumbents = []Incumbent{holder("e1", "Remux-1080p")}
		s.Episodes[1].Incumbents = []Incumbent{holder("e2", "WEBDL-1080p")}
	}), Options{})
	if d.Verdict != Accept || !slices.Equal(d.Gain, []int{2, 3}) || !slices.Equal(d.Reasons(), []string{string(Upgrade)}) {
		t.Fatalf("expected an upgrade of 2 and 3, got %+v", d)
	}
}

func TestEvaluateSeasonSizeAndFacts(t *testing.T) {
	p := hdProfile()
	p.Scores = map[string]int{"Pack": 25}
	c, problems, err := Compile(arr.Engine{}, p, []customformat.Format{{Name: "Pack", Conditions: []cond.Condition{
		{Name: "type", Type: cond.ReleaseType, Values: []string{"season_pack"}, Required: true},
	}}}, nil)
	if err != nil || len(problems) > 0 {
		t.Fatalf("compile: %v %v", err, problems)
	}
	maxRate := 100.0
	size := int64(9_000_000_000) // 200 MB/min for one episode, 100 for two
	sized := func(title string) Decision {
		tg := season()
		tg.RuntimeMinutes = 45
		tg.SizeDefinitions = map[string]SizeDefinition{"Bluray-1080p": {Max: &maxRate}}
		r := release("r", title)
		r.Size = size
		return evaluate(t, c, r, tg, Options{Explain: true})
	}
	pack := sized("Harbor.Signal.S01.1080p.BluRay.x264-GROUP")
	multi := sized("Harbor.Signal.S01E02E03.1080p.BluRay.x264-GROUP")
	if pack.Verdict != Accept || pack.Score != 25 || multi.Verdict != Accept || multi.Score != 0 {
		t.Fatalf("pack %+v\nmulti %+v", pack, multi)
	}
	for _, d := range []Decision{pack, multi} {
		for _, f := range d.Findings {
			if f.Code == SizeOutOfRange && f.Params["runtimeMinutes"] != 45*len(d.Episodes) {
				t.Fatalf("size runtime %v for %d episodes", f.Params["runtimeMinutes"], len(d.Episodes))
			}
		}
	}
	if d := sized("Harbor.Signal.S01E01E02E03.1080p.BluRay.x264-GROUP"); d.Verdict != Accept {
		t.Fatalf("three episodes: %+v", d)
	}
	size = 9_100_000_000
	if d := sized("Harbor.Signal.S01E02E03.1080p.BluRay.x264-GROUP"); d.Verdict != Reject || !slices.Equal(codes(d, Fail), []Code{SizeOutOfRange}) {
		t.Fatalf("oversized two episodes: %+v", d)
	}
}
