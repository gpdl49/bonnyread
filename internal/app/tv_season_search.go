package app

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gpdl49/bonnyread/internal/acquisition"
	"github.com/gpdl49/bonnyread/internal/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/releaseparser/tv"
	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/indexer"
)

type tvSeasonCandidate struct {
	Title    string
	Decision evaluate.Decision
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
	snapshot, err := loadTVSeasonEvaluation(ctx, catalog, titleSlotID, seasonID, app.clock())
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
	if state := row.Edges.State; state != nil && indexerFacetBlocked(state.Facets["search"], time.Now()) {
		facet := state.Facets["search"]
		result.Outcome = acquisition.Outcome{Outcome: "skipped", Reason: "facet_unavailable", Class: facet.Class, RetryAt: facet.Until}
		return result
	}
	caps, err := app.indexerCaps(ctx, row, purpose, false)
	if err != nil {
		result.Outcome = indexerOutcome(err, 0)
		return result
	}
	categories := acquisition.ExpandCategories([]int{tvNewznabCategory}, caps)
	queries := tvSeasonQueries(snapshot.target.Season, snapshot.tvdbID, caps, row.SearchParameters)
	if len(queries) == 0 {
		result.Outcome = acquisition.Outcome{Outcome: "skipped", Reason: "unsupported_tv_search"}
		return result
	}
	client, err := app.outboundIndexer(ctx, row, purpose)
	if err != nil {
		result.Outcome = indexerOutcome(err, 0)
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
		releases, _, err := app.indexerPages(ctx, row, client, purpose, caps, query, categories, nil)
		matched := false
		for _, release := range releases {
			if len(result.Candidates) == maxIndexerResults {
				break
			}
			if seen[release.Key] {
				continue
			}
			seen[release.Key] = true
			decision := snapshot.evaluate(ctx, row, release)
			matched = matched || decision.Matched
			result.Candidates = append(result.Candidates, tvSeasonCandidate{Title: release.Title, Decision: decision})
		}
		result.Outcome = indexerOutcome(err, len(result.Candidates))
		if err != nil || matched || len(result.Candidates) == maxIndexerResults {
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
	id := managedResultID(row.ID, release.Key)
	if rawID := release.Attributes["tvdbid"]; rawID != "" {
		if providerID, err := strconv.ParseInt(rawID, 10, 64); err != nil || providerID != snapshot.tvdbID {
			return evaluate.Decision{ReleaseID: id, Verdict: evaluate.Reject, Findings: []evaluate.Finding{{
				Stage: evaluate.StageMatch, Code: evaluate.SearchMismatch, Outcome: evaluate.Fail,
				Params: map[string]any{"reason": "series_tvdb_id"},
			}}}
		}
	}
	target := snapshot.target
	season := target.Season
	// The season evaluator handles packs and ranges. Route an exact single
	// through the strict episode evaluator with the same profile and holders.
	for _, episode := range season.Episodes {
		if !tv.MatchesSingleEpisode(release.Title, season.SeriesTitle, season.Season, episode.Episode) {
			continue
		}
		target.Season = nil
		target.Episode = &evaluate.EpisodeTarget{SeriesTitle: season.SeriesTitle, Season: season.Season, Episode: episode.Episode}
		target.RuntimeMinutes = snapshot.runtime[episode.Episode]
		target.Incumbents = episode.Incumbents
		break
	}
	decision := snapshot.compiled.Evaluate(ctx, evaluateRelease(id, row.ID, release), target, snapshot.options)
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
	if _, err := safeTVNZBURL(row, release.Download); err != nil {
		rejectTVSeasonCandidate(&decision, "untrusted_nzb_origin", nil)
	}
	return decision
}

func rejectTVSeasonCandidate(decision *evaluate.Decision, code evaluate.Code, params map[string]any) {
	decision.Verdict, decision.Gain = evaluate.Reject, nil
	decision.Findings = append(decision.Findings, evaluate.Finding{
		Stage: evaluate.StageItem, Code: code, Outcome: evaluate.Fail, Params: params,
	})
}
