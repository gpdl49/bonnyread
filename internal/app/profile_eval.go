package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"

	"context"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/seeding"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/cond"
	cfeval "github.com/gpdl49/bonnyread/internal/domain/evaluation/customformat"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/facts"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/rank"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/platform/metrics"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/customformat"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/mediasettings"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/profilescore"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotprofile"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// ProfileMissing is a Bonnyread reason code (additive under EVL-111): the
// movie's slot is linked to no quality profile, so nothing is accepted.
const ProfileMissing = "ProfileMissing"

// movieEvaluation is the snapshot one movie slot is evaluated against
// (EVL-002): the compiled profile, the holders and the blocklist are read
// once, before any release is evaluated.
type movieEvaluation struct {
	engine            releaseparser.Engine
	torrentConfigured bool
	profile           *ent.QualityProfile
	compiled          *evaluate.Compiled
	target            evaluate.Target
	options           evaluate.Options
	libraryGen        int64
	profileGen        int64
}

// terminal download phases (EVL-061); every other phase is InFlight.
var terminalPhases = store.DownloadTerminalPhases

// loadMovieEvaluation reads the movie's slot profile, its formats, holders
// and the blocklist.
func loadMovieEvaluation(ctx context.Context, engine releaseparser.Engine, client *ent.Client, movie *store.Movie, mode evaluate.Mode) (*movieEvaluation, error) {
	now := time.Now()
	e := &movieEvaluation{engine: engine, options: evaluate.Options{
		Mode: mode, Explain: mode == evaluate.Interactive, Propers: evaluate.PreferAndUpgrade, Now: now,
	}}
	var err error
	if e.libraryGen, err = evaluationGeneration(ctx, client, "items", "activity"); err != nil {
		return nil, err
	}
	if e.profileGen, err = evaluationGeneration(ctx, client, "profiles"); err != nil {
		return nil, err
	}
	e.target.MovieTitle, e.target.MovieYear = movie.Title, movie.Year
	// The TitleSlot holds the profile binding (DOM-043, PRF-084). A movie
	// that is not projected yet reads the legacy slot link.
	slot, err := movieSlot(ctx, client, movie)
	if err != nil {
		return nil, err
	}
	monitored := movie.Monitored
	var profileID int64
	if slot != nil {
		profileID, monitored = slot.Edges.TitleSlot.QualityProfileID, slot.Monitored
	} else {
		link, err := client.SlotProfile.Query().Where(slotprofile.MediaKindEQ(slotprofile.MediaKindMovie), slotprofile.SlotEQ(movie.Slot)).Only(ctx)
		if ent.IsNotFound(err) {
			return e, nil
		}
		if err != nil {
			return nil, err
		}
		profileID = link.QualityProfileID
	}
	e.profile, err = client.QualityProfile.Get(ctx, profileID)
	if ent.IsNotFound(err) {
		return e, nil
	}
	if err != nil {
		return nil, err
	}
	e.profileGen = max(e.profileGen, e.profile.Version)
	if e.options.Propers, err = loadPropers(ctx, client, mediasettings.MediaKindMovie); err != nil {
		return nil, err
	}
	if e.compiled, err = compileProfile(ctx, engine, client, e.profile); err != nil {
		return nil, err
	}
	if e.target, err = movieEvalTarget(ctx, engine, client, movie, monitored, now); err != nil {
		return nil, err
	}
	return e, nil
}

// compileProfile resolves the profile's scores for the movie domain through
// the fallback chain [movie, *] (PRF-082) and compiles only the scored
// formats (EVL-049).
func compileProfile(ctx context.Context, engine releaseparser.Engine, client *ent.Client, row *ent.QualityProfile) (*evaluate.Compiled, error) {
	return compileProfileForDomain(ctx, engine, client, row, "movie")
}

func compileProfileForDomain(ctx context.Context, engine releaseparser.Engine, client *ent.Client, row *ent.QualityProfile, domain string) (*evaluate.Compiled, error) {
	scoreRows, err := client.ProfileScore.Query().Where(profilescore.QualityProfileIDEQ(row.ID),
		profilescore.DomainIn(domain, anyDomain)).WithCustomFormat().All(ctx)
	if err != nil {
		return nil, err
	}
	scores := map[string]int{}
	domains := map[string]string{}
	var ids []int64
	for _, score := range scoreRows {
		name := score.Edges.CustomFormat.Name
		if prior, ok := domains[name]; ok && prior == domain {
			continue
		}
		if _, seen := domains[name]; !seen {
			ids = append(ids, score.CustomFormatID)
		}
		domains[name], scores[name] = score.Domain, score.Score
	}
	formatRows, err := client.CustomFormat.Query().Where(customformat.IDIn(ids...)).All(ctx)
	if err != nil {
		return nil, err
	}
	formats := make([]cfeval.Format, 0, len(formatRows))
	for _, format := range formatRows {
		if scores[format.Name] == 0 {
			continue
		}
		conditions, err := formatConditions(ctx, client, format.ID)
		if err != nil {
			return nil, err
		}
		f := cfeval.Format{Name: format.Name}
		for _, c := range conditions {
			if c.Domain != anyDomain && c.Domain != domain {
				continue // PRF-083: rows for other domains are ignored.
			}
			f.Conditions = append(f.Conditions, cond.Condition{Name: c.Name, Type: cond.Type(c.Type), Negate: c.Negate,
				Required: c.Required, Patterns: c.Payload.Patterns, Values: c.Payload.Values, Except: c.Payload.Except,
				Min: c.Payload.Min, Max: c.Payload.Max})
		}
		formats = append(formats, f)
	}
	compiled, _, err := evaluate.Compile(engine, evaluate.Profile{
		ID: row.ID, Name: row.Name, Version: row.Version, Items: evaluateItems(row.Items), Cutoff: row.Cutoff,
		UpgradesAllowed: row.UpgradesAllowed, MinFormatScore: row.MinCfScore, UpgradeUntilScore: row.UpgradeUntilScore,
		UpgradeScoreIncrement: row.UpgradeScoreIncrement, Language: row.Language, Scores: scores,
	}, formats, nil)
	// A format that fails to compile is disabled (EVL-048); the CRUD API
	// rejects such formats, so none are expected here.
	return compiled, err
}

// movieEvalTarget loads the holders (EVL-061), the blocklist (EVL-058) and the
// imported release identities of the movie.
func movieEvalTarget(ctx context.Context, engine releaseparser.Engine, client *ent.Client, movie *store.Movie, monitored bool, now time.Time) (evaluate.Target, error) {
	target := evaluate.Target{MovieTitle: movie.Title, MovieYear: movie.Year, Monitored: monitored}
	// The movie's downloads are its ItemSlot's targets (D20, DLD-048).
	targets, err := client.DownloadTarget.Query().Where(downloadtarget.ItemSlotIDEQ(movie.ItemSlotID)).
		WithDownload().Order(downloadtarget.ByDownloadID()).All(ctx)
	if err != nil {
		return target, err
	}
	imported := map[blockKey]bool{}
	importedTitles := map[int64]string{} // library file → release title
	for _, t := range targets {
		d := t.Edges.Download
		switch {
		case d.Phase == download.PhaseImported:
			imported[identityOf(d.ReleaseID, "")] = true
			if t.MediaFileID != nil {
				importedTitles[*t.MediaFileID] = d.ReleaseTitle
			}
		case t.Outcome == downloadtarget.OutcomePending && !store.DownloadTerminal(d.Phase):
			// InFlight: a pending target of a non-terminal Download;
			// import_blocked counts (EVL-061).
			target.Incumbents = append(target.Incumbents,
				evaluate.NewIncumbent(engine, "movie", evaluate.InFlight, d.ID, d.ReleaseTitle, time.Time{}, facts.Item{}))
		}
	}
	files, err := store.MovieFilesOf(ctx, client, movie.ID)
	if err != nil {
		return target, err
	}
	for _, f := range files {
		name, ok := importedTitles[f.ID]
		if !ok {
			name = strings.TrimSuffix(filepath.Base(f.Path), filepath.Ext(f.Path))
		}
		incumbent := evaluate.NewIncumbent(engine, "movie", evaluate.File, strconv.FormatInt(f.ID, 10), name, time.Time{}, facts.Item{})
		if f.Quality != "" {
			// A rescan re-derived the quality of the changed file (IMP-079).
			incumbent.Quality.Quality = f.Quality
			incumbent.Facts.Quality = cond.Is(f.Quality)
		}
		withProbe(ctx, client, f.CatalogFile, &incumbent)
		target.Incumbents = append(target.Incumbents, incumbent)
	}
	target.Imported = func(r evaluate.Release) bool { return imported[identityOf(r.ID, r.IndexerID)] }
	blocklist, err := loadBlocklist(ctx, client, now)
	if err != nil {
		return target, err
	}
	target.Blocklisted = blocklist.lookup
	target.RuntimeMinutes = valueOf(movie.RuntimeMinutes)
	target.SizeDefinitions, err = movieSizeDefinitions(ctx, client)
	return target, err
}

// verdict evaluates one release into the stored record (RSS verdicts carry
// no NZB link).
func (e *movieEvaluation) verdict(ctx context.Context, id, indexerID string, release acquisition.Release) model.Release {
	result := model.Release{ID: id, Title: release.Title, Protocol: release.Protocol, Reasons: []string{}, SizeBytes: release.Size, LibraryGeneration: e.libraryGen, ProfileGeneration: e.profileGen}
	if result.Protocol == "" {
		result.Protocol = model.ProtocolUsenet
	}
	if e.compiled == nil {
		result.Reasons = []string{ProfileMissing}
		result.Matched = evaluate.MatchesMovie(e.engine, release.Title, e.target)
	} else {
		target := torrentEvaluationTarget(ctx, e.target, string(result.Protocol))
		d := e.compiled.Evaluate(ctx, evaluateRelease(id, indexerID, release), target, e.options)
		result.Matched = d.Matched
		result.Accepted = d.Verdict == evaluate.Accept
		result.Reasons = d.Reasons()
		result.Evaluation = e.record(d)
	}
	if !result.Matched && len(result.Reasons) > 0 {
		metrics.Default.ObserveUnmatchedRelease(result.Reasons[0])
	}
	if result.Protocol == model.ProtocolTorrent {
		result.Seed = seeding.PolicyFromAttributes(release.Attributes)
		if !e.torrentConfigured {
			acquisition.RejectTorrent(&result)
		}
	}
	return result
}

// searchVerdict is verdict for a search result, which also carries the NZB
// link; a usenet release without a trusted link cannot be grabbed.
func (e *movieEvaluation) searchVerdict(ctx context.Context, id, indexerID string, release acquisition.Release) model.Release {
	result := e.verdict(ctx, id, indexerID, release)
	if result.Protocol == model.ProtocolUsenet || e.torrentConfigured {
		result.NZBURL = release.Download
		if release.Download == "" {
			result.Accepted = false
			result.Reasons = append(result.Reasons, "untrusted_nzb_origin")
		}
	}
	return result
}

func evaluateRelease(id, indexerID string, release acquisition.Release) evaluate.Release {
	r := evaluate.Release{
		ID: id, Title: release.Title, IndexerID: indexerID, Protocol: string(release.Protocol),
		Size: release.Size, PublishedAt: release.PublishedAt, IndexerPriority: release.Priority,
		Seeders: attributeInt(release.Attributes, "seeders"), Leechers: -1,
	}
	if r.Protocol == "" {
		r.Protocol = string(model.ProtocolUsenet)
	}
	if r.Protocol == string(model.ProtocolTorrent) {
		r.InfoHash = normalInfoHash(release.Attributes["infohash"])
	}
	if peers := attributeInt(release.Attributes, "peers"); peers >= 0 && r.Seeders >= 0 {
		r.Leechers = max(peers-r.Seeders, 0)
	}
	managed.AnnounceRelease(&r, release.Attributes)
	return r
}

func attributeInt(attributes map[string]string, name string) int {
	value, err := strconv.Atoi(attributes[name])
	if err != nil || value < 0 {
		return -1
	}
	return value
}

func (e *movieEvaluation) record(d evaluate.Decision) *model.ReleaseEvaluation {
	record := &model.ReleaseEvaluation{
		Verdict: string(d.Verdict), Quality: d.Quality.Quality, Score: d.Score,
		Revision:  model.EvaluationRevision{Version: d.Quality.Revision.Version, Real: d.Quality.Revision.Real},
		ProfileID: e.profile.ID, ProfileName: e.profile.Name, ProfileVersion: e.profile.Version,
		Formats: make([]model.EvaluationFormat, 0, len(d.Formats)), Findings: make([]model.EvaluationFinding, 0, len(d.Findings)),
		RankKey: model.RankKey(d.Key),
	}
	for _, f := range d.Formats {
		record.Formats = append(record.Formats, model.EvaluationFormat{Name: f.Name, Score: f.Score})
	}
	for _, f := range d.Findings {
		record.Findings = append(record.Findings, model.EvaluationFinding{Stage: string(f.Stage), Code: string(f.Code), Outcome: string(f.Outcome), Params: f.Params})
	}
	return record
}

// rankedRelease is one stored release with its position in a search.
type rankedRelease struct {
	model.Release
	Rank   int
	LostTo string
	Key    rank.Name
}

// rankReleases orders accepted, evaluated releases by their stored rank keys
// (EVL-081, EVL-100); the rest follow in their stored order.
func rankReleases(releases []model.Release) []rankedRelease {
	var keys []rank.Key
	var accepted []int
	for i, r := range releases {
		if r.Accepted && r.Evaluation != nil {
			keys = append(keys, rank.Key(r.Evaluation.RankKey))
			accepted = append(accepted, i)
		}
	}
	out := make([]rankedRelease, 0, len(releases))
	for _, p := range rank.Order(keys, rank.MovieKeys) {
		out = append(out, rankedRelease{Release: releases[accepted[p.Index]], Rank: p.Rank, LostTo: p.LostTo, Key: p.Key})
	}
	for i, r := range releases {
		if !slices.Contains(accepted, i) {
			out = append(out, rankedRelease{Release: r})
		}
	}
	return out
}

// evaluationBody renders a stored evaluation for the API.
func evaluationBody(r rankedRelease) map[string]any {
	e := r.Evaluation
	findings := make([]map[string]any, 0, len(e.Findings))
	for _, f := range e.Findings {
		finding := map[string]any{"stage": f.Stage, "code": f.Code, "outcome": f.Outcome}
		if len(f.Params) > 0 {
			finding["params"] = f.Params
		}
		findings = append(findings, finding)
	}
	formats := make([]map[string]any, 0, len(e.Formats))
	for _, f := range e.Formats {
		formats = append(formats, map[string]any{"name": f.Name, "score": f.Score})
	}
	body := map[string]any{
		"verdict": e.Verdict, "quality": e.Quality, "score": e.Score, "formats": formats, "findings": findings,
		"revision":  map[string]any{"version": e.Revision.Version, "real": e.Revision.Real},
		"profileId": e.ProfileID, "profileName": e.ProfileName, "profileVersion": e.ProfileVersion,
	}
	if r.Rank > 0 {
		body["rank"] = r.Rank
	}
	if r.LostTo != "" {
		body["lostTo"] = map[string]any{"releaseId": r.LostTo, "key": string(r.Key)}
	}
	return body
}

// automaticWanted selects movies for automatic search: no file yet, or a
// file below the linked profile's cutoff (EVL-065). A movie whose slot has
// no profile is searched only while it has no file, as before profiles.
func automaticWanted(ctx context.Context, engine releaseparser.Engine, client *ent.Client, movie *store.Movie) (bool, error) {
	files, err := store.MovieFilesOf(ctx, client, movie.ID)
	found := len(files) > 0
	if err != nil || !found {
		return !found, err
	}
	e, err := loadMovieEvaluation(ctx, engine, client, movie, evaluate.Automatic)
	if err != nil || e.compiled == nil {
		return false, err
	}
	return e.compiled.Wanted(ctx, e.target), nil
}
