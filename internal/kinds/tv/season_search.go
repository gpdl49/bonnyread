package tv

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation"

	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/titlekey"
	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexer"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// SearchSeason previews recommendations for one catalog season in one
// TitleSlot. It uses normal indexer quota and capability accounting. Candidates
// and selection findings are returned in memory, without download URLs.
func (s *Search) SearchSeason(ctx context.Context, titleSlotID, seasonID int64, rootID string) (evaluation.SeasonSearchResult, error) {
	catalog := s.db.Catalog
	snapshot, err := s.loadSeasonEvaluation(ctx, catalog, titleSlotID, seasonID, s.clock())
	if err != nil {
		return evaluation.SeasonSearchResult{}, err
	}
	if snapshot.rootID != rootID {
		return evaluation.SeasonSearchResult{}, SeasonSearchNotFound()
	}
	indexers, err := catalog.Indexer.Query().Where(indexer.DriverEQ(indexer.DriverNewznab),
		indexer.EnableInteractiveSearchEQ(true)).WithState().Order(indexer.ByID()).All(ctx)
	if err != nil {
		return evaluation.SeasonSearchResult{}, err
	}
	result := evaluation.SeasonSearchResult{Indexers: make([]evaluation.SeasonIndexerResult, len(indexers))}
	var workers sync.WaitGroup
	for i, row := range indexers {
		workers.Go(func() {
			probe, cancel := context.WithTimeout(ctx, 24*time.Second)
			defer cancel()
			result.Indexers[i] = s.searchTVSeasonIndexer(probe, row, snapshot)
		})
	}
	workers.Wait()
	if err := ctx.Err(); err != nil {
		return evaluation.SeasonSearchResult{}, err
	}
	var batch []evaluate.Decision
	for _, upstream := range result.Indexers {
		for _, candidate := range upstream.Candidates {
			batch = append(batch, candidate.Decision)
		}
	}
	// The existing TV path has no persisted season holds. Active TV downloads
	// are evaluated as incumbents in the snapshot.
	result.Selection = evaluate.SelectTV(batch, nil, 0)
	return result, nil
}

func (s *Search) searchTVSeasonIndexer(ctx context.Context, row *ent.Indexer, snapshot *SeasonEvaluation) evaluation.SeasonIndexerResult {
	const purpose = "interactive"
	result := evaluation.SeasonIndexerResult{IndexerID: row.ID}
	if len(acquisition.TVCategories(row)) == 0 {
		result.Outcome = acquisition.Outcome{Outcome: "skipped", Reason: "facet_or_scope_disabled"}
		return result
	}
	if state := row.Edges.State; state != nil && managed.IndexerFacetBlocked(state.Facets["search"], time.Now()) {
		facet := state.Facets["search"]
		result.Outcome = acquisition.Outcome{Outcome: "skipped", Reason: "facet_unavailable", Class: facet.Class, RetryAt: facet.Until}
		return result
	}
	caps, err := s.managed.IndexerCaps(ctx, row, purpose, false)
	if err != nil {
		result.Outcome = managed.IndexerOutcome(err, 0)
		return result
	}
	categories := acquisition.ExpandCategories(acquisition.TVCategories(row), caps)
	queries := SeasonQueries(snapshot.Target.Season, snapshot.tvdbID, caps, row.SearchParameters)
	if len(queries) == 0 {
		result.Outcome = acquisition.Outcome{Outcome: "skipped", Reason: "unsupported_tv_search"}
		return result
	}
	client, err := s.managed.OutboundIndexer(ctx, row, purpose)
	if err != nil {
		result.Outcome = managed.IndexerOutcome(err, 0)
		return result
	}
	defer client.CloseIdleConnections()

	seen := map[string]bool{}
	categoryIDs := make([]string, len(categories))
	for i, id := range categories {
		categoryIDs[i] = strconv.Itoa(id)
	}
	for _, query := range queries {
		query.Set("cat", strings.Join(categoryIDs, ","))
		releases, _, err := s.managed.IndexerPages(ctx, row, client, purpose, caps, query, categories, nil)
		matched := false
		for _, release := range releases {
			if len(result.Candidates) == managed.MaxIndexerResults {
				break
			}
			if seen[release.Key] {
				continue
			}
			seen[release.Key] = true
			decision := snapshot.Evaluate(ctx, row, release)
			matched = matched || decision.Matched
			candidate := evaluation.SeasonCandidate{Title: release.Title, Decision: decision}
			if offer := snapshot.PackOffer(decision); offer != nil {
				offer.PublishedAt = release.PublishedAt
				offer.Seeders = release.Attributes["seeders"]
				offer.Peers = release.Attributes["peers"]
				candidate.PackRelease = &model.Release{ID: decision.ReleaseID, Title: release.Title, SizeBytes: release.Size,
					Protocol: release.Protocol, NZBURL: release.Download, Accepted: true, Metadata: evaluation.ReleaseMetadata(managed.WithEvaluationIndexer(release, row), decision), ProfileGeneration: snapshot.profileGen, TVPack: offer}
			}
			result.Candidates = append(result.Candidates, candidate)
		}
		result.Outcome = managed.IndexerOutcome(err, len(result.Candidates))
		if err != nil || matched || len(result.Candidates) == managed.MaxIndexerResults {
			break
		}
	}
	return result
}

// SeasonQueries tries the supported TVDB/season pair before a scoped title
// query. A season request omits ep entirely, including in the text fallback.
func SeasonQueries(season *evaluate.SeasonTarget, tvdbID int64, caps acquisition.Caps, overrides map[string][]string) []url.Values {
	params := func(mode string) []string {
		if values, ok := overrides[mode]; ok {
			return values
		}
		return caps.Modes[mode]
	}
	tvParams := params("tv")
	structured := slices.Contains(tvParams, "season")
	tvText := slices.Contains(tvParams, "q")
	number := strconv.Itoa(season.Season)
	var queries []url.Values
	if structured && slices.Contains(tvParams, "tvdbid") {
		queries = append(queries, url.Values{"t": {"tvsearch"}, "tvdbid": {strconv.FormatInt(tvdbID, 10)}, "season": {number}})
	}
	text := fmt.Sprintf("%s S%02d", titlekey.SearchText(season.SeriesTitle), season.Season)
	switch {
	case structured && tvText:
		queries = append(queries, url.Values{"t": {"tvsearch"}, "season": {number}, "q": {titlekey.SearchText(season.SeriesTitle)}})
	case slices.Contains(params("search"), "q"):
		queries = append(queries, url.Values{"t": {"search"}, "q": {text}})
	case tvText:
		queries = append(queries, url.Values{"t": {"tvsearch"}, "q": {text}})
	}
	return queries
}

// TVTorrentPackUnsupported is recorded for torrent releases covering a
// season or multiple episodes. Single torrent episodes have a submit path.
const TVTorrentPackUnsupported = "TorrentPackUnsupported"

func (snapshot *SeasonEvaluation) Evaluate(ctx context.Context, row *ent.Indexer, release acquisition.Release) evaluate.Decision {
	id := managed.ManagedResultID(row.ID, release.Key)
	if rawID := release.Attributes["tvdbid"]; rawID != "" {
		value, err := strconv.ParseInt(rawID, 10, 64)
		if err != nil || !slices.Contains(snapshot.providerIDs, strconv.FormatInt(value, 10)) {
			return evaluate.Decision{ReleaseID: id, Verdict: evaluate.Reject, Findings: []evaluate.Finding{{
				Stage: evaluate.StageMatch, Code: evaluate.SearchMismatch, Outcome: evaluate.Fail,
				Params: map[string]any{"reason": "series_tvdb_id"},
			}}}
		}
	}
	season := snapshot.Target.Season
	target, matchErr := snapshot.releaseTarget(release.Title)
	if matchErr != nil {
		return evaluate.Decision{ReleaseID: id, Verdict: evaluate.Reject, Matched: errors.Is(matchErr, ErrDailyAmbiguous),
			Findings: []evaluate.Finding{{Stage: evaluate.StageMatch, Code: evaluate.SearchMismatch, Outcome: evaluate.Fail,
				Params: map[string]any{"reason": matchErr.Error()}}}}
	}
	input := evaluation.EvaluateRelease(id, row.ID, managed.WithEvaluationIndexer(release, row))
	decision := snapshot.compiled.Evaluate(ctx, input, target, snapshot.options)
	if snapshot.options.Mode == evaluate.Interactive {
		decision = snapshot.compiled.Timing(decision, input, target, target.Delay, snapshot.options.Now, snapshot.options)
	}
	if decision.Verdict != evaluate.Accept {
		return decision
	}
	if decision.FullSeason || len(decision.Episodes) > 1 {
		hasFile := func(number int) bool {
			episode := season.Episodes[snapshot.ByNumber[number]]
			return slices.ContainsFunc(episode.Incumbents, func(holder evaluate.Incumbent) bool {
				return holder.Kind == evaluate.File
			})
		}
		if season.DropUnavailable {
			decision.Gain = slices.DeleteFunc(slices.Clone(decision.Gain), hasFile)
			if len(decision.Gain) == 0 {
				rejectTVSeasonCandidate(&decision, tvcatalog.TVPackCoveredGain, nil)
				return decision
			}
		}
		if tvcatalog.CheckTVPackGain(decision.Gain, hasFile) != nil {
			rejectTVSeasonCandidate(&decision, tvcatalog.TVPackCoveredGain, nil)
			return decision
		}
	}
	var outside, unaired []int
	for _, number := range decision.Episodes {
		episode := season.Episodes[snapshot.ByNumber[number]]
		if !episode.Monitored {
			outside = append(outside, number)
		}
		if !episode.Aired {
			unaired = append(unaired, number)
		}
	}
	if len(outside) > 0 {
		rejectTVSeasonCandidate(&decision, evaluate.NotMonitored, map[string]any{"episodes": outside})
	}
	if len(unaired) > 0 && (snapshot.options.Mode != evaluate.RSS || target.Episode == nil) {
		rejectTVSeasonCandidate(&decision, "EpisodeNotAired", map[string]any{"episodes": unaired})
	}
	if snapshot.options.Mode == evaluate.RSS && target.Episode == nil && release.Protocol == model.ProtocolTorrent {
		rejectTVSeasonCandidate(&decision, TVTorrentPackUnsupported, nil)
	}
	// A torrent's link is a magnet or the indexer's own URL; the torrent
	// client's availability is checked when the grab commits.
	check := SafeNZBURL
	if release.Protocol == model.ProtocolTorrent {
		check = SafeTorrentURL
	}
	if _, err := check(row, release.Download); err != nil {
		rejectTVSeasonCandidate(&decision, "untrusted_nzb_origin", nil)
	}
	return decision
}

// releaseTarget is the evaluation target of one release title. The season
// evaluator handles packs and ranges. An exact single is routed through the
// strict episode evaluator with the same profile and holders.
func (snapshot *SeasonEvaluation) releaseTarget(releaseTitle string) (evaluate.Target, error) {
	season := snapshot.Target.Season
	if snapshot.daily != nil {
		parsed, err := snapshot.engine.ParseTV(releaseTitle)
		if errors.Is(err, releaseparser.ErrAmbiguousTVDate) {
			return evaluate.Target{}, err
		}
		if parsed.AirDate != "" {
			info, err := snapshot.daily.resolve(parsed)
			if err != nil {
				if errors.Is(err, ErrDailyAmbiguous) && !matchesDailySeries(snapshot.engine, releaseTitle, season.SeriesTitle,
					parsed.AirDate, season.Aliases, season.SeriesYear) {
					return evaluate.Target{}, errDailyMismatch
				}
				return evaluate.Target{}, err
			}
			if info.SeasonID != snapshot.Offer.SeasonID || snapshot.itemByNumber[info.EpisodeNumber] != info.ID {
				return evaluate.Target{}, errDailyMismatch
			}
			return snapshot.singleEpisodeTarget(season.Episodes[snapshot.ByNumber[info.EpisodeNumber]], parsed), nil
		}
		if len(parsed.Seasons) != 1 || parsed.Seasons[0] != season.Season || len(parsed.Episodes) != 1 {
			return evaluate.Target{}, errDailyMismatch
		}
		number := parsed.Episodes[0]
		if pos, ok := snapshot.ByNumber[number]; ok && snapshot.dailyAired[number] {
			return snapshot.singleEpisodeTarget(season.Episodes[pos], releaseparser.TVRelease{}), nil
		}
		return evaluate.Target{}, errDailyMismatch
	}
	for _, episode := range season.Episodes {
		matches := func(name string) bool {
			return snapshot.engine.MatchTVSingleEpisode(releaseTitle, name, season.Season, episode.Episode, season.SeriesYear)
		}
		if matches(season.SeriesTitle) || slices.ContainsFunc(season.Aliases, matches) {
			return snapshot.singleEpisodeTarget(episode, releaseparser.TVRelease{}), nil
		}
	}
	return snapshot.Target, nil
}

func (snapshot *SeasonEvaluation) singleEpisodeTarget(episode evaluate.SeasonEpisode, parsed releaseparser.TVRelease) evaluate.Target {
	target := snapshot.Target
	season := target.Season
	target.Season = nil
	target.Episode = &evaluate.EpisodeTarget{Title: episode.Title, SeriesTitle: season.SeriesTitle, SeriesYear: season.SeriesYear, Aliases: season.Aliases,
		Season: season.Season, Episode: episode.Episode, AllowSpecial: episode.Monitored && season.Season == 0,
		Daily: parsed.AirDate != "", AirDate: parsed.AirDate, AirDatePart: parsed.AirDatePart}
	target.RuntimeMinutes = snapshot.runtime[episode.Episode]
	target.Incumbents = episode.Incumbents
	target.PartialFileCoverage = snapshot.sharedFiles[snapshot.SlotByNumber[episode.Episode]]
	// The NotMonitored gate (EVL-057) applies to automatic runs.
	target.Monitored = episode.Monitored
	return target
}

func rejectTVSeasonCandidate(decision *evaluate.Decision, code evaluate.Code, params map[string]any) {
	decision.Verdict, decision.Gain = evaluate.Reject, nil
	decision.Findings = append(decision.Findings, evaluate.Finding{
		Stage: evaluate.StageItem, Code: code, Outcome: evaluate.Fail, Params: params,
	})
}

// packOffer translates numbers into the exact slots used by the evaluation.
func (snapshot *SeasonEvaluation) PackOffer(decision evaluate.Decision) *model.TVPackOffer {
	if decision.Verdict != evaluate.Accept || len(decision.Gain) == 0 ||
		(!decision.FullSeason && len(decision.Episodes) < 2) {
		return nil
	}
	offer := snapshot.Offer
	offer.FullSeason = decision.FullSeason
	for _, episode := range decision.Episodes {
		slot := snapshot.SlotByNumber[episode]
		if slot == 0 {
			return nil
		}
		offer.Targets = append(offer.Targets, model.TVPackTarget{
			ItemSlotID: slot, Episode: episode, Gain: slices.Contains(decision.Gain, episode),
		})
	}
	slices.SortFunc(offer.Targets, func(a, b model.TVPackTarget) int { return cmp.Compare(a.Episode, b.Episode) })
	return &offer
}

func (work searchAttempt) season(ctx context.Context) error {
	args := work.Job.Args
	if time.Since(work.Job.CreatedAt) > managed.IndexerSearchTTL {
		return river.JobCancel(errors.New("TV season search expired"))
	}
	catalog := work.service.db.Catalog
	requester, err := catalog.User.Get(ctx, args.Requester)
	if ent.IsNotFound(err) || (err == nil && requester.Disabled) {
		return river.JobCancel(errors.New("TV season search requester unavailable"))
	}
	if err != nil {
		return err
	}
	principal, err := work.service.bindRequester(ctx, requester)
	if err != nil {
		return err
	}
	ctx = principal
	placement, season, err := SeasonSearchIDs(args)
	if err != nil {
		return river.JobCancel(err)
	}
	result, err := work.service.SearchSeason(ctx, placement, season, args.TVSeasonRoot)
	if err != nil {
		var refusal *Problem
		var denied *access.ScopeDenied
		if errors.As(err, &refusal) || errors.As(err, &denied) {
			return river.JobCancel(errors.New("TV season search no longer eligible"))
		}
		return err
	}
	if err := work.service.recordSeasonOutput(ctx, result); err != nil {
		return river.JobCancel(errors.New("TV season search results could not be stored"))
	}
	return work.complete(ctx, func(tx *store.Tx) error {
		return saveTVPackOffers(ctx, tx, work.Job.ID, work.Job.CreatedAt, result)
	})
}
