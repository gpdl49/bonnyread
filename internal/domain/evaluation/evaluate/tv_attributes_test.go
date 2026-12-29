package evaluate

import (
	"slices"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/cftest"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/cond"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/customformat"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/facts"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/arr"
)

func TestTVAttributeParity(t *testing.T) {
	season := &SeasonTarget{SeriesTitle: "Harbor Signal", Season: 1, Episodes: []SeasonEpisode{
		{Episode: 1, Monitored: true, Aired: true},
		{Episode: 2, Monitored: true, Aired: true},
	}}
	singleEpisode := &EpisodeTarget{SeriesTitle: "Harbor Signal", Season: 1, Episode: 1}
	cases := []struct {
		name, title, quality, group, releaseType string
		target                                   Target
		revision                                 Revision
	}{
		{"single", "Harbor.Signal.S01E01.1080p.WEB-DL.REPACK-QUAY", "WEBDL-1080p", "QUAY", "single_episode",
			Target{Episode: singleEpisode}, Revision{Version: 2, IsRepack: true}},
		{"multi", "Harbor.Signal.S01E01E02.1080p.WEB-DL-QUAY", "WEBDL-1080p", "QUAY", "multi_episode",
			Target{Season: season}, Revision{Version: 1}},
		{"pack", "Harbor.Signal.S01.2160p.COMPLETE.UHD.BluRay.HEVC-QUAY", "Bluray-2160p", "QUAY", "season_pack",
			Target{Season: season}, Revision{Version: 1}},
		{"daily", "Night.Ferry.2026.12.01.1080p.WEB-DL.REAL-PIER", "WEBDL-1080p", "PIER", "single_episode",
			Target{Episode: &EpisodeTarget{SeriesTitle: "Night Ferry", Daily: true, AirDate: "2026-12-01"}}, Revision{Version: 1, Real: 1}},
		{"anime subgroup", "[LANTERN] Harbor.Signal.S01E01.1080p.WEB-DL", "WEBDL-1080p", "LANTERN", "single_episode",
			Target{Episode: singleEpisode}, Revision{Version: 1}},
		{"annotation", "Harbor.Signal.S01E01.1080p.WEB-DL-QUAY archived copy", "WEBDL-1080p", "QUAY", "single_episode",
			Target{Episode: singleEpisode}, Revision{Version: 1}},
		{"source word in series name", "BluRay.Beacon.S01E01.1080p.WEB-DL-QUAY", "WEBDL-1080p", "QUAY", "single_episode",
			Target{Episode: &EpisodeTarget{SeriesTitle: "BluRay Beacon", Season: 1, Episode: 1}}, Revision{Version: 1}},
		{"first Sonarr resolution", "2160p.Beacon.S01E01.1080p.WEB-DL-QUAY", "WEBDL-2160p", "QUAY", "single_episode",
			Target{Episode: &EpisodeTarget{SeriesTitle: "2160p Beacon", Season: 1, Episode: 1}}, Revision{Version: 1}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			conditions := []cond.Condition{
				{Name: "quality", Type: cond.Quality, Values: []string{tc.quality}, Required: true},
				{Name: "group", Type: cond.ReleaseGroup, Patterns: []string{"^" + tc.group + "$"}, Required: true},
				{Name: "type", Type: cond.ReleaseType, Values: []string{tc.releaseType}, Required: true},
			}
			profile := hdProfile()
			profile.Items = append(profile.Items, single("Bluray-2160p", true), single("WEBDL-2160p", true))
			profile.Scores = map[string]int{"Exact": 25}
			compiled, problems, err := Compile(arr.Engine{}, profile, []customformat.Format{{Name: "Exact", Conditions: conditions}}, nil)
			if err != nil || len(problems) > 0 {
				t.Fatalf("compile: %v %v", err, problems)
			}
			set, err := cond.Compile(conditions, nil)
			if err != nil {
				t.Fatal(err)
			}
			f, err := cftest.Facts(arr.Engine{}, "tv", tc.title)
			if err != nil || f.Quality.Value != tc.quality || f.ReleaseGroup.Value != tc.group {
				t.Fatalf("tester quality=%q group=%q error=%v", f.Quality.Value, f.ReleaseGroup.Value, err)
			}
			tests, err := cftest.Run(t.Context(), testFormatFacts, set, "tv", []cftest.Case{{Title: tc.title}})
			if err != nil || len(tests) != 1 || !tests[0].Matched() {
				t.Fatalf("format tester: %v %v", tests, err)
			}
			decision := evaluate(t, compiled, release("candidate", tc.title), tc.target, Options{})
			if !decision.Matched || decision.Verdict != Accept || decision.Quality != (QualityModel{Quality: tc.quality, Revision: tc.revision}) ||
				decision.Group != tc.group || !slices.Equal(decision.Formats, []FormatScore{{Name: "Exact", Score: 25}}) {
				t.Fatalf("candidate: %+v", decision)
			}
			file := NewIncumbent(arr.Engine{}, "tv", File, "file", tc.title, time.Time{}, facts.Item{})
			inFlight := NewIncumbent(arr.Engine{}, "tv", InFlight, "grab", tc.title, time.Time{}, facts.Item{})
			_, _, score := compiled.HolderCutoff(t.Context(), file)
			_, _, inFlightScore := compiled.HolderCutoff(t.Context(), inFlight)
			if file.Quality != decision.Quality || file.Group != decision.Group || score != decision.Score ||
				compiled.Upgrade(file.Quality, score, decision.Quality, decision.Score, PreferAndUpgrade) != CustomFormatScore {
				t.Fatalf("same name: file quality=%+v group=%q score=%d, candidate quality=%+v group=%q score=%d",
					file.Quality, file.Group, score, decision.Quality, decision.Group, decision.Score)
			}
			if inFlight.Quality != file.Quality || inFlight.Group != file.Group || inFlightScore != score {
				t.Fatalf("in-flight quality=%+v group=%q score=%d, file quality=%+v group=%q score=%d",
					inFlight.Quality, inFlight.Group, inFlightScore, file.Quality, file.Group, score)
			}
		})
	}
}

func testFormatFacts(domain, title string) (cond.Facts, error) {
	return cftest.Facts(arr.Engine{}, domain, title)
}
