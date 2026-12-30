package evaluate

import (
	"encoding/json"
	"os"
	"slices"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/cond"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/customformat"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/quality"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/rank"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/arr"
)

func TestEvaluateSingleEpisodeIdentity(t *testing.T) {
	c := fixtureProfile(t)
	// The first four releases are the synthetic indexer results from PR #67.
	for _, test := range []struct {
		name, title string
		aliases     []string
		season      int
		special     bool
		want        bool
	}{
		{name: "canonical", title: "Harbor.Signal.S01E02.1080p.WEB-DL", season: 1, want: true},
		{name: "wrong series with matching coordinate", title: "Harbor.Signal.After.Dark.S01E02.1080p.WEB-DL", season: 1},
		{name: "wrong episode", title: "Harbor.Signal.S01E03.1080p.WEB-DL", season: 1},
		{name: "episode range", title: "Harbor.Signal.S01E02-E03.1080p.WEB-DL", season: 1},
		{name: "wrong season", title: "Harbor.Signal.S02E02.1080p.WEB-DL", season: 1},
		{name: "approved alias", title: "harbour_signal.s01e02.1080p.WEB-DL", aliases: []string{"Harbour Signal"}, season: 1, want: true},
		{name: "unapproved alias", title: "harbour_signal.s01e02.1080p.WEB-DL", season: 1},
		{name: "approved alias with wrong episode", title: "harbour_signal.s01e03.1080p.WEB-DL", aliases: []string{"Harbour Signal"}, season: 1},
		{name: "multiple episodes", title: "Harbor.Signal.S01E02E03.1080p.WEB-DL", season: 1},
		{name: "season pack", title: "Harbor.Signal.S01.COMPLETE.1080p.WEB-DL", season: 1},
		{name: "daily", title: "Harbor.Signal.2026.12.20.1080p.WEB-DL", season: 1},
		{name: "absolute", title: "Harbor.Signal.002.1080p.WEB-DL", season: 1},
		{name: "special", title: "Harbor.Signal.S00E02.1080p.WEB-DL", season: 0},
		{name: "monitored special", title: "Harbor.Signal.S00E02.1080p.WEB-DL", season: 0, special: true, want: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			tg := Target{Episode: &EpisodeTarget{
				SeriesTitle: "Harbor Signal", Aliases: test.aliases, Season: test.season, Episode: 2, AllowSpecial: test.special,
			}}
			if !test.want {
				tg.Blocklisted = func(Release) (Block, bool) {
					t.Fatal("item gate ran before episode identity matched")
					return Block{}, false
				}
			}
			d := evaluate(t, c, release("r", test.title), tg, Options{})
			if test.want {
				if !d.Matched || d.Verdict != Accept || !slices.Equal(d.Reasons(), []string{string(Fill)}) {
					t.Fatalf("expected a matched fill, got %+v", d)
				}
				return
			}
			if d.Matched || d.Verdict != Reject || d.Quality.Quality != quality.Unknown || d.Key != (rank.Key{}) ||
				len(d.Findings) != 1 || d.Findings[0].Stage != StageMatch || d.Findings[0].Code != SearchMismatch ||
				d.Findings[0].Outcome != Fail {
				t.Fatalf("expected a match-stage rejection, got %+v", d)
			}
		})
	}
}

func TestEvaluateSingleEpisodeScoring(t *testing.T) {
	p := hdProfile()
	p.Scores = map[string]int{"Exact TV release": 25}
	p.MinFormatScore = 25
	one := 1.0
	c, problems, err := Compile(arr.Engine{}, p, []customformat.Format{{Name: "Exact TV release", Conditions: []cond.Condition{
		{Name: "series", Type: cond.ParsedTitle, Patterns: []string{`^Brass Lantern District$`}, Required: true},
		{Name: "type", Type: cond.ReleaseType, Values: []string{"single_episode"}, Required: true},
		{Name: "codec", Type: cond.Codec, Values: []string{"h264"}, Required: true},
		{Name: "season", Type: cond.Season, Min: &one, Max: &one, Required: true},
		{Name: "episode", Type: cond.Episode, Min: &one, Max: &one, Required: true},
	}}}, nil)
	if err != nil || len(problems) > 0 {
		t.Fatalf("compile: %v %v", err, problems)
	}
	data, err := os.ReadFile("../../../../testdata/release-parser/tv.json")
	if err != nil {
		t.Fatal(err)
	}
	var corpus releaseparser.Corpus
	if err := json.Unmarshal(data, &corpus); err != nil {
		t.Fatal(err)
	}
	const id = "brass-lantern-district-s01e01"
	index := slices.IndexFunc(corpus.Cases, func(test releaseparser.Case) bool { return test.ID == id })
	if index < 0 {
		t.Fatalf("missing synthetic fixture %q", id)
	}
	r := release(id, corpus.Cases[index].Title)
	tg := Target{Episode: &EpisodeTarget{SeriesTitle: "Lantern District", Aliases: []string{"Brass Lantern District"}, Season: 1, Episode: 1}}
	d := evaluate(t, c, r, tg, Options{Explain: true})
	if !d.Matched || d.Verdict != Accept || d.Quality.Quality != "WEBDL-1080p" || d.Group != "COGWHEEL" ||
		d.Key.ReleaseID != r.ID || d.Key.Score != 25 || d.Score != 25 ||
		!slices.Equal(d.Formats, []FormatScore{{Name: "Exact TV release", Score: 25}}) {
		t.Fatalf("expected a scored and ranked episode, got %+v", d)
	}
}

func TestEvaluateDailyEpisodeIdentity(t *testing.T) {
	c := fixtureProfile(t)
	// The episode aired at 23:30 New York time on 2026-12-20, which is
	// 2026-12-21 04:30 UTC. Only the local air date identifies it.
	for _, test := range []struct {
		name, title string
		aliases     []string
		want        bool
	}{
		{name: "local air date", title: "Evening.Ledger.2026.12.20.1080p.WEB-DL", want: true},
		{name: "approved alias", title: "the_evening_ledger.2026.12.20.1080p.WEB-DL", aliases: []string{"The Evening Ledger"}, want: true},
		{name: "UTC air date", title: "Evening.Ledger.2026.12.21.1080p.WEB-DL"},
		{name: "wrong series", title: "Evening.Ledger.Weekend.2026.12.20.1080p.WEB-DL"},
		{name: "unapproved alias", title: "the_evening_ledger.2026.12.20.1080p.WEB-DL"},
		{name: "season and episode name", title: "Evening.Ledger.S2026E140.1080p.WEB-DL"},
		{name: "part", title: "Evening.Ledger.2026.12.20.Part.1.1080p.WEB-DL"},
		{name: "two dates", title: "Evening.Ledger.2026.12.20.2026.12.21.1080p.WEB-DL"},
	} {
		t.Run(test.name, func(t *testing.T) {
			tg := Target{Episode: &EpisodeTarget{
				SeriesTitle: "Evening Ledger", Aliases: test.aliases, Season: 2026, Episode: 140, Daily: true, AirDate: "2026-12-20",
			}}
			d := evaluate(t, c, release("r", test.title), tg, Options{})
			if test.want {
				if !d.Matched || d.Verdict != Accept || d.Quality.Quality == quality.Unknown {
					t.Fatalf("expected a matched fill, got %+v", d)
				}
				return
			}
			if d.Matched || d.Verdict != Reject || len(d.Findings) != 1 || d.Findings[0].Code != SearchMismatch ||
				d.Findings[0].Params["airDate"] != "2026-12-20" {
				t.Fatalf("expected a match-stage rejection, got %+v", d)
			}
		})
	}
	// Without an air date the daily target matches nothing, not the numbers.
	d := evaluate(t, c, release("r", "Evening.Ledger.S2026E140.1080p.WEB-DL"),
		Target{Episode: &EpisodeTarget{SeriesTitle: "Evening Ledger", Season: 2026, Episode: 140, Daily: true}}, Options{})
	if d.Matched {
		t.Fatalf("a daily target without an air date matched %+v", d)
	}
}
