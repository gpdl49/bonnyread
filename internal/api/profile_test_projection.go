package api

import (
	"slices"
	"strings"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/cftest"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/cond"
	cfeval "github.com/gpdl49/bonnyread/internal/domain/evaluation/customformat"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/simulate"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func ProfileFormatTestBody(body gen.ProfileFormatTest, results []cftest.Result) gen.ProfileFormatTest {
	for _, r := range results {
		out := gen.ProfileFormatTestResult{Title: r.Title, ShouldMatch: r.ShouldMatch, Matched: r.Matched(), Outcome: outcomeBody(r.Outcome),
			Passed: r.Passed, Conditions: []gen.ProfileConditionResult{}}
		if r.Description != "" {
			out.Description = &r.Description
		}
		if r.ParseError != "" {
			out.ParseError = &r.ParseError
		}
		if r.Passed != nil {
			if *r.Passed {
				body.Passed++
			} else {
				body.Failed++
			}
		}
		for _, group := range r.Groups {
			for _, check := range group.Checks {
				c := gen.ProfileConditionResult{Name: check.Name, Type: string(check.Type), Negate: check.Negate, Required: check.Required,
					Matched: outcomeBody(check.Matched), Outcome: outcomeBody(check.Outcome)}
				if check.Reason != "" {
					reason := string(check.Reason)
					c.Reason = &reason
				}
				if check.Fact != "" {
					fact := string(check.Fact)
					c.Fact = &fact
				}
				if check.Value != "" {
					c.Value = &check.Value
				}
				if check.Pattern >= 0 && check.Matched == cond.Pass {
					pattern, index, length := check.Pattern, check.Span.Index, check.Span.Length
					c.Pattern, c.SpanIndex, c.SpanLength = &pattern, &index, &length
				}
				out.Conditions = append(out.Conditions, c)
			}
		}
		body.Results = append(body.Results, out)
	}
	return body
}

func ProfileSimulationBody(compiled *evaluate.Compiled, domain string, problems []cfeval.Problem, rows []simulate.Row) gen.ProfileSimulation {
	body := gen.ProfileSimulation{ProfileName: compiled.Name, Domain: gen.ProfileTestDomain(domain), Cutoff: compiled.Cutoff,
		Releases: make([]gen.ProfileSimulatedRelease, 0, len(rows))}
	if len(problems) > 0 {
		names := make([]string, 0, len(problems))
		for _, p := range problems {
			names = append(names, p.Format)
		}
		body.FormatProblems = &names
	}
	for _, row := range rows {
		d := row.Decision
		out := gen.ProfileSimulatedRelease{Index: row.Index, Title: row.Title, Matched: d.Matched, Verdict: gen.ProfileSimulatedReleaseVerdict(d.Verdict),
			Quality: d.Quality.Quality, QualityRank: row.QualityRank, CutoffPosition: gen.ProfileCutoffPosition(row.CutoffPosition),
			Score: d.Score, Reasons: d.Reasons(), Formats: make([]gen.ProfileFormatScoreItem, 0, len(d.Formats)),
			Findings: make([]gen.ProfileSimFinding, 0, len(d.Findings))}
		if row.Rank > 0 {
			rank := row.Rank
			out.Rank = &rank
		}
		if row.LostTo >= 0 {
			lostTo, lostOn := row.LostTo, string(row.LostOn)
			out.LostTo, out.LostOn = &lostTo, &lostOn
		}
		for _, f := range d.Formats {
			out.Formats = append(out.Formats, gen.ProfileFormatScoreItem{Name: f.Name, Score: f.Score})
		}
		for _, f := range d.Findings {
			finding := gen.ProfileSimFinding{Stage: string(f.Stage), Code: string(f.Code), Outcome: string(f.Outcome)}
			if len(f.Params) > 0 {
				params := f.Params
				finding.Params = &params
			}
			out.Findings = append(out.Findings, finding)
		}
		body.Releases = append(body.Releases, out)
	}
	return body
}

func ProfileComparisonBody(a, b gen.ProfileSimulation, rowsA, rowsB []simulate.Row) gen.ProfileComparison {
	body := gen.ProfileComparison{A: a, B: b, Moves: []gen.ProfileRankMove{}}
	for _, m := range simulate.Compare(rowsA, rowsB) {
		move := gen.ProfileRankMove{Index: m.Index, Title: m.Title}
		if m.RankA > 0 {
			move.RankA = &m.RankA
		}
		if m.RankB > 0 {
			move.RankB = &m.RankB
		}
		if delta, ok := m.Delta(); ok {
			move.Move = &delta
		}
		body.Moves = append(body.Moves, move)
	}
	return body
}

func outcomeBody(o cond.Outcome) gen.ProfileOutcome {
	switch o {
	case cond.Pass:
		return gen.ProfileOutcomePass
	case cond.Unknown:
		return gen.ProfileOutcomeUnknown
	}
	return gen.ProfileOutcomeFail
}

// simRelease converts an explicit release. Flag names follow ACQ-061;
// freeleech, halfleech and doubleupload set the volume factors (EVL-036).
func SimulationRelease(r gen.ProfileSimRelease) evaluate.Release {
	out := evaluate.Release{Title: r.Title, Protocol: string(model.ProtocolUsenet), Seeders: -1, Leechers: -1,
		IndexerID: valueOf(r.IndexerId), Size: valueOf(r.SizeBytes)}
	if r.Protocol != nil {
		out.Protocol = string(*r.Protocol)
	}
	if r.Seeders != nil {
		out.Seeders = *r.Seeders
	}
	if r.Languages != nil {
		out.Languages = slices.Clone(*r.Languages)
	}
	if r.IndexerFlags != nil {
		flags := cond.IndexerFlags{DownloadFactor: 1, UploadFactor: 1}
		for _, flag := range *r.IndexerFlags {
			switch strings.ToLower(flag) {
			case "freeleech":
				flags.DownloadFactor = 0
			case "halfleech":
				flags.DownloadFactor = 0.5
			case "doubleupload":
				flags.UploadFactor = 2
			default:
				flags.Set = append(flags.Set, flag)
			}
		}
		out.IndexerFlags = cond.Is(flags)
	}
	return out
}
