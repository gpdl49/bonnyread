package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"

	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/cftest"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/cond"
	cfeval "github.com/gpdl49/bonnyread/internal/domain/evaluation/customformat"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/simulate"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/customformat"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/mediasettings"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/search"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// Profile testing (07-profiles.md §3.17, PRF-090, PRF-092, PRF-093). Every
// endpoint reads only and calls the shared condition engine or the pure
// evaluate function; none re-implements matching (PRF-089).

func invalidTest(detail string) error {
	return problem(http.StatusUnprocessableEntity, "validation_failed", detail)
}

// TestProfileCustomFormat runs CF tests (PRF-090).
func (app *App) TestProfileCustomFormat(ctx context.Context, input gen.ProfileFormatTestRequest) (gen.ProfileFormatTest, error) {
	domain := string(input.Domain)
	body := gen.ProfileFormatTest{Domain: input.Domain, Results: []gen.ProfileFormatTestResult{}}
	var conditions []cond.Condition
	var cases []cftest.Case
	switch {
	case (input.FormatId == nil) == (input.Format == nil):
		return body, invalidTest("Give exactly one of formatId and format.")
	case input.Format != nil:
		body.FormatName = input.Format.Name
		for _, c := range input.Format.Conditions {
			conditions = append(conditions, conditionFromInput(c))
		}
	default:
		client := app.store.Catalog
		row, err := client.CustomFormat.Get(ctx, *input.FormatId)
		if err != nil {
			return body, notFound(err, "Custom format not found")
		}
		body.FormatName = row.Name
		if conditions, err = domainConditions(ctx, client, row.ID, domain); err != nil {
			return body, err
		}
		if input.Titles == nil && row.PcdEntityID != nil {
			state, err := app.store.ReadPcdEntity(ctx, *row.PcdEntityID)
			if err != nil {
				return body, err
			}
			if effective, ok, err := store.EffectivePcdDoc(state); err != nil {
				return body, err
			} else if ok {
				cases = store.PcdCustomFormatTests(effective, domain)
			}
		}
	}
	if input.Titles != nil {
		for _, title := range *input.Titles {
			cases = append(cases, cftest.Case{Title: title.Title, ShouldMatch: title.ShouldMatch})
		}
	}
	set, err := cond.Compile(conditions, nil)
	if err != nil {
		message := "A condition does not compile."
		var compileErr *cond.Error
		if errors.As(err, &compileErr) {
			message = compileErr.Error()
		}
		body.CompileError = &message
		return body, nil
	}
	results, err := cftest.Run(ctx, app.profileFormatFacts, set, domain, cases)
	if err != nil {
		return body, invalidTest(err.Error())
	}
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
	return body, nil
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

// domainConditions returns a stored format's conditions for one domain;
// rows scoped to another domain are ignored (PRF-083).
func domainConditions(ctx context.Context, client *ent.Client, format int64, domain string) ([]cond.Condition, error) {
	rows, err := formatConditions(ctx, client, format)
	if err != nil {
		return nil, err
	}
	var out []cond.Condition
	for _, c := range rows {
		if c.Domain != anyDomain && c.Domain != domain {
			continue
		}
		out = append(out, cond.Condition{Name: c.Name, Type: cond.Type(c.Type), Negate: c.Negate, Required: c.Required,
			Patterns: c.Payload.Patterns, Values: c.Payload.Values, Except: c.Payload.Except, Min: c.Payload.Min, Max: c.Payload.Max})
	}
	return out, nil
}

// SimulateProfile ranks releases under one profile (PRF-092).
func (app *App) SimulateProfile(ctx context.Context, input gen.ProfileSimulationRequest) (gen.ProfileSimulation, error) {
	releases, target, err := app.simulationReleases(ctx, string(input.Domain), input.Source, input.Releases)
	if err != nil {
		return gen.ProfileSimulation{}, err
	}
	sim, _, err := app.simulate(ctx, gen.ProfileRef{ProfileId: input.ProfileId, Profile: input.Profile}, string(input.Domain), releases, target)
	return sim, err
}

// CompareProfiles ranks the same releases under two profiles (PRF-093).
func (app *App) CompareProfiles(ctx context.Context, input gen.ProfileComparisonRequest) (gen.ProfileComparison, error) {
	domain := string(input.Domain)
	releases, target, err := app.simulationReleases(ctx, domain, input.Source, input.Releases)
	if err != nil {
		return gen.ProfileComparison{}, err
	}
	a, rowsA, err := app.simulate(ctx, input.A, domain, releases, target)
	if err != nil {
		return gen.ProfileComparison{}, err
	}
	b, rowsB, err := app.simulate(ctx, input.B, domain, releases, target)
	if err != nil {
		return gen.ProfileComparison{}, err
	}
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
	return body, nil
}

func (app *App) simulate(ctx context.Context, ref gen.ProfileRef, domain string, releases []evaluate.Release,
	target *evaluate.Target) (gen.ProfileSimulation, []simulate.Row, error) {
	client := app.store.Catalog
	var compiled *evaluate.Compiled
	var problems []cfeval.Problem
	var err error
	switch {
	case (ref.ProfileId == nil) == (ref.Profile == nil):
		return gen.ProfileSimulation{}, nil, invalidTest("Give exactly one of profileId and profile.")
	case ref.Profile != nil:
		compiled, problems, err = compileDraftProfile(ctx, app.releaseParser, client, *ref.Profile, domain)
	default:
		row, getErr := client.QualityProfile.Get(ctx, *ref.ProfileId)
		if getErr != nil {
			return gen.ProfileSimulation{}, nil, notFound(getErr, "Quality profile not found")
		}
		compiled, err = compileProfileForDomain(ctx, app.releaseParser, client, row, domain)
	}
	if errors.Is(err, evaluate.ErrInvalidProfile) {
		return gen.ProfileSimulation{}, nil, invalidProfile(strings.TrimPrefix(err.Error(), evaluate.ErrInvalidProfile.Error()+": "))
	}
	if err != nil {
		return gen.ProfileSimulation{}, nil, err
	}
	kind := mediasettings.MediaKindMovie
	if domain == "tv" {
		kind = mediasettings.MediaKindTv
	}
	propers, err := loadPropers(ctx, client, kind)
	if err != nil {
		return gen.ProfileSimulation{}, nil, err
	}
	opt := evaluate.Options{Mode: evaluate.Interactive, Explain: true, Propers: propers, Now: time.Now()}
	rows, err := simulate.Run(ctx, app.releaseParser, compiled, domain, releases, target, opt)
	if err != nil {
		return gen.ProfileSimulation{}, nil, invalidTest(err.Error())
	}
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
	return body, rows, nil
}

// compileDraftProfile compiles unsaved profile edits for a domain. Draft
// scores apply to every domain, as local profile scores do; the scored
// formats' conditions are filtered to the domain (PRF-083).
func compileDraftProfile(ctx context.Context, engine releaseparser.Engine, client *ent.Client, input gen.QualityProfileInput, domain string) (*evaluate.Compiled, []cfeval.Problem, error) {
	if err := checkProfileInput(ctx, client, input); err != nil {
		return nil, nil, err
	}
	ids := make([]int64, 0, len(input.FormatScores))
	byID := map[int64]int{}
	for _, s := range input.FormatScores {
		if s.Score != 0 {
			ids = append(ids, s.FormatId)
			byID[s.FormatId] = s.Score
		}
	}
	rows, err := client.CustomFormat.Query().Where(customformat.IDIn(ids...)).All(ctx)
	if err != nil {
		return nil, nil, err
	}
	scores := map[string]int{}
	formats := make([]cfeval.Format, 0, len(rows))
	for _, row := range rows {
		conditions, err := domainConditions(ctx, client, row.ID, domain)
		if err != nil {
			return nil, nil, err
		}
		scores[row.Name] = byID[row.ID]
		formats = append(formats, cfeval.Format{Name: row.Name, Conditions: conditions})
	}
	return evaluate.Compile(engine, evaluate.Profile{
		Name: input.Name, Version: 1, Items: evaluateItems(profileItems(input.Items)), Cutoff: input.Cutoff,
		UpgradesAllowed: input.UpgradesAllowed, MinFormatScore: input.MinFormatScore, UpgradeUntilScore: input.UpgradeUntilScore,
		UpgradeScoreIncrement: input.UpgradeScoreIncrement, Language: profileLanguage(input.Language), Scores: scores,
	}, formats, nil)
}

// simulationReleases resolves the releases of a simulation: an explicit
// list, evaluated without a target, or an item source with the movie's own
// target.
func (app *App) simulationReleases(ctx context.Context, domain string, source *string, list *[]gen.ProfileSimRelease) ([]evaluate.Release, *evaluate.Target, error) {
	switch {
	case (source == nil) == (list == nil):
		return nil, nil, invalidTest("Give exactly one of source and releases.")
	case list != nil:
		releases := make([]evaluate.Release, 0, len(*list))
		for _, r := range *list {
			releases = append(releases, simRelease(r))
		}
		return releases, nil, nil
	}
	ref, ok := strings.CutPrefix(*source, "item:")
	if !ok {
		if strings.HasPrefix(*source, "test_entity:") {
			return nil, nil, invalidTest("Test entity sources are not supported yet.")
		}
		return nil, nil, invalidTest("The source must be item:<movieId>[/<slot>].")
	}
	if domain != "movie" {
		return nil, nil, invalidTest("Item sources are movie-only in this release.")
	}
	idText, slot, _ := strings.Cut(ref, "/")
	id, err := strconv.ParseInt(idText, 10, 64)
	if err != nil || id <= 0 {
		return nil, nil, invalidTest("The source must be item:<movieId>[/<slot>].")
	}
	client := app.store.Catalog
	movies, err := store.Movies(ctx, client, item.IDEQ(id))
	if err != nil {
		return nil, nil, err
	}
	var movie *store.Movie
	for _, m := range movies {
		if slot == "" && (movie == nil || m.Monitored && !movie.Monitored) || slot != "" && m.Slot == slot {
			movie = m
		}
	}
	if movie == nil {
		return nil, nil, problem(http.StatusNotFound, "not_found", "Movie or slot not found")
	}
	target, err := movieEvalTarget(ctx, app.releaseParser, client, movie, true, time.Now())
	if err != nil {
		return nil, nil, err
	}
	releases, err := itemReleases(ctx, client, movie)
	return releases, &target, err
}

// itemReleases lists a movie slot's latest search results and its grab
// history, de-duplicated by title, all local (PRF-092).
func itemReleases(ctx context.Context, client *ent.Client, movie *store.Movie) ([]evaluate.Release, error) {
	var releases []evaluate.Release
	seen := map[string]bool{}
	add := func(r evaluate.Release) {
		if !seen[r.Title] && len(releases) < 500 {
			seen[r.Title] = true
			releases = append(releases, r)
		}
	}
	latest, err := client.Search.Query().Where(search.ItemIDEQ(movie.ID), search.StateEQ(search.StateSucceeded)).
		Order(ent.Desc(search.FieldCreatedAt)).First(ctx)
	if err != nil && !ent.IsNotFound(err) {
		return nil, err
	}
	if latest != nil {
		results := slices.Clone(latest.Releases)
		managed, err := managed.ManagedSearchResults(ctx, client, latest.ID, "", true)
		if err != nil {
			return nil, err
		}
		for _, r := range append(results, managed...) {
			add(evaluate.Release{Title: r.Title, Size: r.SizeBytes, Protocol: storedProtocol(r.Protocol), Seeders: -1, Leechers: -1})
		}
	}
	targets, err := client.DownloadTarget.Query().Where(downloadtarget.ItemSlotIDEQ(movie.ItemSlotID)).
		WithDownload().Order(downloadtarget.ByDownloadID()).All(ctx)
	if err != nil {
		return nil, err
	}
	for _, t := range targets {
		d := t.Edges.Download
		r := evaluate.Release{Title: d.ReleaseTitle, Protocol: string(model.ProtocolUsenet), Seeders: -1, Leechers: -1}
		if d.TorrentTarget != "" {
			r.Protocol = string(model.ProtocolTorrent)
		}
		if d.ReleaseSizeBytes != nil {
			r.Size = *d.ReleaseSizeBytes
		}
		if d.IndexerID != nil {
			r.IndexerID = *d.IndexerID
		}
		add(r)
	}
	return releases, nil
}

func storedProtocol(p model.ReleaseProtocol) string {
	if p == "" {
		return string(model.ProtocolUsenet)
	}
	return string(p)
}

// simRelease converts an explicit release. Flag names follow ACQ-061;
// freeleech, halfleech and doubleupload set the volume factors (EVL-036).
func simRelease(r gen.ProfileSimRelease) evaluate.Release {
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

func (app *App) profileFormatFacts(domain, title string) (cond.Facts, error) {
	return cftest.Facts(app.releaseParser, domain, title)
}
