package pcdstore

import (
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/store"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/cond"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/merge"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdentity"
)

// A failing built-in custom-format test becomes an entity problem and the
// pull still applies (PRF-095).
func TestPcdCustomFormatTestProblems(t *testing.T) {
	eachEngine(t, func(t *testing.T, config store.DatabaseConfig) {
		ctx := t.Context()
		s := openTestStore(t, ctx, t.TempDir(), config)
		s.formatFacts = func(_ string, title string) (cond.Facts, error) {
			resolution := "1080p"
			if strings.Contains(title, ".2160p.") {
				resolution = "2160p"
			}
			return cond.Facts{Title: title, Resolution: cond.Is(resolution)}, nil
		}
		db, err := s.LinkPcdDatabase(ctx, PcdLinkSpec{Name: "Synthetic", ShortName: "syn", RepoURL: "https://example.test/db"})
		pcdCheck(t, err)
		regex := refDoc(t, merge.AggregateRegex, "Remux", map[string]string{"pattern": `"\\bremux\\b"`})
		format := refDoc(t, merge.AggregateCustomFormat, "Remux", map[string]string{
			"include_in_rename": "false",
			"conditions[Remux]": `{"type":"release_title","domain":"*","negate":false,"required":true,"regex":{regex:Remux}}`,
			"conditions[2160p]": `{"type":"resolution","domain":"tv","negate":false,"required":true,"value":"2160p"}`,
			// Passes for movies.
			"tests[Lantern.Harbor.2024.1080p.BluRay.REMUX.AVC-GRP|movie]": `{"should_match":true}`,
			"tests[Lantern.Harbor.2024.1080p.BluRay.x264-GRP|movie]":      `{"should_match":false,"description":"encode"}`,
			// Fails: wrong expectation.
			"tests[Lantern.Harbor.2024.720p.WEB-DL-GRP|movie]": `{"should_match":true}`,
			// TV adds the 2160p requirement, so this TV test fails.
			"tests[Night.Ferry.S01E02.1080p.BluRay.REMUX-GRP|tv]": `{"should_match":true}`,
			"tests[Night.Ferry.S01E02.2160p.BluRay.REMUX-GRP|tv]": `{"should_match":true}`,
		})
		applyPull(t, s, db, "c1", nil, regex, format)
		row := s.Catalog.PcdEntity.Query().Where(pcdentity.DatabaseID(db), pcdentity.KindEQ(pcdentity.KindCustomFormat)).OnlyX(ctx)
		var paths []string
		for _, p := range row.Problems {
			if p.Code == pcdMaterialiseProblem+"cf_test_failed" {
				paths = append(paths, p.Path)
			}
		}
		want := []string{"tests[Lantern.Harbor.2024.720p.WEB-DL-GRP|movie]", "tests[Night.Ferry.S01E02.1080p.BluRay.REMUX-GRP|tv]"}
		if len(paths) != 2 || paths[0] != want[0] && paths[0] != want[1] || paths[1] != want[0] && paths[1] != want[1] {
			t.Fatalf("test problems = %v, want %v (all: %+v)", paths, want, row.Problems)
		}

		state, err := s.ReadPcdEntity(ctx, row.ID)
		pcdCheck(t, err)
		effective, ok, err := EffectivePcdDoc(state)
		if err != nil || !ok {
			t.Fatalf("effective = %v %v", ok, err)
		}
		movie := PcdCustomFormatTests(effective, "movie")
		if len(movie) != 3 || movie[0].Title != "Lantern.Harbor.2024.1080p.BluRay.REMUX.AVC-GRP" || !*movie[0].ShouldMatch ||
			movie[1].Description != "encode" || *movie[1].ShouldMatch {
			t.Fatalf("movie tests = %+v", movie)
		}
		if tv := PcdCustomFormatTests(effective, "tv"); len(tv) != 2 {
			t.Fatalf("tv tests = %+v", tv)
		}
	})
}
