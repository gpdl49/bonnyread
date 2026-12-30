package app

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/oapi-codegen/nullable"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/library/wanted"
	"github.com/gpdl49/bonnyread/internal/domain/metadata"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/refresh"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tvdb"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/episodeinfo"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/qualityprofile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotprofile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
)

func tvCatalogID(value string) (int64, error) {
	id, err := strconv.ParseInt(value, 10, 64)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != value {
		return 0, problem(http.StatusBadRequest, "validation_failed", "Choose a valid TV catalog ID.")
	}
	return id, nil
}

func tvSeriesRecord(ctx context.Context, catalog *ent.Client, seriesID int64) (*ent.ExternalID, error) {
	row, err := catalog.ExternalID.Query().Where(externalid.ProviderEQ(string(tvdb.SourceID)),
		externalid.NamespaceEQ(string(metadata.Series)), externalid.StateEQ(externalid.StateActive), externalid.EntityIDEQ(seriesID),
		externalid.HasEntityWith(entity.KindEQ(entity.KindSeries))).WithEntity().Only(ctx)
	return row, notFound(err, "TV series not found.")
}

func (app *App) getTVSeriesDetails(ctx context.Context, value string) (httpapi.Reply, error) {
	if err := authorizeTarget(ctx, "library:read", access.Target{Kind: access.KindTV}); err != nil {
		return httpapi.Reply{}, err
	}
	seriesID, err := tvCatalogID(value)
	if err != nil {
		return httpapi.Reply{}, err
	}
	return app.readTVSeriesDetails(ctx, seriesID)
}

func (app *App) readTVSeriesDetails(ctx context.Context, seriesID int64) (httpapi.Reply, error) {
	catalog := app.store.Catalog
	record, err := tvSeriesRecord(ctx, catalog, seriesID)
	if err != nil {
		return httpapi.Reply{}, err
	}
	configured, err := catalog.RootFolder.Get(ctx, tvMonitoringRootID)
	if err != nil && !ent.IsNotFound(err) {
		return httpapi.Reply{}, err
	}
	seriesType, err := tvSeriesTypeState(ctx, catalog, seriesID)
	if err != nil {
		return httpapi.Reply{}, err
	}
	titles, err := seriesTitleIDs(ctx, catalog, seriesID)
	if err != nil {
		return httpapi.Reply{}, err
	}
	result := gen.TVSeriesDetails{
		Series: tvSeriesBody(record.Edges.Entity, record.Value, titles[seriesID]), MonitoringConfigured: configured != nil,
		Seasons: []gen.TVSeason{}, SeriesType: seriesType,
	}
	seasons, err := catalog.Entity.Query().Where(entity.ParentIDEQ(seriesID), entity.KindEQ(entity.KindSeason)).
		Order(entity.ByNumber(), entity.ByID()).All(ctx)
	if err != nil {
		return httpapi.Reply{}, err
	}
	bySeason := make(map[int64]int, len(seasons))
	for _, row := range seasons {
		bySeason[row.ID] = len(result.Seasons)
		result.Seasons = append(result.Seasons, gen.TVSeason{
			Id: strconv.FormatInt(row.ID, 10), Number: *row.Number, Title: row.Title, Episodes: []gen.TVEpisode{},
		})
	}
	episodes, err := catalog.EpisodeInfo.Query().Where(episodeinfo.HasSeasonWith(entity.ParentIDEQ(seriesID)),
		episodeinfo.HasItemWith(item.CatalogStateEQ(item.CatalogStateComplete))).WithItem().Order(episodeinfo.ByEpisodeNumber()).All(ctx)
	if err != nil {
		return httpapi.Reply{}, err
	}
	slots, err := catalog.ItemSlot.Query().Where(itemslot.SlotDefinitionIDEQ(tvMonitoringSlotID),
		itemslot.HasItemWith(item.HasContainerWith(entity.ParentIDEQ(seriesID)))).WithTitleSlot(withTVTitle).All(ctx)
	if err != nil {
		return httpapi.Reply{}, err
	}
	byEpisode := make(map[int64]*ent.ItemSlot, len(slots))
	for _, slot := range slots {
		byEpisode[slot.ItemID] = slot
	}
	now := app.clock()
	for _, episode := range episodes {
		if index, ok := bySeason[episode.SeasonID]; ok {
			season := &result.Seasons[index]
			season.Episodes = append(season.Episodes, tvEpisodeBody(now, episode.Edges.Item, episode, byEpisode[episode.ID]))
		}
	}
	return response(http.StatusOK, result)
}

func (app *App) refreshTVSeries(ctx context.Context, value string) (httpapi.Reply, error) {
	if err := authorizeTarget(ctx, "library:update", access.Target{Kind: access.KindTV}); err != nil {
		return httpapi.Reply{}, err
	}
	seriesID, err := tvCatalogID(value)
	if err != nil {
		return httpapi.Reply{}, err
	}
	record, err := tvSeriesRecord(ctx, app.store.Catalog, seriesID)
	if err != nil {
		return httpapi.Reply{}, err
	}
	// Manual refresh runs the planner's refresh in the interactive lane
	// (MET-077) and reschedules the root.
	root, err := metadatarepo.New(app.store).RefreshRoot(ctx, string(tvdb.SourceID), string(metadata.Series), record.Value)
	if ent.IsNotFound(err) {
		now := app.clock()
		if _, err := metadatarepo.New(app.store).EnsureRefreshRoot(ctx, metadatarepo.RefreshRootInput{Source: string(tvdb.SourceID),
			Kind: string(metadata.Series), ID: record.Value, EntityID: seriesID, Policy: string(refresh.TVContinuing),
			NextDueAt: now}); err != nil {
			return httpapi.Reply{}, err
		}
		root, err = metadatarepo.New(app.store).RefreshRoot(ctx, string(tvdb.SourceID), string(metadata.Series), record.Value)
	}
	if err != nil {
		return httpapi.Reply{}, err
	}
	result, err := app.metadataRefreshJobs().Run(metadata.WithLane(ctx, metadata.LaneInteractive), root)
	if err != nil {
		return httpapi.Reply{}, err
	}
	switch result.Outcome {
	case refresh.OutcomeApplied, refresh.OutcomeUnchanged, refresh.OutcomeStale:
	case refresh.OutcomeConflict:
		return httpapi.Reply{}, problem(http.StatusConflict, "conflict", "TVDB metadata conflicts with this series in the catalog.")
	default:
		return httpapi.Reply{}, tvProviderProblem(result.Err)
	}
	return app.readTVSeriesDetails(ctx, seriesID)
}

// tvSeriesTypeState reports the series type in use, which is the TV Title's
// stored choice or standard, beside the catalog suggestion and its origin
// (DOM-016, MET-021, MET-031). The suggestion is never applied here.
func tvSeriesTypeState(ctx context.Context, catalog *ent.Client, seriesID int64) (gen.TVSeriesTypeState, error) {
	info, err := catalog.SeriesInfo.Get(ctx, seriesID)
	if err != nil {
		return gen.TVSeriesTypeState{}, notFound(err, "TV series not found.")
	}
	state := gen.TVSeriesTypeState{Selected: gen.TVSeriesTypeStateSelectedStandard,
		Suggested: gen.TVSeriesTypeStateSuggested(info.SuggestedSeriesType)}
	if info.SuggestedSeriesTypeOrigin != nil {
		origin := gen.TVSeriesTypeStateSuggestionOrigin(*info.SuggestedSeriesTypeOrigin)
		state.SuggestionOrigin = &origin
	}
	libraryTitle, err := catalog.Title.Query().Where(title.EntityIDEQ(seriesID), title.MediaKindEQ(title.MediaKindTv)).Only(ctx)
	if err != nil && !ent.IsNotFound(err) {
		return gen.TVSeriesTypeState{}, err
	}
	if libraryTitle != nil && libraryTitle.SeriesType != nil {
		state.Selected = gen.TVSeriesTypeStateSelected(*libraryTitle.SeriesType)
	}
	return state, nil
}

// setTVSeriesType stores the user's standard or daily choice (MET-021). The
// choice changes how wanted episodes are searched, matched and imported from
// now on; files already in the library keep their names.
func (app *App) setTVSeriesType(ctx context.Context, value, choice string) (httpapi.Reply, error) {
	if err := authorizeTarget(ctx, "library:update", access.Target{Kind: access.KindTV}); err != nil {
		return httpapi.Reply{}, err
	}
	seriesID, err := tvCatalogID(value)
	if err != nil {
		return httpapi.Reply{}, err
	}
	seriesType := title.SeriesType(choice)
	if seriesType != title.SeriesTypeStandard && seriesType != title.SeriesTypeDaily {
		return httpapi.Reply{}, problem(http.StatusBadRequest, "validation_failed", "Choose standard or daily.")
	}
	err = app.store.Transact(ctx, func(tx *store.Tx) error {
		if _, err := tvSeriesRecord(ctx, tx.Catalog, seriesID); err != nil {
			return err
		}
		_, err := tx.SetTVSeriesType(ctx, seriesID, seriesType)
		return notFound(err, "TV series not found.")
	})
	if err != nil {
		return httpapi.Reply{}, err
	}
	return app.readTVSeriesDetails(ctx, seriesID)
}

// configuredTVPlacement supplies the P1 slot, root and series path used
// when the series has no existing placement.
func configuredTVPlacement(seriesID int64, tvdbID string) store.TVMonitoringInput {
	return store.TVMonitoringInput{SeriesID: seriesID, SlotDefinitionID: tvMonitoringSlotID,
		RootFolderID: tvMonitoringRootID, Path: "tvdb-" + tvdbID}
}

// configuredTVProfile is the profile new placements in the P1 TV slot use:
// the slot's default TV profile when one is linked (PRF-084), else the
// built-in TV profile.
func configuredTVProfile(ctx context.Context, c *ent.Client) (*ent.QualityProfile, error) {
	link, err := c.SlotProfile.Query().Where(slotprofile.MediaKindEQ(slotprofile.MediaKindTv), slotprofile.SlotEQ(tvMonitoringSlotID)).
		WithQualityProfile().Only(ctx)
	if err == nil {
		return link.Edges.QualityProfile, nil
	}
	if !ent.IsNotFound(err) {
		return nil, err
	}
	return c.QualityProfile.Query().Where(qualityprofile.NameEQ(tvMonitoringProfileName),
		qualityprofile.MediaKindEQ(qualityprofile.MediaKindTv)).Only(ctx)
}

func (app *App) setTVEpisodeMonitoring(ctx context.Context, series, episode string, monitored bool) (httpapi.Reply, error) {
	if err := authorizeTarget(ctx, "library:update", access.Target{Kind: access.KindTV}); err != nil {
		return httpapi.Reply{}, err
	}
	seriesID, err := tvCatalogID(series)
	if err != nil {
		return httpapi.Reply{}, err
	}
	episodeID, err := tvCatalogID(episode)
	if err != nil {
		return httpapi.Reply{}, err
	}
	var result gen.TVEpisode
	err = app.store.Transact(ctx, func(tx *store.Tx) error {
		record, err := tvSeriesRecord(ctx, tx.Catalog, seriesID)
		if err != nil {
			return err
		}
		input := configuredTVPlacement(seriesID, record.Value)
		input.EpisodeID, input.Monitored = episodeID, monitored
		if monitored {
			root, err := tx.Catalog.RootFolder.Get(ctx, tvMonitoringRootID)
			if ent.IsNotFound(err) {
				return problem(http.StatusConflict, "conflict", "Configure the TV library directory before monitoring an episode.")
			}
			if err != nil {
				return err
			}
			if issue, _ := inspectRoot(root); issue != "" {
				return problem(http.StatusConflict, "conflict", "The configured TV library directory is unavailable.")
			}
			profile, err := configuredTVProfile(ctx, tx.Catalog)
			if err != nil {
				return err
			}
			input.QualityProfileID = profile.ID
		}
		slot, changed, err := tx.SetTVEpisodeMonitoring(ctx, input)
		if errors.Is(err, store.ErrTVEpisodeNotInSeries) {
			return problem(http.StatusNotFound, "not_found", "Episode not found in this TV series.")
		}
		if err != nil {
			return err
		}
		info, err := tx.Catalog.EpisodeInfo.Query().Where(episodeinfo.IDEQ(episodeID)).WithItem().Only(ctx)
		if err != nil {
			return err
		}
		if slot != nil {
			slot, err = tx.Catalog.ItemSlot.Query().Where(itemslot.IDEQ(slot.ID)).WithTitleSlot(withTVTitle).Only(ctx)
			if err != nil {
				return err
			}
		}
		result = tvEpisodeBody(app.clock(), info.Edges.Item, info, slot)
		if !changed {
			return nil
		}
		// Holds covering the episode are re-evaluated (EVL-079).
		if err := app.resolveTVItemSlotHolds(ctx, tx, slot.ID); err != nil {
			return err
		}
		return tx.Publish(ctx, "tv", "item_slot.monitoring_changed", map[string]any{
			"type": "item_slot.monitoring_changed", "item": result.Id, "slot": slot.SlotDefinitionID,
			"old": !result.Monitored, "new": result.Monitored, "cause": "manual", "version": slot.Version,
		})
	})
	if err != nil {
		return httpapi.Reply{}, err
	}
	return response(http.StatusOK, result)
}

func withTVTitle(query *ent.TitleSlotQuery) { query.WithTitle() }

func tvEpisodeBody(now time.Time, row *ent.Item, info *ent.EpisodeInfo, slot *ent.ItemSlot) gen.TVEpisode {
	episode := gen.TVEpisode{Id: strconv.FormatInt(row.ID, 10), Title: row.Title, Number: info.EpisodeNumber,
		AbsoluteNumber: info.AbsoluteNumber, AirDate: info.AirDate, ReleaseAt: row.ReleaseAt}
	if slot == nil {
		return episode
	}
	episode.Monitored = slot.Monitored
	coverage := gen.TVEpisodeCoverage(slot.Coverage)
	episode.Coverage = &coverage
	titleSlot := slot.Edges.TitleSlot
	if !slot.Monitored || !titleSlot.Monitored || slot.Coverage == itemslot.CoverageComplete || row.ReleaseAt == nil ||
		(info.SeasonNumber == 0 && !titleSlot.Edges.Title.IncludeSpecials) {
		return episode
	}
	runtime := 0
	if row.RuntimeMin != nil {
		runtime = *row.RuntimeMin
	}
	episode.Wanted = !row.ReleaseAt.Add(time.Duration(runtime) * time.Minute).After(now)
	return episode
}

// listTVWanted lists missing episodes of the TV monitoring slot. It keeps
// its contract and reads the shared missing query (DOM-088).
func (app *App) listTVWanted(ctx context.Context, call httpapi.Call) (httpapi.Reply, error) {
	if err := authorizeTarget(ctx, "library:read", access.Target{Kind: access.KindTV}); err != nil {
		return httpapi.Reply{}, err
	}
	roots, err := wantedRoots(ctx, app.store.Catalog, access.KindTV)
	if err != nil {
		return httpapi.Reply{}, err
	}
	page, err := app.wantedQueries(app.store.Catalog).Missing(ctx, wanted.Filter{MediaKind: access.KindTV,
		SlotDefinitionID: tvMonitoringSlotID, RootFolderIDs: roots, Limit: call.Limit, Cursor: call.Cursor})
	if errors.Is(err, wanted.ErrCursor) {
		return httpapi.Reply{}, problem(http.StatusBadRequest, "cursor_mismatch", "Cursor does not match this list.")
	}
	if err != nil {
		return httpapi.Reply{}, err
	}
	result := gen.TVWantedPage{Items: make([]gen.TVWantedEpisode, 0, len(page.Items)), NextCursor: nullable.NewNullNullable[string]()}
	if page.NextCursor != "" {
		result.NextCursor = nullable.NewNullableWithValue(page.NextCursor)
	}
	for _, row := range page.Items {
		coverage := gen.TVEpisodeCoverage(row.Coverage)
		result.Items = append(result.Items, gen.TVWantedEpisode{SeriesId: strconv.FormatInt(row.SeriesID, 10),
			SeriesTitle: row.SeriesTitle, SeasonNumber: valueOf(row.SeasonNumber), Episode: gen.TVEpisode{
				Id: strconv.FormatInt(row.ItemID, 10), Title: row.ItemTitle, Number: valueOf(row.EpisodeNumber),
				AbsoluteNumber: row.AbsoluteNumber, AirDate: row.AirDate, ReleaseAt: row.ReleaseAt,
				Monitored: row.Monitored, Coverage: &coverage, Wanted: true}})
	}
	return response(http.StatusOK, result)
}
