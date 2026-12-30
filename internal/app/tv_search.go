package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation"
	"github.com/gpdl49/bonnyread/internal/domain/profiles"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"

	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/riverqueue/river"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/grabdecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexer"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/mediasettings"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pendinggrab"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/tvsearch"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

const (
	tvSearchAction     = workflow.TVSearchAction
	tvSearchPermission = "library:execute:search"
	tvNewznabCategory  = 5000
)

func authorizeTVAcquisitionSlot(ctx context.Context, catalog *ent.Client, permission string, slot *ent.ItemSlot) error {
	target, err := tvAcquisitionTarget(ctx, catalog, slot)
	if err != nil {
		return err
	}
	return authorizeTarget(ctx, permission, target)
}

func tvAcquisitionTarget(ctx context.Context, catalog *ent.Client, slot *ent.ItemSlot) (access.Target, error) {
	target := access.Target{Kind: access.KindTV}
	if slot == nil {
		return target, nil
	}
	groups, err := identity.RootLibraryGroups(ctx, catalog, []string{slot.Edges.TitleSlot.RootFolderID})
	target.LibraryGroups = groups
	return target, err
}

// Resolve and authorize the current placement before looking up an idempotent
// response. A replay must satisfy the same library scope as a new search.
func tvEpisodeSearchSlot(ctx context.Context, catalog *ent.Client, series, episode string) (*ent.ItemSlot, error) {
	seriesID, err := tvCatalogID(series)
	if err != nil {
		return nil, err
	}
	episodeID, err := tvCatalogID(episode)
	if err != nil {
		return nil, err
	}
	row, err := catalog.Item.Query().Where(item.IDEQ(episodeID), item.KindEQ(item.KindEpisode), item.HasEpisodeInfo(),
		item.HasContainerWith(entity.KindEQ(entity.KindSeason), entity.HasParentWith(entity.KindEQ(entity.KindSeries), entity.IDEQ(seriesID)))).
		WithEpisodeInfo().Only(ctx)
	if err != nil {
		return nil, notFound(err, "Episode not found in this TV series.")
	}
	slot, err := catalog.ItemSlot.Query().Where(itemslot.ItemIDEQ(episodeID), itemslot.SlotDefinitionIDEQ(tvMonitoringSlotID)).
		WithTitleSlot(withTVTitle).Only(ctx)
	if err != nil && !ent.IsNotFound(err) {
		return nil, err
	}
	if err := authorizeTVAcquisitionSlot(ctx, catalog, tvSearchPermission, slot); err != nil {
		return nil, err
	}
	if slot == nil {
		return nil, problem(http.StatusConflict, "conflict", "Monitor this TV episode before searching for it.")
	}
	slot.Edges.Item = row
	return slot, nil
}

func eligibleTVSearch(slot *ent.ItemSlot, now time.Time) bool {
	row := slot.Edges.Item
	info := row.Edges.EpisodeInfo
	if info == nil {
		return false
	}
	placement := slot.Edges.TitleSlot
	numbering := false
	switch valueOf(placement.Edges.Title.SeriesType) {
	case title.SeriesTypeStandard:
		numbering = true
	case title.SeriesTypeDaily:
		_, numbering = tvDailyAirDate(info)
	}
	return numbering && info.SeasonNumber > 0 && info.EpisodeNumber > 0 &&
		!valueOf(placement.Edges.Title.UseSceneNumbering) && !info.UnverifiedScene &&
		row.CatalogState == item.CatalogStateComplete && tv.EpisodeView(now, row, info, slot).Wanted
}

func tvDailyAmbiguousProblem() error {
	return problem(http.StatusConflict, "conflict", "Another episode of this daily series has the same air date.")
}

func (app *App) createTVEpisodeSearch(ctx context.Context, tx *store.Tx, slot *ent.ItemSlot) (httpapi.Reply, error) {
	if !eligibleTVSearch(slot, app.clock()) {
		return httpapi.Reply{}, problem(http.StatusConflict, "conflict", "Search requires a wanted, aired standard or daily TV episode with verified numbering.")
	}
	if err := checkTVDailyIdentity(ctx, tx.Catalog, slot); errors.Is(err, errTVDailyAmbiguous) {
		return httpapi.Reply{}, tvDailyAmbiguousProblem()
	} else if err != nil {
		return httpapi.Reply{}, err
	}
	search, err := tx.QueueTVSearch(ctx, slot.ID)
	if err != nil {
		if errors.Is(err, store.ErrTVSlotNotEligible) || errors.Is(err, store.ErrTVMonitoringRootUnavailable) ||
			errors.Is(err, store.ErrTVMonitoringSlotUnavailable) || errors.Is(err, store.ErrTVMonitoringProfileUnavailable) ||
			errors.Is(err, store.ErrTVMonitoringPathInvalid) || errors.Is(err, store.ErrTVRootKindMismatch) ||
			errors.Is(err, store.ErrTVRootSlotMismatch) {
			return httpapi.Reply{}, problem(http.StatusConflict, "conflict", "This TV episode has no eligible acquisition slot.")
		}
		return httpapi.Reply{}, err
	}
	requester := httpapi.RequestMetaFrom(ctx).Principal.UserID
	_, err = app.enqueue(ctx, tx, workArgs{Action: tvSearchAction, Target: search.ID, Owner: app.server.OwnerName,
		Requester: requester}, 0)
	if err != nil {
		return httpapi.Reply{}, err
	}
	if err := managed.RecordUserSearch(ctx, tx, slot.ItemID, []string{slot.SlotDefinitionID}, search.ID, requester, app.clock()); err != nil {
		return httpapi.Reply{}, err
	}
	return response(http.StatusAccepted, map[string]string{"searchId": search.ID})
}

func loadTVSearch(ctx context.Context, catalog *ent.Client, id string) (*ent.TVSearch, error) {
	return catalog.TVSearch.Query().Where(tvsearch.IDEQ(id)).WithItemSlot(withTVSearchSlot).Only(ctx)
}

func withTVSearchSlot(slot *ent.ItemSlotQuery) {
	slot.WithTitleSlot(withTVTitle).WithItem(func(row *ent.ItemQuery) { row.WithEpisodeInfo() })
}

func authorizedTVSearch(ctx context.Context, catalog *ent.Client, permission, id string) (*ent.TVSearch, error) {
	search, err := loadTVSearch(ctx, catalog, id)
	if err != nil {
		return nil, notFound(err, "Search not found.")
	}
	if err := authorizeTVAcquisitionSlot(ctx, catalog, permission, search.Edges.ItemSlot); err != nil {
		return nil, err
	}
	return search, nil
}

func (app *App) tvSearchResults(ctx context.Context, call httpapi.Call) (httpapi.Reply, error) {
	catalog := app.store.Catalog
	search, err := authorizedTVSearch(ctx, catalog, tvSearchPermission, call.SearchID)
	if err != nil {
		return httpapi.Reply{}, err
	}
	if time.Since(search.CreatedAt) > managed.IndexerSearchTTL {
		return httpapi.Reply{}, problem(http.StatusUnprocessableEntity, "search_expired", "Search results have expired.")
	}
	if call.IndexerID != "" {
		exists, err := catalog.Indexer.Query().Where(indexer.IDEQ(call.IndexerID)).Exist(ctx)
		if err != nil {
			return httpapi.Reply{}, err
		}
		if !exists {
			return httpapi.Reply{}, problem(http.StatusNotFound, "not_found", "Indexer not found.")
		}
	}
	// These rows use UTC timestamps. SQLite compares its timestamp strings
	// lexically, so the query must use the same time basis as the write.
	releases, err := managed.ManagedSearchResultsAt(ctx, catalog, search.ID, call.IndexerID, time.Now().UTC())
	if err != nil {
		return httpapi.Reply{}, err
	}
	bodies := searchResultBodies(releases, search.Edges.ItemSlot.SlotDefinitionID)
	body, err := pageBody(call, "tv-search:"+search.ID+":"+call.IndexerID, bodies)
	if err != nil {
		return httpapi.Reply{}, err
	}
	body["state"] = search.State
	return response(http.StatusOK, body)
}

func (work attempt) searchTVEpisode(ctx context.Context) error {
	catalog := work.app.store.Catalog
	search, err := loadTVSearch(ctx, catalog, work.job.Args.Target)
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
	if !eligibleTVSearch(slot, work.app.clock()) || time.Since(search.CreatedAt) > managed.IndexerSearchTTL {
		return work.failTVSearch(ctx, search.ID, nil)
	}
	if scope := work.job.Args.TVRequestScope; scope != nil {
		valid, err := matchesTVRequestSearchScope(ctx, catalog, slot, *scope)
		if err != nil {
			return err
		}
		if !valid {
			return work.failTVSearch(ctx, search.ID, nil)
		}
	}
	series, err := tvSeriesRecord(ctx, catalog, valueOf(slot.Edges.TitleSlot.Edges.Title.EntityID))
	if err != nil {
		return err
	}
	tvdbID, err := strconv.ParseInt(series.Value, 10, 64)
	if err != nil || tvdbID <= 0 {
		return work.failTVSearch(ctx, search.ID, nil)
	}
	if err := checkTVDailyIdentity(ctx, catalog, slot); errors.Is(err, errTVDailyAmbiguous) {
		return work.failTVSearch(ctx, search.ID, nil)
	} else if err != nil {
		return err
	}
	criteria := tvEpisodeCriteria(slot, series.Edges.Entity.Title, tvdbID)
	eval, err := loadTVSearchEvaluation(ctx, work.app.releaseParser, catalog, slot, criteria)
	if err != nil {
		return err
	}
	if _, criteria.Aliases, err = tvSceneTitles(ctx, catalog, series.Edges.Entity.ID, criteria.Season); err != nil {
		return err
	}
	criteria.Aliases = criteria.Aliases[:min(len(criteria.Aliases), maxSearchAliases)]
	// Episode search covers Usenet and torrent indexers; a torrent grab goes
	// to the selected torrent client (DLD-023). Season packs stay Usenet.
	indexers, err := catalog.Indexer.Query().Where(indexer.EnableInteractiveSearchEQ(true)).WithState().All(ctx)
	if err != nil {
		return err
	}
	results := make(chan tvIndexerSearchResult, len(indexers))
	for _, row := range indexers {
		go func() {
			probeCtx, cancel := context.WithTimeout(ctx, 24*time.Second)
			defer cancel()
			results <- work.app.searchTVIndexer(probeCtx, row, criteria, eval, work.job.Args.Automatic)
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
		if work.job.Args.Automatic {
			// A queue-dispatched search grabs through the TV grab transaction
			// (EVL-093): the season's holds and these releases are evaluated
			// and selected together. A user's search leaves the choice to them.
			var offered []grabCandidate
			for _, result := range outcomes {
				offered = append(offered, result.candidates...)
			}
			grab, err := work.app.autograbTVEpisode(ctx, tx, slot.ID, grabdecision.SourceAutomatic, offered, time.Now())
			if err != nil {
				return err
			}
			for _, row := range grab.Grabbed {
				grabbed = append(grabbed, row.ID)
			}
		}
		return work.finishTVSearch(ctx, tx, search.ID, search.CreatedAt.Add(managed.IndexerSearchTTL), tvsearch.StateSucceeded, outcomes, grabbed...)
	})
}

func (work attempt) failTVSearch(ctx context.Context, id string, outcomes []tvIndexerSearchResult) error {
	err := work.app.store.Transact(ctx, func(tx *store.Tx) error {
		if err := work.app.store.CheckFence(ctx, tx, work.fence, work.job.JobRow); err != nil {
			return err
		}
		// Preserve the normal diagnostics for failed upstream requests, while
		// exposing releases only if at least one indexer completed the search.
		return work.finishTVSearch(ctx, tx, id, time.Time{}, tvsearch.StateFailed, outcomes)
	})
	if err != nil {
		return err
	}
	return river.JobCancel(errors.New("TV search could not complete"))
}

func (work attempt) finishTVSearch(ctx context.Context, tx *store.Tx, id string, expires time.Time, status tvsearch.State, outcomes []tvIndexerSearchResult, grabbed ...string) error {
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
		if err := work.app.managed.RecordIndexerOutcome(ctx, tx, state.ID, "search", result.err); err != nil {
			return err
		}
		if status == tvsearch.StateSucceeded {
			if err := tx.Catalog.IndexerSearch.Create().SetSearchID(id).SetIndexerID(result.row.ID).
				SetExpiresAt(expires).SetReleases(result.releases).SetOutcome(result.outcome).Exec(ctx); err != nil {
				return err
			}
		}
	}
	if err := tx.FinishTVSearch(ctx, id, status); err != nil {
		return err
	}
	result := "searched"
	if status == tvsearch.StateFailed {
		result = "failed"
	}
	return managed.SearchCompleted(ctx, tx, id, result, grabbed...)
}

// searchTVIndexer searches one indexer for an episode. An automatic search
// also returns the releases as grab candidates for the TV grab transaction.
func (app *App) searchTVIndexer(ctx context.Context, row *ent.Indexer, episode acquisition.TVEpisode, eval *movieEvaluation, automatic bool) tvIndexerSearchResult {
	const purpose = "interactive"
	result := tvIndexerSearchResult{row: row, releases: []model.Release{}}
	if state := row.Edges.State; state != nil && managed.IndexerFacetBlocked(state.Facets["search"], time.Now()) {
		facet := state.Facets["search"]
		result.outcome = acquisition.Outcome{Outcome: "skipped", Reason: "facet_unavailable", Class: facet.Class, RetryAt: facet.Until}
		return result
	}
	caps, err := app.managed.IndexerCaps(ctx, row, purpose, false)
	if err != nil {
		result.outcome, result.err = managed.IndexerOutcome(err, 0), err
		return result
	}
	categories := acquisition.ExpandCategories([]int{tvNewznabCategory}, caps)
	queries := acquisition.TVEpisodeQueries(episode, caps, row.SearchParameters, categories)
	if len(queries) == 0 {
		result.outcome = acquisition.Outcome{Outcome: "skipped", Reason: "unsupported_tv_search"}
		return result
	}
	client, err := app.managed.OutboundIndexer(ctx, row, purpose)
	if err != nil {
		result.outcome, result.err = managed.IndexerOutcome(err, 0), err
		return result
	}
	defer client.CloseIdleConnections()
	seen := map[string]bool{}
	for _, query := range queries {
		releases, _, err := app.managed.IndexerPages(ctx, row, client, purpose, caps, query, categories, nil)
		matched := false
		for _, release := range releases {
			if len(result.releases) == managed.MaxIndexerResults {
				break
			}
			if seen[release.Key] {
				continue
			}
			seen[release.Key] = true
			verdict := eval.searchVerdict(ctx, managed.ManagedResultID(row.ID, release.Key), row.ID, release)
			result.releases = append(result.releases, verdict)
			if automatic && release.Title != "" && release.Size > 0 {
				result.candidates = append(result.candidates, newGrabCandidate(managed.ManagedResultID(row.ID, release.Key), row.ID,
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

func loadTVSearchEvaluation(ctx context.Context, engine releaseparser.Engine, catalog *ent.Client, slot *ent.ItemSlot, episode acquisition.TVEpisode) (*movieEvaluation, error) {
	now := time.Now()
	profile, err := catalog.QualityProfile.Get(ctx, slot.Edges.TitleSlot.QualityProfileID)
	if err != nil {
		return nil, err
	}
	compiled, err := evaluation.CompileProfileForDomain(ctx, engine, catalog, profile, "tv")
	if err != nil {
		return nil, err
	}
	aliases, _, err := tvSceneTitles(ctx, catalog, valueOf(slot.Edges.TitleSlot.Edges.Title.EntityID), episode.Season)
	if err != nil {
		return nil, err
	}
	target := evaluate.Target{
		Episode: &evaluate.EpisodeTarget{SeriesTitle: episode.Title, Aliases: aliases, Season: episode.Season, Episode: episode.Episode,
			Daily: episode.Daily, AirDate: episode.AirDate},
		Monitored: slot.Monitored, RuntimeMinutes: valueOf(slot.Edges.Item.RuntimeMin),
	}
	target.SizeDefinitions, err = profiles.MovieSizeDefinitions(ctx, catalog) // Both slots use the video quality family.
	if err != nil {
		return nil, err
	}
	downloads, err := catalog.Download.Query().Where(download.HasTargetsWith(downloadtarget.ItemSlotIDEQ(slot.ID))).All(ctx)
	if err != nil {
		return nil, err
	}
	imported := map[string]bool{}
	for _, row := range downloads {
		if row.Phase == download.PhaseImported {
			imported[row.ReleaseID] = true
		}
	}
	target.Imported = func(release evaluate.Release) bool { return imported[release.ID] }
	options, err := tvEvaluationOptions(ctx, catalog, slot.Edges.TitleSlot, now)
	if err != nil {
		return nil, err
	}
	return &movieEvaluation{engine: engine, compiled: compiled, profile: profile, target: target, profileGen: profile.Version, options: options}, nil
}

// tvEvaluationOptions resolves the per-placement evaluation options of a
// TV TitleSlot: the TV propers_repacks setting (EVL-068), Sonarr's anime
// tie-break for anime series (EVL-081) and the delay profile's preferred
// protocol (EVL-073). Callers set Mode for automatic runs.
func tvEvaluationOptions(ctx context.Context, catalog *ent.Client, placement *ent.TitleSlot, now time.Time) (evaluate.Options, error) {
	options := evaluate.Options{Mode: evaluate.Interactive, Explain: true, Now: now}
	var err error
	if options.Propers, err = profiles.LoadPropers(ctx, catalog, mediasettings.MediaKindTv); err != nil {
		return options, err
	}
	if libraryTitle := placement.Edges.Title; libraryTitle != nil {
		options.Anime = valueOf(libraryTitle.SeriesType) == title.SeriesTypeAnime
	}
	policy, err := loadTVDelayPolicy(ctx, catalog, placement)
	options.PreferTorrent = policy.PreferTorrent()
	return options, err
}

type tvIndexerSearchResult struct {
	row        *ent.Indexer
	releases   []model.Release
	outcome    acquisition.Outcome
	err        error
	candidates []grabCandidate
}
