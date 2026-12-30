package app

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

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexer"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

type tvSeasonCandidate struct {
	Title       string
	Decision    evaluate.Decision
	packRelease *model.Release
}

type tvSeasonIndexerResult struct {
	IndexerID  string
	Outcome    acquisition.Outcome
	Candidates []tvSeasonCandidate
}

type tvSeasonSearchResult struct {
	Indexers  []tvSeasonIndexerResult
	Selection []evaluate.TVSelection
}

// searchTVSeason previews recommendations for one catalog season in one
// TitleSlot. It uses normal indexer quota and capability accounting. Candidates
// and selection findings are returned in memory, without download URLs.
func (app *App) searchTVSeason(ctx context.Context, titleSlotID, seasonID int64, rootID string) (tvSeasonSearchResult, error) {
	catalog := app.store.Catalog
	snapshot, err := loadTVSeasonEvaluation(ctx, app.releaseParser, catalog, titleSlotID, seasonID, app.clock())
	if err != nil {
		return tvSeasonSearchResult{}, err
	}
	if snapshot.rootID != rootID {
		return tvSeasonSearchResult{}, tvSeasonSearchNotFound()
	}
	indexers, err := catalog.Indexer.Query().Where(indexer.DriverEQ(indexer.DriverNewznab),
		indexer.EnableInteractiveSearchEQ(true)).WithState().Order(indexer.ByID()).All(ctx)
	if err != nil {
		return tvSeasonSearchResult{}, err
	}
	result := tvSeasonSearchResult{Indexers: make([]tvSeasonIndexerResult, len(indexers))}
	var workers sync.WaitGroup
	for i, row := range indexers {
		workers.Go(func() {
			probe, cancel := context.WithTimeout(ctx, 24*time.Second)
			defer cancel()
			result.Indexers[i] = app.searchTVSeasonIndexer(probe, row, snapshot)
		})
	}
	workers.Wait()
	if err := ctx.Err(); err != nil {
		return tvSeasonSearchResult{}, err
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

func (app *App) searchTVSeasonIndexer(ctx context.Context, row *ent.Indexer, snapshot *tvSeasonEvaluation) tvSeasonIndexerResult {
	const purpose = "interactive"
	result := tvSeasonIndexerResult{IndexerID: row.ID}
	if state := row.Edges.State; state != nil && managed.IndexerFacetBlocked(state.Facets["search"], time.Now()) {
		facet := state.Facets["search"]
		result.Outcome = acquisition.Outcome{Outcome: "skipped", Reason: "facet_unavailable", Class: facet.Class, RetryAt: facet.Until}
		return result
	}
	caps, err := app.managed.IndexerCaps(ctx, row, purpose, false)
	if err != nil {
		result.Outcome = managed.IndexerOutcome(err, 0)
		return result
	}
	categories := acquisition.ExpandCategories([]int{tvNewznabCategory}, caps)
	queries := tvSeasonQueries(snapshot.target.Season, snapshot.tvdbID, caps, row.SearchParameters)
	if len(queries) == 0 {
		result.Outcome = acquisition.Outcome{Outcome: "skipped", Reason: "unsupported_tv_search"}
		return result
	}
	client, err := app.managed.OutboundIndexer(ctx, row, purpose)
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
		releases, _, err := app.managed.IndexerPages(ctx, row, client, purpose, caps, query, categories, nil)
		matched := false
		for _, release := range releases {
			if len(result.Candidates) == managed.MaxIndexerResults {
				break
			}
			if seen[release.Key] {
				continue
			}
			seen[release.Key] = true
			decision := snapshot.evaluate(ctx, row, release)
			matched = matched || decision.Matched
			candidate := tvSeasonCandidate{Title: release.Title, Decision: decision}
			if offer := snapshot.packOffer(decision); offer != nil {
				offer.PublishedAt = release.PublishedAt
				offer.Seeders = release.Attributes["seeders"]
				offer.Peers = release.Attributes["peers"]
				candidate.packRelease = &model.Release{ID: decision.ReleaseID, Title: release.Title, SizeBytes: release.Size,
					Protocol: release.Protocol, NZBURL: release.Download, Accepted: true, TVPack: offer}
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

// tvSeasonQueries tries the supported TVDB/season pair before a scoped title
// query. A season request omits ep entirely, including in the text fallback.
func tvSeasonQueries(season *evaluate.SeasonTarget, tvdbID int64, caps acquisition.Caps, overrides map[string][]string) []url.Values {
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
	text := fmt.Sprintf("%s S%02d", season.SeriesTitle, season.Season)
	switch {
	case structured && tvText:
		queries = append(queries, url.Values{"t": {"tvsearch"}, "season": {number}, "q": {season.SeriesTitle}})
	case slices.Contains(params("search"), "q"):
		queries = append(queries, url.Values{"t": {"search"}, "q": {text}})
	case tvText:
		queries = append(queries, url.Values{"t": {"tvsearch"}, "q": {text}})
	}
	return queries
}

func (snapshot *tvSeasonEvaluation) evaluate(ctx context.Context, row *ent.Indexer, release acquisition.Release) evaluate.Decision {
	id := managed.ManagedResultID(row.ID, release.Key)
	if rawID := release.Attributes["tvdbid"]; rawID != "" {
		if providerID, err := strconv.ParseInt(rawID, 10, 64); err != nil || providerID != snapshot.tvdbID {
			return evaluate.Decision{ReleaseID: id, Verdict: evaluate.Reject, Findings: []evaluate.Finding{{
				Stage: evaluate.StageMatch, Code: evaluate.SearchMismatch, Outcome: evaluate.Fail,
				Params: map[string]any{"reason": "series_tvdb_id"},
			}}}
		}
	}
	season := snapshot.target.Season
	target := snapshot.releaseTarget(release.Title)
	decision := snapshot.compiled.Evaluate(ctx, evaluation.EvaluateRelease(id, row.ID, release), target, snapshot.options)
	if decision.Verdict != evaluate.Accept {
		return decision
	}
	var outside, unaired []int
	for _, number := range decision.Episodes {
		episode := season.Episodes[snapshot.byNumber[number]]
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
	if len(unaired) > 0 {
		rejectTVSeasonCandidate(&decision, "EpisodeNotAired", map[string]any{"episodes": unaired})
	}
	// A torrent's link is a magnet or the indexer's own URL; the torrent
	// client's availability is checked when the grab commits.
	check := safeTVNZBURL
	if release.Protocol == model.ProtocolTorrent {
		check = safeTVTorrentURL
	}
	if _, err := check(row, release.Download); err != nil {
		rejectTVSeasonCandidate(&decision, "untrusted_nzb_origin", nil)
	}
	return decision
}

// releaseTarget is the evaluation target of one release title. The season
// evaluator handles packs and ranges. An exact single is routed through the
// strict episode evaluator with the same profile and holders.
func (snapshot *tvSeasonEvaluation) releaseTarget(releaseTitle string) evaluate.Target {
	target := snapshot.target
	season := target.Season
	for _, episode := range season.Episodes {
		if !snapshot.engine.MatchTVSingleEpisode(releaseTitle, season.SeriesTitle, season.Season, episode.Episode) {
			continue
		}
		target.Season = nil
		target.Episode = &evaluate.EpisodeTarget{SeriesTitle: season.SeriesTitle, Aliases: season.Aliases, Season: season.Season, Episode: episode.Episode}
		target.RuntimeMinutes = snapshot.runtime[episode.Episode]
		target.Incumbents = episode.Incumbents
		// The NotMonitored gate (EVL-057) applies to automatic runs.
		target.Monitored = episode.Monitored
		break
	}
	return target
}

func rejectTVSeasonCandidate(decision *evaluate.Decision, code evaluate.Code, params map[string]any) {
	decision.Verdict, decision.Gain = evaluate.Reject, nil
	decision.Findings = append(decision.Findings, evaluate.Finding{
		Stage: evaluate.StageItem, Code: code, Outcome: evaluate.Fail, Params: params,
	})
}

// packOffer translates numbers into the exact slots used by the evaluation.
func (snapshot *tvSeasonEvaluation) packOffer(decision evaluate.Decision) *model.TVPackOffer {
	if decision.Verdict != evaluate.Accept || len(decision.Gain) == 0 ||
		(!decision.FullSeason && len(decision.Episodes) < 2) {
		return nil
	}
	offer := snapshot.offer
	offer.FullSeason = decision.FullSeason
	for _, episode := range decision.Episodes {
		slot := snapshot.slotByNumber[episode]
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

func (work attempt) searchTVSeason(ctx context.Context) error {
	args := work.job.Args
	if time.Since(work.job.CreatedAt) > managed.IndexerSearchTTL {
		return river.JobCancel(errors.New("TV season search expired"))
	}
	catalog := work.app.store.Catalog
	requester, err := catalog.User.Get(ctx, args.Requester)
	if ent.IsNotFound(err) || (err == nil && requester.Disabled) {
		return river.JobCancel(errors.New("TV season search requester unavailable"))
	}
	if err != nil {
		return err
	}
	principal, err := work.app.credentials.PrincipalFor(ctx, requester, "", "")
	if err != nil {
		return err
	}
	ctx = httpapi.WithPrincipal(ctx, principal)
	placement, season, err := tvSeasonSearchIDs(args)
	if err != nil {
		return river.JobCancel(err)
	}
	result, err := work.app.searchTVSeason(ctx, placement, season, args.TVSeasonRoot)
	if err != nil {
		var refusal *httpapi.Problem
		var denied *access.ScopeDenied
		if errors.As(err, &refusal) || errors.As(err, &denied) {
			return river.JobCancel(errors.New("TV season search no longer eligible"))
		}
		return err
	}
	if err := river.RecordOutput(ctx, tvSeasonRecommendations(result)); err != nil {
		return river.JobCancel(errors.New("TV season search results could not be stored"))
	}
	return work.complete(ctx, func(tx *store.Tx) error {
		return saveTVPackOffers(ctx, tx, work.job.ID, work.job.CreatedAt, result)
	})
}
