package app

import (
	"fmt"
	"testing"

	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/search"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// All titles are invented for Bonnyread.

func ptrTo[T any](v T) *T { return &v }

// TestProfileTestEndpointsHTTP exercises PRF-090, PRF-092 and PRF-093
// through the contract-validated handler.
func TestProfileTestEndpointsHTTP(t *testing.T) {
	core, config := openNamingTestApp(t, SettingsPreviewSource{}, false)
	send := namingRequest(t, core, config)
	ctx := t.Context()

	remux := gen.CustomFormatInput{Name: "Remux", Conditions: []gen.CustomFormatCondition{
		{Name: "remux", Type: gen.CustomFormatConditionTypeReleaseTitle, Required: true, Patterns: &[]string{`\bremux\b`}},
		{Name: "not 720p", Type: gen.CustomFormatConditionTypeResolution, Negate: true, Values: &[]string{"720p"}},
	}}

	// Unsaved edits with explicit titles.
	draft := namingBody[gen.ProfileFormatTest](t, send("POST", "profiles/test/custom-format", gen.ProfileFormatTestRequest{
		Format: &remux, Domain: gen.ProfileTestDomainMovie, Titles: &[]gen.ProfileFormatTestTitle{
			{Title: "Lantern.Harbor.2024.1080p.BluRay.REMUX.AVC-GRP", ShouldMatch: ptrTo(true)},
			{Title: "Lantern.Harbor.2024.720p.BluRay.REMUX.AVC-GRP", ShouldMatch: ptrTo(true)},
			{Title: "Lantern.Harbor.2024.1080p.BluRay.x264-GRP"},
		},
	}, "", 200))
	if draft.FormatName != "Remux" || draft.Passed != 1 || draft.Failed != 1 || len(draft.Results) != 3 || draft.CompileError != nil {
		t.Fatalf("draft = %+v", draft)
	}
	first := draft.Results[0]
	if !first.Matched || first.Outcome != gen.ProfileOutcomePass || len(first.Conditions) != 2 ||
		first.Conditions[0].SpanIndex == nil || *first.Conditions[0].SpanIndex != 33 || *first.Conditions[0].SpanLength != 5 {
		t.Fatalf("first = %+v", first)
	}
	if c := first.Conditions[1]; c.Matched != gen.ProfileOutcomeFail || c.Outcome != gen.ProfileOutcomePass || *c.Value != "1080p" {
		t.Fatalf("negated condition = %+v", c)
	}
	if draft.Results[2].Passed != nil || draft.Results[2].Matched {
		t.Fatalf("third = %+v", draft.Results[2])
	}

	// A stored local format: no tests of its own, so no titles means none.
	stored := namingBody[gen.CustomFormat](t, send("POST", "custom-formats", remux, "", 201))
	empty := namingBody[gen.ProfileFormatTest](t, send("POST", "profiles/test/custom-format",
		gen.ProfileFormatTestRequest{FormatId: &stored.Id, Domain: gen.ProfileTestDomainTv}, "", 200))
	if empty.FormatName != "Remux" || len(empty.Results) != 0 {
		t.Fatalf("stored = %+v", empty)
	}
	tv := namingBody[gen.ProfileFormatTest](t, send("POST", "profiles/test/custom-format", gen.ProfileFormatTestRequest{
		FormatId: &stored.Id, Domain: gen.ProfileTestDomainTv,
		Titles: &[]gen.ProfileFormatTestTitle{{Title: "Night.Ferry.S01E02.1080p.BluRay.REMUX-GRP", ShouldMatch: ptrTo(true)}},
	}, "", 200))
	if tv.Passed != 1 {
		t.Fatalf("tv = %+v", tv)
	}

	broken := remux
	broken.Conditions = []gen.CustomFormatCondition{{Name: "bad", Type: gen.CustomFormatConditionTypeReleaseTitle, Patterns: &[]string{`(unclosed`}}}
	compile := namingBody[gen.ProfileFormatTest](t, send("POST", "profiles/test/custom-format",
		gen.ProfileFormatTestRequest{Format: &broken, Domain: gen.ProfileTestDomainMovie}, "", 200))
	if compile.CompileError == nil || len(compile.Results) != 0 {
		t.Fatalf("compile = %+v", compile)
	}
	send("POST", "profiles/test/custom-format", gen.ProfileFormatTestRequest{Domain: gen.ProfileTestDomainMovie}, "", 422)
	send("POST", "profiles/test/custom-format", gen.ProfileFormatTestRequest{FormatId: ptrTo(int64(99999)), Domain: gen.ProfileTestDomainMovie}, "", 404)

	// Simulation and comparison.
	items := []gen.QualityProfileItem{
		{Name: "WEBDL-720p", Qualities: []string{"WEBDL-720p"}, Allowed: true},
		{Name: "WEBDL-1080p", Qualities: []string{"WEBDL-1080p"}, Allowed: true},
		{Name: "Remux-1080p", Qualities: []string{"Remux-1080p"}, Allowed: true},
	}
	input := gen.QualityProfileInput{Name: "Sim", Items: items, Cutoff: "WEBDL-1080p", UpgradesAllowed: true,
		UpgradeUntilScore: 1000, UpgradeScoreIncrement: 1, FormatScores: []gen.FormatScore{}}
	profile := namingBody[gen.QualityProfile](t, send("POST", "quality-profiles", input, "", 201))
	releases := []gen.ProfileSimRelease{
		{Title: "Lantern.Harbor.2024.720p.WEB-DL.DDP5.1-GRP", SizeBytes: ptrTo(int64(2 << 30))},
		{Title: "Lantern.Harbor.2024.1080p.BluRay.REMUX.AVC-GRP", Protocol: ptrTo(gen.ProfileSimReleaseTorrent), Seeders: ptrTo(5),
			IndexerFlags: &[]string{"freeleech", "internal"}},
		{Title: "Lantern.Harbor.2024.480p.DVDRip.x264-GRP"},
	}
	sim := namingBody[gen.ProfileSimulation](t, send("POST", "profiles/test/profile", gen.ProfileSimulationRequest{
		ProfileId: &profile.Id, Domain: gen.ProfileTestDomainMovie, Releases: &releases}, "", 200))
	if sim.ProfileName != "Sim" || sim.Cutoff != "WEBDL-1080p" || len(sim.Releases) != 3 {
		t.Fatalf("sim = %+v", sim)
	}
	if r := sim.Releases[1]; r.Rank == nil || *r.Rank != 1 || r.CutoffPosition != gen.ProfileCutoffAbove || r.QualityRank != 2 || r.LostTo != nil {
		t.Fatalf("winner = %+v", r)
	}
	if r := sim.Releases[0]; r.Rank == nil || *r.Rank != 2 || *r.LostTo != 1 || r.CutoffPosition != gen.ProfileCutoffBelow {
		t.Fatalf("second = %+v", r)
	}
	if r := sim.Releases[2]; r.Verdict != gen.ProfileSimReject || r.Rank != nil || r.CutoffPosition != gen.ProfileCutoffUnlisted || len(r.Reasons) == 0 {
		t.Fatalf("rejected = %+v", r)
	}

	// b scores the remux format down, so the remux drops below the 720p.
	draftInput := input
	draftInput.Name = "Draft"
	draftInput.MinFormatScore = -1000000
	draftInput.FormatScores = []gen.FormatScore{{FormatId: stored.Id, Score: -500}}
	compare := namingBody[gen.ProfileComparison](t, send("POST", "profiles/test/compare", gen.ProfileComparisonRequest{
		A: gen.ProfileRef{ProfileId: &profile.Id}, B: gen.ProfileRef{Profile: &draftInput}, Domain: gen.ProfileTestDomainMovie, Releases: &releases,
	}, "", 200))
	if compare.B.ProfileName != "Draft" || len(compare.Moves) != 3 {
		t.Fatalf("compare = %+v", compare)
	}
	if m := compare.Moves[1]; m.Move == nil || *m.RankA != 1 || *m.RankB != 1 || *m.Move != 0 {
		// Quality ranks before score, so the remux still wins.
		t.Fatalf("remux move = %+v", m)
	}
	if compare.B.Releases[1].Score != -500 || compare.Moves[2].Move != nil {
		t.Fatalf("draft side = %+v moves %+v", compare.B.Releases[1], compare.Moves)
	}
	send("POST", "profiles/test/profile", gen.ProfileSimulationRequest{Domain: gen.ProfileTestDomainMovie, Releases: &releases}, "", 422)
	send("POST", "profiles/test/profile", gen.ProfileSimulationRequest{ProfileId: &profile.Id, Domain: gen.ProfileTestDomainMovie,
		Source: ptrTo("test_entity:1")}, "", 422)
	send("POST", "profiles/test/profile", gen.ProfileSimulationRequest{ProfileId: &profile.Id, Domain: gen.ProfileTestDomainTv,
		Source: ptrTo("item:1")}, "", 422)

	// An item source: the movie's latest search and grab history, against
	// the movie's own target.
	m := newTestMovie(t, core.store, moviecatalog.MovieInput{Title: "Lantern Harbor", Year: 2024})
	core.store.Catalog.Search.Create().SetID("search-1").SetItemID(m.ID).SetState(search.StateSucceeded).SetReleases([]model.Release{
		{ID: "r1", Title: "Lantern.Harbor.2024.1080p.WEB-DL.DDP5.1-GRP", SizeBytes: 4 << 30},
		{ID: "r2", Title: "Other.Ferry.2023.1080p.WEB-DL.DDP5.1-GRP", SizeBytes: 4 << 30},
	}).ExecX(ctx)
	item := namingBody[gen.ProfileSimulation](t, send("POST", "profiles/test/profile", gen.ProfileSimulationRequest{
		ProfileId: &profile.Id, Domain: gen.ProfileTestDomainMovie, Source: ptrTo(fmt.Sprintf("item:%d", m.ID))}, "", 200))
	// The movie's own target applies: it has no runtime, so the size gate
	// rejects (an explicit list has no runtime and skips it).
	if len(item.Releases) != 2 || !item.Releases[0].Matched || item.Releases[1].Matched ||
		len(item.Releases[0].Reasons) != 1 || item.Releases[0].Reasons[0] != "UnknownRuntime" {
		t.Fatalf("item sim = %+v", item)
	}
	send("POST", "profiles/test/profile", gen.ProfileSimulationRequest{ProfileId: &profile.Id, Domain: gen.ProfileTestDomainMovie,
		Source: ptrTo(fmt.Sprintf("item:%d/nope", m.ID))}, "", 404)
}
