package cftest

import (
	"context"
	"errors"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/cond"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/arr"
)

// All titles are invented for Bonnyread.

func TestRun(t *testing.T) {
	set, err := cond.Compile([]cond.Condition{
		{Name: "remux", Type: cond.ReleaseTitle, Required: true, Patterns: []string{`\bremux\b`}},
		{Name: "not 720p", Type: cond.Resolution, Negate: true, Values: []string{"720p"}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	yes, no := true, false
	results, err := Run(context.Background(), testFacts, set, "movie", []Case{
		{Title: "Lantern.Harbor.2024.1080p.BluRay.REMUX.AVC-GRP", ShouldMatch: &yes},
		{Title: "Lantern.Harbor.2024.720p.BluRay.REMUX.AVC-GRP", ShouldMatch: &yes},
		{Title: "Lantern.Harbor.2024.1080p.BluRay.x264-GRP"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !results[0].Matched() || results[0].Passed == nil || !*results[0].Passed {
		t.Fatalf("first = %+v", results[0])
	}
	if results[1].Matched() || *results[1].Passed {
		t.Fatalf("second = %+v", results[1])
	}
	if results[2].Passed != nil || results[2].Matched() {
		t.Fatalf("third = %+v", results[2])
	}
	// Explain mode traces every group, with the matched span.
	groups := results[0].Groups
	if len(groups) != 2 || groups[0].Checks[0].Span.Length != 5 || groups[1].Checks[0].Value != "1080p" {
		t.Fatalf("trace = %+v", groups)
	}
	// A title carries no size, so a size condition is unknown and the
	// format does not match.
	sized, _ := cond.Compile([]cond.Condition{{Name: "small", Type: cond.Size, Max: ptr(1e9)}}, nil)
	unknown, _ := Run(context.Background(), testFacts, sized, "movie", []Case{{Title: "Lantern.Harbor.2024.1080p.BluRay.x264-GRP", ShouldMatch: &yes}})
	if unknown[0].Outcome != cond.Unknown || *unknown[0].Passed || unknown[0].Groups[0].Checks[0].Reason != cond.ReasonFactUnknown {
		t.Fatalf("unknown = %+v", unknown[0])
	}

	tv, err := Run(context.Background(), testFacts, set, "tv", []Case{{Title: "Night.Ferry.S01E02.1080p.BluRay.REMUX-GRP", ShouldMatch: &no}})
	if err != nil || !tv[0].Matched() || *tv[0].Passed {
		t.Fatalf("tv = %+v %v", tv, err)
	}
	if _, err := Run(context.Background(), testFacts, set, "music", nil); !errors.Is(err, ErrDomain) {
		t.Fatalf("music err = %v", err)
	}
}

func TestTVFacts(t *testing.T) {
	f, err := testFacts("tv", "Night.Ferry.S01E02E03.2160p.WEB-DL.DV.HDR10-GRP")
	if err != nil {
		t.Fatal(err)
	}
	if f.ReleaseType.Value != "multi_episode" || f.Season.Value != 1 || f.Resolution.Value != "2160p" || f.ParsedTitle.Value != "Night Ferry" {
		t.Fatalf("facts = %+v", f)
	}
	pack, _ := testFacts("tv", "Night.Ferry.S01.1080p.WEB-DL-GRP")
	if pack.ReleaseType.Value != "season_pack" || pack.Episode.Known {
		t.Fatalf("pack = %+v", pack)
	}
	plain, err := testFacts("tv", "Night Ferry 1080p WEB-DL")
	if err != nil || plain.ReleaseType.Known || plain.Resolution.Value != "1080p" {
		t.Fatalf("unnumbered = %+v %v", plain, err)
	}
}

func ptr(v float64) *float64 { return &v }

func testFacts(domain, title string) (cond.Facts, error) {
	return Facts(arr.Engine{}, domain, title)
}
