package evaluation

import (
	"context"
	"encoding/hex"
	"slices"
	"strconv"
	"strings"

	"github.com/gpdl49/bonnyread/internal/platform/metrics"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/cond"
	cfeval "github.com/gpdl49/bonnyread/internal/domain/evaluation/customformat"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/rank"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/customformat"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/customformatcondition"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/profilescore"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

const anyDomain = "*"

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
		conditions, err := FormatConditions(ctx, client, format.ID)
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
		ID: row.ID, Name: row.Name, Version: row.Version, Items: EvaluateItems(row.Items), Cutoff: row.Cutoff,
		UpgradesAllowed: row.UpgradesAllowed, MinFormatScore: row.MinCfScore, UpgradeUntilScore: row.UpgradeUntilScore,
		UpgradeScoreIncrement: row.UpgradeScoreIncrement, Language: row.Language, Scores: scores,
	}, formats, nil)
	// A format that fails to compile is disabled (EVL-048); the CRUD API
	// rejects such formats, so none are expected here.
	return compiled, err
}

func EvaluateRelease(id, indexerID string, release acquisition.Release) evaluate.Release {
	r := evaluate.Release{
		ID: id, Title: release.Title, IndexerID: indexerID, Protocol: string(release.Protocol),
		Size: release.Size, PublishedAt: release.PublishedAt, IndexerPriority: release.Priority,
		Seeders: attributeInt(release.Attributes, "seeders"), Leechers: attributeInt(release.Attributes, "leechers"),
		IndexerTags: release.IndexerTags, IndexerDefinition: release.IndexerDefinition, MultiLanguages: release.MultiLanguages,
		Languages: languageValues(release.Attributes["languages"]),
	}
	if r.Protocol == "" {
		r.Protocol = string(model.ProtocolUsenet)
	}
	if r.Protocol == string(model.ProtocolTorrent) {
		r.InfoHash = NormalInfoHash(release.Attributes["infohash"])
	}
	if len(r.Languages) == 0 {
		r.Languages = languageValues(release.Attributes["language"])
	}
	if peers := attributeInt(release.Attributes, "peers"); r.Leechers < 0 && peers >= 0 && r.Seeders >= 0 {
		r.Leechers = max(peers-r.Seeders, 0)
	}
	for _, provider := range []string{"imdb", "tmdb"} {
		for _, id := range acquisition.ReleaseIDs(release.Attributes, provider) {
			r.MovieExternalIDs = append(r.MovieExternalIDs, provider+":"+id)
		}
	}
	managed.AnnounceRelease(&r, release.Attributes)
	if r.Category == "" && len(release.Categories) == 1 {
		r.Category = strconv.Itoa(release.Categories[0])
	}
	return r
}

func attributeInt(attributes map[string]string, name string) int {
	value, err := strconv.Atoi(attributes[name])
	if err != nil || value < 0 {
		return -1
	}
	return value
}

func Record(profile *ent.QualityProfile, d evaluate.Decision) *model.ReleaseEvaluation {
	record := &model.ReleaseEvaluation{
		Verdict: string(d.Verdict), Quality: d.Quality.Quality, Score: d.Score,
		Revision:  model.EvaluationRevision{Version: d.Quality.Revision.Version, Real: d.Quality.Revision.Real},
		ProfileID: profile.ID, ProfileName: profile.Name, ProfileVersion: profile.Version,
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

// RankedRelease is one stored release with its position in a search.
type RankedRelease struct {
	model.Release
	Rank   int
	LostTo string
	Key    rank.Name
}

// RankReleases orders accepted, evaluated releases by their stored rank keys
// (EVL-081, EVL-100); the rest follow in their stored order.
func RankReleases(releases []model.Release) []RankedRelease {
	var keys []rank.Key
	var accepted []int
	for i, r := range releases {
		if r.Accepted && r.Evaluation != nil {
			keys = append(keys, rank.Key(r.Evaluation.RankKey))
			accepted = append(accepted, i)
		}
	}
	out := make([]RankedRelease, 0, len(releases))
	for _, p := range rank.Order(keys, rank.MovieKeys) {
		out = append(out, RankedRelease{Release: releases[accepted[p.Index]], Rank: p.Rank, LostTo: p.LostTo, Key: p.Key})
	}
	for i, r := range releases {
		if !slices.Contains(accepted, i) {
			out = append(out, RankedRelease{Release: r})
		}
	}
	return out
}

// ProfileMissing is a Bonnyread reason code (additive under EVL-111): the
// movie's slot is linked to no quality profile, so nothing is accepted.
const ProfileMissing = "ProfileMissing"

// DomainConditions returns a stored format's conditions for one domain;
// rows scoped to another domain are ignored (PRF-083).
func DomainConditions(ctx context.Context, client *ent.Client, format int64, domain string) ([]cond.Condition, error) {
	rows, err := FormatConditions(ctx, client, format)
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

func EvaluateItems(items []model.QualityProfileItem) []evaluate.Item {
	out := make([]evaluate.Item, 0, len(items))
	for _, item := range items {
		out = append(out, evaluate.Item{Name: item.Name, Qualities: item.Qualities, Allowed: item.Allowed})
	}
	return out
}

func FormatConditions(ctx context.Context, client *ent.Client, format int64) ([]*ent.CustomFormatCondition, error) {
	return client.CustomFormatCondition.Query().Where(customformatcondition.CustomFormatIDEQ(format)).
		Order(ent.Asc(customformatcondition.FieldPosition)).All(ctx)
}

// NormalInfoHash returns a v1 info hash in lower-case hex, or "" when value
// is not one.
func NormalInfoHash(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if len(value) != 40 {
		return ""
	}
	if _, err := hex.DecodeString(value); err != nil {
		return ""
	}
	return value
}

// NewRelease starts the stored record with the effective protocol and generations.
func NewRelease(id string, release acquisition.Release, libraryGen, profileGen int64) model.Release {
	result := model.Release{ID: id, Title: release.Title, Protocol: release.Protocol, Reasons: []string{},
		SizeBytes: release.Size, LibraryGeneration: libraryGen, ProfileGeneration: profileGen}
	if result.Protocol == "" {
		result.Protocol = model.ProtocolUsenet
	}
	return result
}

// ApplyVerdict copies the evaluation outcome into the durable release record.
func ApplyVerdict(result *model.Release, profile *ent.QualityProfile, decision evaluate.Decision) {
	result.Matched = decision.Matched
	result.Accepted = decision.Verdict == evaluate.Accept
	result.Reasons = decision.Reasons()
	result.Evaluation = Record(profile, decision)
}

func ObserveUnmatched(result model.Release) {
	if !result.Matched && len(result.Reasons) > 0 {
		metrics.Default.ObserveUnmatchedRelease(result.Reasons[0])
	}
}
