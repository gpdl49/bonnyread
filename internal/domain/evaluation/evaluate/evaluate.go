// Package evaluate runs the video decision pipeline of 04-evaluation §2 for
// one release against one slot target: intake, parse, match, facts and item
// gates, then stage 5a (profile gates), 5b (incumbents and upgrade) and the
// rank key. It is pure: profiles, incumbents and the blocklist arrive in the
// caller's snapshot, and nothing here reads the database (EVL-002).
//
// Compiled.Timing handles stage 5c and SelectTV handles TV combination
// selection at stage 6. The caller manages persisted holds and commit.
//
// Outstanding: availability holds.
package evaluate

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/cond"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/customformat"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/facts"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/quality"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/rank"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/titlekey"
	"github.com/gpdl49/bonnyread/internal/platform/metrics/series"
)

// Mode is the evaluation context.
type Mode string

const (
	// Interactive is a user's search: explain mode, monitoring ignored.
	Interactive Mode = "interactive"
	// Automatic is a scheduled search for wanted movies.
	Automatic Mode = "automatic"
	// RSS is feed evaluation: not a targeted search (EVL-070).
	RSS Mode = "rss"
)

// Release is the part of an acquisition Release (ACQ-060) evaluation reads.
type Release struct {
	// ID identifies the release within the indexer; the blocklist and the
	// rank tie-break use it.
	ID               string
	MovieExternalIDs []string
	Title            string
	IndexerID        string
	Protocol         string // usenet or torrent
	Size             int64  // bytes; 0 when unknown
	// InfoHash is a torrent's lower-case hex v1 info hash, "" when the
	// indexer did not report it; the blocklist matches on it (DLD-090).
	InfoHash        string
	PublishedAt     time.Time
	IndexerPriority int
	IndexerFlags    cond.Known[cond.IndexerFlags]
	Seeders         int // -1 when unknown
	Leechers        int // -1 when unknown
	// Languages are indexer-declared languages; nil when not declared.
	Languages         []string
	MultiLanguages    []string
	IndexerTags       []string
	IndexerDefinition string
	// Announce metadata (ACQ-060), mainly from IRC announces; empty when
	// the source did not provide it.
	Uploader     string
	Category     string
	AnnounceType string // new, checked, promo, promo_gp, resurrected
	Origin       string // P2P, SCENE, O-SCENE, INTERNAL
	TrackerTags  []string
	Scene        cond.Known[bool]
}

// IncumbentKind distinguishes a present file from a non-terminal grab
// (EVL-061).
type IncumbentKind string

const (
	File     IncumbentKind = "File"
	InFlight IncumbentKind = "InFlight"
)

// Incumbent is one holder of the movie slot (EVL-061).
type Incumbent struct {
	Kind IncumbentKind
	// ID is the media file or download id, for explanations.
	ID      string
	Name    string // the release title or file name the facts come from
	Quality QualityModel
	Group   string
	AddedAt time.Time // zero when not known
	Facts   cond.Facts
	// NamedSource distinguishes a TV source token from a parser default.
	NamedSource bool
	LinkedSlots []int64
}

// NewIncumbent parses name into an incumbent. The first slice keeps no
// stored facts digest on MediaFile (EVL-061), so the facts are recomputed
// from the imported release title or the file name.
func NewIncumbent(engine releaseparser.Engine, mediaKind string, kind IncumbentKind, id, name string, addedAt time.Time, item facts.Item) Incumbent {
	incumbent := Incumbent{Kind: kind, ID: id, Name: name, AddedAt: addedAt,
		Quality: QualityModel{Quality: quality.Unknown, Revision: Revision{Version: 1}}}
	incumbent.Facts.Title = name
	var attrs releaseparser.MovieAttributes
	if mediaKind == "tv" {
		parsed, err := engine.ParseTVRelease(name)
		if err != nil {
			return incumbent
		}
		incumbent.Facts = facts.FromTV(name, parsed, cond.Facts{}, item)
		incumbent.NamedSource = parsed.NamedSource
		attrs = parsed.Attributes
	} else {
		parsed, err := engine.ParseMovie(name)
		if err != nil {
			return incumbent
		}
		incumbent.Facts = facts.FromMovie(name, parsed, cond.Facts{}, item)
		attrs = parsed.Attributes
	}
	incumbent.Quality = qualityModel(attrs)
	incumbent.Group = attrs.Group
	return incumbent
}

// Block is a blocklist hit (EVL-058).
type Block struct {
	ID     int64
	Reason string
}

// Target is one video slot with its snapshot state.
type Target struct {
	Delay            *DelayPolicy
	RuntimeMinutes   int
	SizeDefinitions  map[string]SizeDefinition
	FreeSpace        []Space
	MinimumFreeBytes int64
	MovieTitle       string
	MovieYear        int
	MovieAliases     []string
	MovieExternalIDs []string
	Item             facts.Item
	Monitored        bool
	Incumbents       []Incumbent
	// PartialFileCoverage means a single-item release covers only part of an incumbent file (EVL-066).
	PartialFileCoverage bool
	// Blocklisted looks up the release identity; nil means no blocklist.
	Blocklisted func(Release) (Block, bool)
	// Imported reports whether the same release identity was already
	// imported for the slot (AlreadyImported); nil means never.
	Imported func(Release) bool
	// Episode selects a standard TV episode slot. A nil Episode selects a movie.
	Episode *EpisodeTarget
	// Season selects the multi-episode and full season releases of one
	// standard season. Its episodes carry their own monitoring and
	// incumbents, so Monitored and Incumbents are ignored, and
	// RuntimeMinutes is per episode. Episode and Season are exclusive.
	Season *SeasonTarget
}

// Options configure one evaluation.
type Options struct {
	Mode    Mode
	Explain bool // add pass findings (EVL-098)
	Propers Propers
	// PreferTorrent is the delay policy's preferred protocol; Usenet is
	// preferred when no delay profile exists.
	PreferTorrent      bool
	PreferIndexerFlags bool
	// Anime uses Sonarr's anime tie-break for the matched TV Title.
	Anime bool
	Now   time.Time
}

// Verdict is a decision's verdict.
type Verdict string

const (
	Accept Verdict = "accept"
	Reject Verdict = "reject"
)

// FormatScore is a matched custom format and the slot's score for it.
type FormatScore struct {
	Name  string `json:"name"`
	Score int    `json:"score"`
}

// Decision is a candidate's verdict with its findings and rank key.
type Decision struct {
	Languages        []string `json:"-"`
	OriginalLanguage string   `json:"-"`
	// ReleaseID is available even for releases rejected before ranking.
	ReleaseID string
	Matched   bool
	Verdict   Verdict
	Findings  []Finding
	Quality   QualityModel
	Group     string
	Score     int
	Formats   []FormatScore
	Key       rank.Key
	// Until is when a Deferred decision becomes releasable (EVL-075).
	Until time.Time
	// Season and Episodes identify the full payload of a matched TV release.
	// FullSeason marks a season pack. Gain is the subset that fills or
	// upgrades a slot (EVL-071, EVL-072).
	Season       int
	Episodes     []int
	FullSeason   bool
	Gain         []int
	GainRefusals map[int]Code `json:"-"`
	// SelectionFallback records that the component exhausted its exact search budget.
	SelectionFallback bool
}

// Reasons returns the codes of the non-pass findings; for an accepted
// release, its gain code (Fill or Upgrade) followed by any non-blocking
// unknown codes.
func (d Decision) Reasons() []string {
	var reasons []string
	for _, f := range d.Findings {
		if f.Outcome != Pass || (d.Verdict == Accept && (f.Code == Fill || f.Code == Upgrade)) {
			if !slices.Contains(reasons, string(f.Code)) {
				reasons = append(reasons, string(f.Code))
			}
		}
	}
	if reasons == nil {
		reasons = []string{}
	}
	return reasons
}

type run struct {
	c        *Compiled
	opt      Options
	findings []Finding
	rejected bool
}

func (r *run) add(stage Stage, code Code, outcome Outcome, params map[string]any) {
	// The gain finding is kept on the hot path: it is the accepted
	// candidate's reason.
	if outcome == Pass && !r.opt.Explain && code != Fill && code != Upgrade {
		return
	}
	if outcome == Fail {
		r.rejected = true
	}
	r.findings = append(r.findings, Finding{Stage: stage, Code: code, Outcome: outcome, Params: params})
}

func (r *run) check(stage Stage, code Code, failed bool, params map[string]any) {
	outcome := Pass
	if failed {
		outcome = Fail
	}
	r.add(stage, code, outcome, params)
}

func (r *run) decision(d Decision) Decision {
	d.Findings = r.findings
	d.Verdict = Accept
	if r.rejected {
		d.Verdict = Reject
	}
	return d
}

func qualityModel(attrs releaseparser.MovieAttributes) QualityModel {
	return QualityModel{
		Quality:  quality.Derive(attrs.Source, attrs.Resolution, attrs.Modifier),
		Revision: Revision{Version: attrs.Revision.Version, Real: attrs.Revision.Real, IsRepack: attrs.Revision.IsRepack},
	}
}

// Evaluate runs the pipeline. Releases rejected in stages 0 to 2 get only
// those findings (EVL-097). Every later check runs and is reported.
func (c *Compiled) Evaluate(ctx context.Context, release Release, target Target, opt Options) Decision {
	if opt.Now.IsZero() {
		opt.Now = time.Now()
	}
	if opt.Propers == "" {
		opt.Propers = PreferAndUpgrade
	}
	started := time.Now()
	defer func() { series.EvaluationStage(series.StageTotal, time.Since(started)) }()
	r := &run{c: c, opt: opt}
	d := Decision{ReleaseID: release.ID, Quality: QualityModel{Quality: quality.Unknown}}

	var parsed releaseparser.MovieRelease
	var parsedTV releaseparser.TVReleaseFacts
	var season covered
	runtime := target.RuntimeMinutes
	switch {
	case target.Episode != nil && target.Season != nil:
		r.add(StageMatch, r.matchCode(), Fail, map[string]any{"reason": "ambiguous_target"})
	case target.Season != nil:
		parsedTV, season = r.matchSeason(release.Title, *target.Season)
		d.Season, d.Episodes, d.FullSeason = target.Season.Season, season.numbers(), season.full
		runtime *= len(season.episodes)
	case target.Episode != nil:
		parsedTV = r.matchEpisode(release.Title, *target.Episode)
		d.Season, d.Episodes = target.Episode.Season, []int{target.Episode.Episode}
	default:
		parsed = r.matchMovie(release, target)
	}
	series.EvaluationStage(series.StageMatch, time.Since(started))
	if r.rejected {
		d.Season, d.Episodes, d.FullSeason = 0, nil, false
		return r.decision(d)
	}

	d.Matched = true

	// Stage 3: facts and item gates.
	var base cond.Facts
	ApplyReleaseFacts(&base, release, opt.Now)
	if release.MultiLanguages != nil {
		target.Item.MultiLanguages = release.MultiLanguages
	}
	if len(release.Languages) == 0 {
		var titles []string
		if target.Episode != nil {
			titles = []string{target.Episode.Title}
		}
		for _, episode := range season.episodes {
			titles = append(titles, episode.Title)
		}
		parsedTV.Attributes.Languages = facts.ExcludeEpisodeTitleLanguages(c.engine, release.Title, parsedTV.Attributes.Languages, titles)
	}
	var f cond.Facts
	var attrs releaseparser.MovieAttributes
	switch {
	case target.Episode != nil:
		f = facts.FromTV(release.Title, parsedTV, base, target.Item)
		attrs = parsedTV.Attributes
		f.ReleaseType = cond.Is("single_episode")
		f.Season = cond.Is(target.Episode.Season)
		f.Episode = cond.Is(target.Episode.Episode)
	case target.Season != nil:
		f = facts.FromTV(release.Title, parsedTV, base, target.Item)
		attrs = parsedTV.Attributes
		f.ReleaseType = cond.Is("multi_episode")
		if season.full {
			f.ReleaseType = cond.Is("season_pack")
		}
		f.Season = cond.Is(target.Season.Season)
		f.Episode = cond.Known[int]{}
	default:
		f = facts.FromMovie(release.Title, parsed, base, target.Item)
		attrs = parsed.Attributes
	}
	d.Quality, d.Group = qualityModel(attrs), attrs.Group
	d.Languages, d.OriginalLanguage = f.Languages.Value, f.OriginalLanguage.Value

	if target.Blocklisted != nil {
		block, hit := target.Blocklisted(release)
		var params map[string]any
		if hit {
			params = map[string]any{"blocklistId": block.ID, "reason": block.Reason}
		}
		r.check(StageItem, Blocklisted, hit, params)
	}
	if target.Season != nil {
		r.seasonGates(*target.Season, season)
	} else if opt.Mode != Interactive {
		r.check(StageItem, NotMonitored, !target.Monitored, nil)
	}
	if target.Imported != nil {
		r.check(StageItem, AlreadyImported, target.Imported(release), nil)
	}

	// Stage 5a: profile gates. The CF match set is computed once (EVL-053).
	r.add(StageProfile, QualityFamilyMismatch, Pass, map[string]any{"family": string(quality.Video)})
	r.check(StageProfile, QualityNotAllowed, !c.Allowed(d.Quality.Quality), map[string]any{"quality": d.Quality.Quality})
	r.check(StageProfile, RawDisk, d.Quality.Quality == "BR-DISK" && !c.Allowed("BR-DISK"), nil)
	c.languageGate(r, f)
	scoring := time.Now()
	d.Score, d.Formats = c.score(ctx, &f)
	series.EvaluationStage(series.StageCF, time.Since(scoring))
	params := map[string]any{"score": d.Score, "minimum": c.MinFormatScore}
	if dominant := dominantNegative(d.Formats); dominant != "" && d.Score < c.MinFormatScore {
		params["format"] = dominant
	}
	r.check(StageProfile, CFBelowMinimum, d.Score < c.MinFormatScore, params)
	preferredSize := c.sizeGate(r, release.Size, target.SizeDefinitions, runtime, d.Quality.Quality)
	r.spaceGate(target.FreeSpace, release.Size, target.MinimumFreeBytes)

	// Stage 5b: the candidate must beat every holder (EVL-063).
	if target.PartialFileCoverage {
		r.add(StageIncumbent, SameItems, Fail, nil)
	}
	if target.Season != nil {
		if gain := c.seasonIncumbents(ctx, r, &d, *target.Season, season, opt); !r.rejected {
			d.Gain = gain
		}
	} else {
		c.incumbents(ctx, r, d, target, opt)
		if target.Episode != nil && !r.rejected {
			d.Gain = slices.Clone(d.Episodes)
		}
	}

	revision := d.Quality.Revision
	if opt.Propers == DoNotPrefer {
		revision = Revision{}
	}
	var firstEpisode, indexerFlagScore int
	if len(d.Episodes) > 0 {
		firstEpisode = d.Episodes[0]
	}
	if opt.PreferIndexerFlags && release.IndexerFlags.Known {
		indexerFlagScore = release.IndexerFlags.Value.RankScore()
	}
	d.Key = rank.Build(rank.Release{
		FullSeason: d.FullSeason, EpisodeCount: len(d.Episodes), FirstEpisode: firstEpisode,
		Anime: opt.Anime, IndexerFlagScore: indexerFlagScore,
		ID: release.ID, Torrent: release.Protocol == "torrent", PreferTorrent: opt.PreferTorrent,
		IndexerPriority: release.IndexerPriority, Seeders: release.Seeders, Leechers: release.Leechers,
		PublishedAt: release.PublishedAt, Size: release.Size, PreferredSize: preferredSize,
	}, c.QualityIndex(d.Quality.Quality), revision.Real, revision.Version, d.Score, opt.Now)
	return r.decision(d)
}

func (r *run) matchMovie(release Release, target Target) releaseparser.MovieRelease {
	parsed, err := timedParse(r.c.engine, release.Title)
	if err != nil {
		r.unparseable("movie")
		return releaseparser.MovieRelease{}
	}
	r.intake(parsed.Attributes)
	if r.rejected {
		return releaseparser.MovieRelease{}
	}
	if parsed.Title == "" || parsed.Year == 0 {
		r.unparseable("movie")
		return releaseparser.MovieRelease{}
	}

	r.check(StageMatch, NotWantedKind, parsed.Attributes.Episodic, map[string]any{"kind": "movie"})
	if !r.rejected {
		matched := movieIdentityMatches(parsed, release.MovieExternalIDs, target)
		r.check(StageMatch, r.matchCode(), !matched, map[string]any{"title": parsed.Title, "year": parsed.Year})
	}
	return parsed
}

func (r *run) unparseable(kind string) {
	r.add(StageParse, Unparseable, Fail, map[string]any{"kinds": []string{kind}})
}

func (r *run) intake(attrs releaseparser.MovieAttributes) {
	r.check(StageIntake, Obfuscated, attrs.Obfuscated, nil)
	r.check(StageIntake, Sample, attrs.Extra, nil)
}

func (r *run) matchCode() Code {
	if r.opt.Mode == RSS {
		return UnknownTitle
	}
	return SearchMismatch
}

// languageGate is the PCD profile language gate (EVL-054). A release whose
// language is not known, or an "original" gate without a known original
// language, is reported Unknown and does not block: Radarr substitutes the
// movie's original language, which the first slice does not store.
func (c *Compiled) languageGate(r *run, f cond.Facts) {
	wanted := strings.ToLower(strings.TrimSpace(c.Language))
	if wanted == "" || wanted == "any" {
		r.add(StageProfile, LanguageNotWanted, Pass, map[string]any{"wanted": "any"})
		return
	}
	if wanted == "original" {
		if !f.OriginalLanguage.Known || f.OriginalLanguage.Value == "" {
			r.add(StageProfile, LanguageNotWanted, UnknownState, map[string]any{"wanted": "original", "fact": "original_language"})
			return
		}
		wanted = strings.ToLower(f.OriginalLanguage.Value)
	}
	languages := f.Languages.Value
	if !f.Languages.Known || len(languages) == 0 || (len(languages) == 1 && languages[0] == "Unknown") {
		r.add(StageProfile, LanguageNotWanted, UnknownState, map[string]any{"wanted": wanted, "fact": "languages"})
		return
	}
	found := slices.ContainsFunc(languages, func(l string) bool { return strings.EqualFold(l, wanted) })
	r.check(StageProfile, LanguageNotWanted, !found, map[string]any{"wanted": wanted, "got": languages})
}

func (c *Compiled) score(ctx context.Context, f *cond.Facts) (int, []FormatScore) {
	if c.formats == nil {
		return 0, []FormatScore{}
	}
	result := c.formats.Evaluate(ctx, cond.NewInput(f), false)
	formats := make([]FormatScore, 0, len(result.Matched))
	for _, name := range result.Matched {
		formats = append(formats, FormatScore{Name: name, Score: c.Scores[name]})
	}
	return customformat.Score(result, c.Scores), formats
}

func dominantNegative(formats []FormatScore) string {
	name, lowest := "", 0
	for _, f := range formats {
		if f.Score < lowest {
			name, lowest = f.Name, f.Score
		}
	}
	return name
}

func (c *Compiled) incumbents(ctx context.Context, r *run, d Decision, target Target, opt Options) {
	if len(target.Incumbents) == 0 {
		r.add(StageIncumbent, Fill, Pass, nil)
		return
	}
	failed := false
	for _, holder := range target.Incumbents {
		if code, params := c.beat(ctx, holder, d, opt); code != "" {
			failed = true
			r.add(StageIncumbent, code, Fail, params)
		}
	}
	if !failed {
		r.add(StageIncumbent, Upgrade, Pass, map[string]any{"incumbents": len(target.Incumbents)})
	}
}

// beat compares the candidate with one holder (EVL-063). It returns the
// rejection code, empty when the candidate wins, and the finding params.
func (c *Compiled) beat(ctx context.Context, holder Incumbent, d Decision, opt Options) (Code, map[string]any) {
	facts := holder.Facts
	holderScore, _ := c.score(ctx, &facts)
	params := map[string]any{
		"incumbent": string(holder.Kind), "id": holder.ID, "quality": holder.Quality.Quality,
		"score": holderScore, "candidateScore": d.Score,
	}
	if !c.CutoffNotMet(holder.Quality, holderScore, &d.Quality) {
		return CutoffMet, params
	}
	if code := c.Upgrade(holder.Quality, holderScore, d.Quality, d.Score, opt.Propers); code != "" {
		return code, params
	}
	if holder.Kind == File {
		if code := c.propers(holder, d, opt); code != "" {
			return code, params
		}
	}
	return "", params
}

// propers applies the repack same-group rule (EVL-069) and the proper rules
// (EVL-070) to a revision upgrade of a file.
func (c *Compiled) propers(file Incumbent, d Decision, opt Options) Code {
	if opt.Propers == DoNotPrefer || !IsRevisionUpgrade(file.Quality, d.Quality) {
		return ""
	}
	if opt.Propers == DoNotUpgrade {
		return PropersDisabled
	}
	if d.Quality.Revision.IsRepack {
		switch {
		case strings.TrimSpace(file.Group) == "" || strings.TrimSpace(d.Group) == "":
			return RepackGroupUnknown
		case !strings.EqualFold(file.Group, d.Group):
			return RepackGroupMismatch
		}
	}
	if opt.Mode == RSS && !file.AddedAt.IsZero() && file.AddedAt.Before(opt.Now.AddDate(0, 0, -7)) {
		return ProperForOldFile
	}
	return ""
}

// MatchesMovie applies the same match predicate when a slot has no profile.
func MatchesMovie(engine releaseparser.Engine, title string, target Target) bool {
	parsed, err := engine.ParseMovie(title)
	return err == nil && !parsed.Attributes.Obfuscated && !parsed.Attributes.Extra && !parsed.Attributes.Episodic &&
		movieIdentityMatches(parsed, nil, target)
}

func movieIdentityMatches(parsed releaseparser.MovieRelease, reported []string, target Target) bool {
	if parsed.Title == "" || parsed.Year == 0 || parsed.Year != target.MovieYear {
		return false
	}
	name := titlekey.Key(parsed.Title)
	if name != "" && (name == titlekey.Key(target.MovieTitle) || slices.ContainsFunc(target.MovieAliases, func(alias string) bool {
		return titlekey.Key(alias) == name
	})) {
		return true
	}
	for _, id := range target.MovieExternalIDs {
		provider, value, _ := strings.Cut(id, ":")
		value = releaseparser.NormalizeExternalID(provider, value)
		if value == "" {
			continue
		}
		if slices.Contains(reported, provider+":"+value) ||
			provider == "imdb" && value == releaseparser.NormalizeExternalID(provider, parsed.IMDbID) ||
			provider == "tmdb" && value == strconv.Itoa(parsed.TMDbID) {
			return true
		}
	}
	return false
}

// ApplyReleaseFacts supplies the same advertised observations for an offer
// and for an incumbent backed by a stored download.
func ApplyReleaseFacts(base *cond.Facts, release Release, now time.Time) {
	base.IndexerFlags = release.IndexerFlags
	base.Scene = release.Scene
	if release.Protocol != "" {
		base.Protocol = cond.Is(release.Protocol)
	}
	if release.IndexerID != "" {
		base.IndexerID = cond.Is(release.IndexerID)
	}
	if release.IndexerTags != nil {
		base.IndexerTags = cond.Is(release.IndexerTags)
	}
	if release.IndexerDefinition != "" {
		base.IndexerDefinition = cond.Is(release.IndexerDefinition)
	}
	if release.Size > 0 {
		base.Size = cond.Is(release.Size)
	}
	if release.Seeders >= 0 {
		base.Seeders = cond.Is(release.Seeders)
	}
	if release.Leechers >= 0 {
		base.Leechers = cond.Is(release.Leechers)
	}
	if release.Languages != nil {
		base.Languages = cond.Is(release.Languages)
	}
	if !release.PublishedAt.IsZero() {
		base.Age = cond.Is(now.Sub(release.PublishedAt))
	}
	announceFacts(base, release)
}

// announceFacts copies announce metadata into the condition facts; absent
// values stay Unknown (EVL-030).
func announceFacts(base *cond.Facts, release Release) {
	for _, field := range []struct {
		value string
		out   *cond.Known[string]
	}{{release.Uploader, &base.Uploader}, {release.Category, &base.Category},
		{release.AnnounceType, &base.AnnounceType}, {release.Origin, &base.Origin}} {
		if field.value != "" {
			*field.out = cond.Is(field.value)
		}
	}
	if release.TrackerTags != nil {
		base.TrackerTags = cond.Is(release.TrackerTags)
	}
}

// timedParse parses a release title and records the parse stage time
// (EVL-105).
func timedParse(engine releaseparser.Engine, title string) (releaseparser.MovieRelease, error) {
	started := time.Now()
	parsed, err := engine.ParseMovie(title)
	series.EvaluationStage(series.StageParse, time.Since(started))
	return parsed, err
}

func timedTVParse(engine releaseparser.Engine, title string) (releaseparser.TVReleaseFacts, error) {
	started := time.Now()
	parsed, err := engine.ParseTVRelease(title)
	series.EvaluationStage(series.StageParse, time.Since(started))
	return parsed, err
}
