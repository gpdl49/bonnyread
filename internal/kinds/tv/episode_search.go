package tv

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation"
	"github.com/gpdl49/bonnyread/internal/domain/profiles"
	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"

	"context"

	"errors"
	"github.com/gpdl49/bonnyread/internal/domain/library/monitoring"
	"net/http"
	"strconv"
	"time"

	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/facts"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/grabdecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexer"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/mediasettings"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pendinggrab"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/torrentclient"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/tvsearch"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

const (
	tvSearchAction   = workflow.TVSearchAction
	SearchPermission = "library:execute:search"
)

func EligibleSearch(slot *ent.ItemSlot, now time.Time) bool {
	return eligibleEpisodeSearch(slot, now, false)
}

func eligibleEpisodeSearch(slot *ent.ItemSlot, now time.Time, interactive bool) bool {
	if slot.SearchHold && !interactive {
		return false
	}
	row := slot.Edges.Item
	info := row.Edges.EpisodeInfo
	if info == nil {
		return false
	}
	placement := slot.Edges.TitleSlot
	numbering := false
	switch valueOf(placement.Edges.Title.SeriesType) {
	case title.SeriesTypeStandard:
		numbering = info.SeasonNumber >= 0
	case title.SeriesTypeDaily:
		_, numbering = dailyAirDate(info)
		numbering = numbering && info.SeasonNumber > 0
	}
	if !numbering || info.EpisodeNumber <= 0 || valueOf(placement.Edges.Title.UseSceneNumbering) ||
		info.UnverifiedScene || row.CatalogState != item.CatalogStateComplete {
		return false
	}
	if !slot.Monitored || !placement.Monitored {
		return false
	}
	if interactive && info.SeasonNumber == 0 {
		return true
	}
	return (info.SeasonNumber > 0 || placement.Edges.Title.IncludeSpecials) &&
		row.ReleaseAt != nil && !row.ReleaseAt.Add(time.Duration(valueOf(row.RuntimeMin))*time.Minute).After(now)
}

// episodeSearchWanted applies the same file cutoff used by the movie search.
func (s *Search) episodeSearchWanted(ctx context.Context, catalog *ent.Client, slot *ent.ItemSlot, now time.Time, interactive bool) (bool, error) {
	if !eligibleEpisodeSearch(slot, now, interactive) {
		return false, nil
	}
	if slot.Coverage != itemslot.CoverageComplete {
		return true, nil
	}
	incumbents, err := loadTVIncumbents(ctx, s.engine, catalog, []int64{slot.ID}, "", facts.Item{})
	if err != nil {
		return false, err
	}
	if incumbents.shared[slot.ID] {
		return false, nil
	}
	profile, err := catalog.QualityProfile.Get(ctx, slot.Edges.TitleSlot.QualityProfileID)
	if err != nil {
		return false, err
	}
	compiled, err := evaluation.CompileProfileForDomain(ctx, s.engine, catalog, profile, "tv")
	if err != nil {
		return false, err
	}
	return compiled.Wanted(ctx, evaluate.Target{Incumbents: incumbents.bySlot[slot.ID]}), nil
}

func (s *Search) CreateEpisodeSearch(ctx context.Context, tx *store.Tx, slot *ent.ItemSlot, requester string) (string, error) {
	wanted, err := s.episodeSearchWanted(ctx, tx.Catalog, slot, s.clock(), true)
	if err != nil {
		return "", err
	}
	if !wanted {
		return "", problem(http.StatusConflict, "conflict", "Search requires a wanted, aired standard or daily TV episode with verified numbering.")
	}
	if err := monitoring.ClearSearchHold(ctx, tx, slot.ID); err != nil {
		return "", err
	}
	search, err := tvcatalog.QueueTVSearch(ctx, tx, slot.ID)
	if err != nil {
		if errors.Is(err, store.ErrTVSlotNotEligible) || errors.Is(err, model.ErrTVMonitoringRootUnavailable) ||
			errors.Is(err, model.ErrTVMonitoringSlotUnavailable) || errors.Is(err, model.ErrTVMonitoringProfileUnavailable) ||
			errors.Is(err, model.ErrTVMonitoringPathInvalid) || errors.Is(err, store.ErrTVRootKindMismatch) ||
			errors.Is(err, store.ErrTVRootSlotMismatch) {
			return "", problem(http.StatusConflict, "conflict", "This TV episode has no eligible acquisition slot.")
		}
		return "", err
	}
	_, err = s.enqueue(ctx, tx, workflow.Args{Action: tvSearchAction, Target: search.ID, Owner: s.owner(),
		Requester: requester}, 0)
	if err != nil {
		return "", err
	}
	if err := managed.RecordUserSearch(ctx, tx, slot.ItemID, []string{slot.SlotDefinitionID}, search.ID, requester, s.clock()); err != nil {
		return "", err
	}
	return search.ID, nil
}

func LoadSearch(ctx context.Context, catalog *ent.Client, id string) (*ent.TVSearch, error) {
	return catalog.TVSearch.Query().Where(tvsearch.IDEQ(id)).WithItemSlot(WithSearchSlot).Only(ctx)
}

func WithSearchSlot(slot *ent.ItemSlotQuery) {
	slot.WithTitleSlot(WithTitle).WithItem(func(row *ent.ItemQuery) { row.WithEpisodeInfo() })
}

func (s *Search) ReadEpisodeSearchResults(ctx context.Context, search *ent.TVSearch, indexerID string) ([]model.Release, error) {
	catalog := s.db.Catalog
	if time.Since(search.CreatedAt) > managed.IndexerSearchTTL {
		return nil, problem(http.StatusUnprocessableEntity, "search_expired", "Search results have expired.")
	}
	if indexerID != "" {
		exists, err := catalog.Indexer.Query().Where(indexer.IDEQ(indexerID)).Exist(ctx)
		if err != nil {
			return nil, err
		}
		if !exists {
			return nil, problem(http.StatusNotFound, "not_found", "Indexer not found.")
		}
	}
	torrentConfigured, err := tvTorrentConfigured(ctx, catalog)
	if err != nil {
		return nil, err
	}
	// These rows use UTC timestamps. SQLite compares its timestamp strings
	// lexically, so the query must use the same time basis as the write.
	releases, err := managed.ManagedSearchResultsAt(ctx, catalog, search.ID, indexerID, time.Now().UTC(), torrentConfigured)
	if err != nil {
		return nil, err
	}
	return releases, nil
}

func (work searchAttempt) episode(ctx context.Context) error {
	catalog := work.service.db.Catalog
	search, err := LoadSearch(ctx, catalog, work.Job.Args.Target)
	if ent.IsNotFound(err) {
		return river.JobCancel(errors.New("TV search no longer exists"))
	}
	if err != nil {
		return err
	}
	if search.State == tvsearch.StateFailed {
		return river.JobCancel(errors.New("TV search failed"))
	}
	if search.State == tvsearch.StateSucceeded {
		return work.complete(ctx, func(*store.Tx) error { return nil })
	}
	slot := search.Edges.ItemSlot
	if !eligibleEpisodeSearch(slot, work.service.clock(), !work.Job.Args.Automatic && work.Job.Args.TVRequestScope == nil) || time.Since(search.CreatedAt) > managed.IndexerSearchTTL {
		return work.failTVSearch(ctx, search.ID, nil)
	}
	if scope := work.Job.Args.TVRequestScope; scope != nil {
		if slot.Coverage == itemslot.CoverageComplete {
			return work.failTVSearch(ctx, search.ID, nil)
		}
		valid, err := matchesRequestSearchScope(ctx, catalog, slot, *scope)
		if err != nil {
			return err
		}
		if !valid {
			return work.failTVSearch(ctx, search.ID, nil)
		}
	}
	series, err := SeriesRecord(ctx, catalog, valueOf(slot.Edges.TitleSlot.Edges.Title.EntityID))
	if err != nil {
		return err
	}
	tvdbID, err := strconv.ParseInt(series.Value, 10, 64)
	if err != nil || tvdbID <= 0 {
		return work.failTVSearch(ctx, search.ID, nil)
	}
	criteria := episodeCriteria(slot, series.Edges.Entity.Title, tvdbID)
	criteria.AllowSpecial = criteria.Season == 0
	ctx = evaluation.WithCompiledRules(ctx, &work.service.rules)
	eval, err := evaluation.ReadSnapshot(ctx, catalog, func(snapshot *ent.Client) (*episodeEvaluation, error) {
		current, err := LoadSearch(ctx, snapshot, search.ID)
		if err != nil {
			return nil, err
		}
		return loadEpisodeEvaluation(ctx, work.service.engine, snapshot, current.Edges.ItemSlot, criteria, valueOf(series.Edges.Entity.Year), "", work.service.clock())
	})
	if err != nil {
		return err
	}
	if eval.target.PartialFileCoverage || !eval.compiled.Wanted(ctx, eval.target) {
		return work.failTVSearch(ctx, search.ID, nil)
	}
	if _, criteria.Aliases, err = SceneTitles(ctx, catalog, series.Edges.Entity.ID, criteria.Season); err != nil {
		return err
	}
	criteria.Aliases = criteria.Aliases[:min(len(criteria.Aliases), maxSearchAliases)]
	// Episode search covers Usenet and torrent indexers; a torrent grab goes
	// to the selected torrent client (DLD-023). Season packs stay Usenet.
	purpose := "interactive"
	facet := indexer.EnableInteractiveSearchEQ(true)
	switch {
	case work.Job.Args.Backlog:
		purpose, facet = "backlog", indexer.EnableAutoSearchEQ(true)
	case work.Job.Args.Automatic || work.Job.Args.TVRequestScope != nil:
		purpose, facet = "automatic", indexer.EnableAutoSearchEQ(true)
	}
	indexers, err := catalog.Indexer.Query().Where(facet, indexer.DriverNEQ(indexer.DriverRss)).WithState().All(ctx)
	if err != nil {
		return err
	}
	results := make(chan tvIndexerSearchResult, len(indexers))
	for _, row := range indexers {
		go func() {
			probeCtx, cancel := context.WithTimeout(ctx, 24*time.Second)
			defer cancel()
			results <- work.service.searchIndexer(probeCtx, row, criteria, eval, purpose)
		}()
	}
	var outcomes []tvIndexerSearchResult
	succeeded := false
	for range indexers {
		result := <-results
		outcomes = append(outcomes, result)
		succeeded = succeeded || result.outcome.Outcome == "ok"
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if !succeeded {
		return work.failTVSearch(ctx, search.ID, outcomes)
	}
	return work.complete(ctx, func(tx *store.Tx) error {
		var grabbed []string
		if work.Job.Args.Automatic || work.Job.Args.TVRequestScope != nil {
			// A queue-dispatched search grabs through the TV grab transaction
			// (EVL-093): the season's holds and these releases are evaluated
			// and selected together. A user's search leaves the choice to them.
			var offered []Candidate
			for _, result := range outcomes {
				if err := managed.CurrentIndexer(ctx, tx.Catalog, result.row); errors.Is(err, managed.ErrIndexerChanged) {
					continue
				} else if err != nil {
					return err
				}
				offered = append(offered, result.candidates...)
			}
			grab, err := work.service.AutograbEpisode(ctx, tx, slot.ID, grabdecision.SourceAutomatic, offered, time.Now())
			if err != nil {
				return err
			}
			for _, row := range grab.Grabbed {
				grabbed = append(grabbed, row.ID)
			}
		}
		return work.service.FinishEpisodeSearch(ctx, tx, search.ID, search.CreatedAt.Add(managed.IndexerSearchTTL), tvsearch.StateSucceeded, outcomes, grabbed...)
	})
}

func (work searchAttempt) failTVSearch(ctx context.Context, id string, outcomes []tvIndexerSearchResult) error {
	err := work.service.db.Transact(ctx, func(tx *store.Tx) error {
		if err := work.service.db.CheckFence(ctx, tx, work.Fence, work.Job.JobRow); err != nil {
			return err
		}
		// Preserve the normal diagnostics for failed upstream requests, while
		// exposing releases only if at least one indexer completed the search.
		return work.service.FinishEpisodeSearch(ctx, tx, id, time.Time{}, tvsearch.StateFailed, outcomes)
	})
	if err != nil {
		return err
	}
	return river.JobCancel(errors.New("TV search could not complete"))
}

func (s *Search) FinishEpisodeSearch(ctx context.Context, tx *store.Tx, id string, expires time.Time, status tvsearch.State, outcomes []tvIndexerSearchResult, grabbed ...string) error {
	for _, result := range outcomes {
		if result.outcome.Outcome == "skipped" {
			continue
		}
		if err := managed.CurrentIndexer(ctx, tx.Catalog, result.row); errors.Is(err, managed.ErrIndexerChanged) {
			continue
		} else if err != nil {
			return err
		}
		state, err := managed.IndexerState(ctx, tx.Catalog, result.row.ID)
		if err != nil {
			return err
		}
		if err := s.managed.RecordIndexerOutcome(ctx, tx, state.ID, "search", result.err); err != nil {
			return err
		}
		if status == tvsearch.StateSucceeded {
			if err := tx.Catalog.IndexerSearch.Create().SetSearchID(id).SetIndexerID(result.row.ID).
				SetExpiresAt(expires).SetReleases(result.releases).SetOutcome(result.outcome).Exec(ctx); err != nil {
				return err
			}
		}
	}
	if err := tvcatalog.FinishTVSearch(ctx, tx, id, status); err != nil {
		return err
	}
	result := "searched"
	if status == tvsearch.StateFailed {
		result = "failed"
	}
	return managed.SearchCompleted(ctx, tx, id, result, grabbed...)
}

// searchIndexer searches one indexer for an episode. An automatic search
// also returns the releases as grab candidates for the TV grab transaction.
func (s *Search) searchIndexer(ctx context.Context, row *ent.Indexer, episode acquisition.TVEpisode, eval *episodeEvaluation, purpose string) tvIndexerSearchResult {
	result := tvIndexerSearchResult{row: row, releases: []model.Release{}}
	if len(acquisition.TVCategories(row)) == 0 {
		result.outcome = acquisition.Outcome{Outcome: "skipped", Reason: "facet_or_scope_disabled"}
		return result
	}
	if state := row.Edges.State; state != nil && managed.IndexerFacetBlocked(state.Facets["search"], time.Now()) {
		facet := state.Facets["search"]
		result.outcome = acquisition.Outcome{Outcome: "skipped", Reason: "facet_unavailable", Class: facet.Class, RetryAt: facet.Until}
		return result
	}
	caps, err := s.managed.IndexerCaps(ctx, row, purpose, false)
	if err != nil {
		result.outcome, result.err = managed.IndexerOutcome(err, 0), err
		return result
	}
	categories := acquisition.ExpandCategories(acquisition.TVCategories(row), caps)
	queries := acquisition.TVEpisodeQueries(episode, caps, row.SearchParameters, categories)
	if episode.Daily {
		queries = dailyEpisodeQueries(episode, eval.dailyIDs, row, caps, categories)
	}
	if len(queries) == 0 {
		result.outcome = acquisition.Outcome{Outcome: "skipped", Reason: "unsupported_tv_search"}
		return result
	}
	client, err := s.managed.OutboundIndexer(ctx, row, purpose)
	if err != nil {
		result.outcome, result.err = managed.IndexerOutcome(err, 0), err
		return result
	}
	defer client.CloseIdleConnections()
	seen := map[string]bool{}
	for _, query := range queries {
		releases, _, err := s.managed.IndexerPages(ctx, row, client, purpose, caps, query, categories, nil)
		matched := false
		for _, release := range releases {
			release.Key = managed.RSSReleaseKey(row, release)
			if len(result.releases) == managed.MaxIndexerResults {
				break
			}
			if seen[release.Key] {
				continue
			}
			seen[release.Key] = true
			verdict := eval.searchVerdict(ctx, managed.ManagedResultID(row.ID, release.Key), row.ID, release)
			result.releases = append(result.releases, verdict)
			if managed.AutomaticPurpose(purpose) && release.Title != "" && release.Size > 0 && (!episode.Daily || verdict.Matched) {
				result.candidates = append(result.candidates, NewCandidate(managed.ManagedResultID(row.ID, release.Key), row.ID,
					release, pendinggrab.SourceAutomatic, time.Now()))
			}
			matched = matched || verdict.Matched
		}
		if err != nil || matched || len(result.releases) >= managed.MaxIndexerResults {
			result.outcome, result.err = managed.IndexerOutcome(err, len(result.releases)), err
			return result
		}
	}
	result.outcome = managed.IndexerOutcome(nil, len(result.releases))
	return result
}

func loadEpisodeEvaluation(ctx context.Context, engine releaseparser.Engine, catalog *ent.Client, slot *ent.ItemSlot, episode acquisition.TVEpisode, year int, ownRelease string, now time.Time) (*episodeEvaluation, error) {
	profile, err := catalog.QualityProfile.Get(ctx, slot.Edges.TitleSlot.QualityProfileID)
	if err != nil {
		return nil, err
	}
	compiled, err := evaluation.CompileProfileForDomain(ctx, engine, catalog, profile, "tv")
	if err != nil {
		return nil, err
	}
	aliases, _, err := SceneTitles(ctx, catalog, valueOf(slot.Edges.TitleSlot.Edges.Title.EntityID), episode.Season)
	if err != nil {
		return nil, err
	}
	original, err := originalSeriesLanguage(ctx, catalog, valueOf(slot.Edges.TitleSlot.Edges.Title.EntityID))
	if err != nil {
		return nil, err
	}
	target := evaluate.Target{
		Item: facts.Item{OriginalLanguage: original},
		Episode: &evaluate.EpisodeTarget{Title: slot.Edges.Item.Title, SeriesTitle: episode.Title, SeriesYear: year, Aliases: aliases, Season: episode.Season, Episode: episode.Episode,
			Daily: episode.Daily, AirDate: episode.AirDate, AllowSpecial: slot.Monitored && episode.Season == 0},
		Monitored: slot.Monitored, RuntimeMinutes: valueOf(slot.Edges.Item.RuntimeMin),
	}
	target.SizeDefinitions, err = profiles.MovieSizeDefinitions(ctx, catalog) // Both slots use the video quality family.
	if err != nil {
		return nil, err
	}
	incumbents, err := loadTVIncumbents(ctx, engine, catalog, []int64{slot.ID}, ownRelease, target.Item)
	if err != nil {
		return nil, err
	}
	target.Incumbents = incumbents.bySlot[slot.ID]
	target.PartialFileCoverage = incumbents.shared[slot.ID]
	target.Imported = incumbents.wasImported
	options, err := EpisodeEvaluationOptions(ctx, catalog, slot.Edges.TitleSlot, now)
	if err != nil {
		return nil, err
	}
	target.Delay, err = LoadDelayPolicy(ctx, catalog, slot.Edges.TitleSlot)
	if err != nil {
		return nil, err
	}
	profileGen, err := evaluation.ProfileGeneration(ctx, catalog)
	if err != nil {
		return nil, err
	}
	torrentConfigured, err := tvTorrentConfigured(ctx, catalog)
	if err != nil {
		return nil, err
	}
	var dates dailyDates
	var dailyIDs map[string]string
	if episode.Daily {
		seriesID := valueOf(slot.Edges.TitleSlot.Edges.Title.EntityID)
		dates, err = loadDailyDates(ctx, catalog, seriesID, episode.AirDate)
		if err != nil {
			return nil, err
		}
		if episode.TVDBID != 0 {
			dailyIDs, err = dailySearchIDs(ctx, catalog, seriesID)
			if err != nil {
				return nil, err
			}
		}
	}
	return &episodeEvaluation{daily: dates, dailyIDs: dailyIDs, engine: engine, torrentConfigured: torrentConfigured, compiled: compiled, profile: profile, target: target, profileGen: profileGen, options: options}, nil
}

func tvTorrentConfigured(ctx context.Context, catalog *ent.Client) (bool, error) {
	settings, err := torrenttransport.ReadSettings(ctx, catalog)
	return torrenttransport.HasCredentials(settings) && settings.Mode != torrentclient.Mode(torrenttransport.BlackholeMode), err
}

// EpisodeEvaluationOptions resolves the per-placement evaluation options of a
// TV TitleSlot: the TV propers_repacks setting (EVL-068), Sonarr's anime
// tie-break for anime series (EVL-081) and the delay profile's preferred
// protocol (EVL-073). Callers set Mode for automatic runs.
func EpisodeEvaluationOptions(ctx context.Context, catalog *ent.Client, placement *ent.TitleSlot, now time.Time) (evaluate.Options, error) {
	options := evaluate.Options{Mode: evaluate.Interactive, Explain: true, Now: now}
	var err error
	if options.Propers, err = profiles.LoadPropers(ctx, catalog, mediasettings.MediaKindTv); err != nil {
		return options, err
	}
	if libraryTitle := placement.Edges.Title; libraryTitle != nil {
		options.Anime = valueOf(libraryTitle.SeriesType) == title.SeriesTypeAnime
	}
	policy, err := LoadDelayPolicy(ctx, catalog, placement)
	options.PreferTorrent = policy.PreferTorrent()
	return options, err
}

type tvIndexerSearchResult struct {
	row        *ent.Indexer
	releases   []model.Release
	outcome    acquisition.Outcome
	err        error
	candidates []Candidate
}
