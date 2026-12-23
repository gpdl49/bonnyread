package app

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/oapi-codegen/nullable"

	"github.com/gpdl49/bonnyread/internal/httpapi"
	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
	"github.com/gpdl49/bonnyread/internal/metadata"
	"github.com/gpdl49/bonnyread/internal/metadata/tvassemble"
	"github.com/gpdl49/bonnyread/internal/metadata/tvdb"
	"github.com/gpdl49/bonnyread/internal/store"
	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/store/ent/episodeinfo"
	"github.com/gpdl49/bonnyread/internal/store/ent/externalid"
	"github.com/gpdl49/bonnyread/internal/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/store/ent/qualityprofile"
	"github.com/gpdl49/bonnyread/internal/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/store/ent/titleslot"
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
	if err := authorizeTarget(ctx, "library:read", httpapi.Target{Kind: httpapi.KindTV}); err != nil {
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
	result := gen.TVSeriesDetails{
		Series: tvSeriesBody(record.Edges.Entity, record.Value), MonitoringConfigured: configured != nil,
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
	if err := authorizeTarget(ctx, "library:update", httpapi.Target{Kind: httpapi.KindTV}); err != nil {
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
	ref := metadata.Ref{Source: tvdb.SourceID, Kind: metadata.Series, ID: record.Value}
	fetchStartedAt := time.Now()
	snapshot, err := app.tvAssembler.Assemble(ctx, ref)
	if err != nil {
		return httpapi.Reply{}, tvProviderProblem(err)
	}
	if _, err := tvassemble.Refresh(ctx, app.store, snapshot, fetchStartedAt); err != nil && !errors.Is(err, store.ErrTVRefreshStale) {
		if errors.Is(err, store.ErrTVRefreshConflict) {
			return httpapi.Reply{}, problem(http.StatusConflict, "conflict", "TVDB metadata conflicts with this series in the catalog.")
		}
		return httpapi.Reply{}, notFound(err, "TV series not found.")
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
	if err := authorizeTarget(ctx, "library:update", httpapi.Target{Kind: httpapi.KindTV}); err != nil {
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

func configuredTVProfile(ctx context.Context, c *ent.Client) (*ent.QualityProfile, error) {
	return c.QualityProfile.Query().Where(qualityprofile.NameEQ(tvMonitoringProfileName),
		qualityprofile.MediaKindEQ(qualityprofile.MediaKindTv)).Only(ctx)
}

func (app *App) setTVEpisodeMonitoring(ctx context.Context, series, episode string, monitored bool) (httpapi.Reply, error) {
	if err := authorizeTarget(ctx, "library:update", httpapi.Target{Kind: httpapi.KindTV}); err != nil {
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

func (app *App) listTVWanted(ctx context.Context, call httpapi.Call) (httpapi.Reply, error) {
	if err := authorizeTarget(ctx, "library:read", httpapi.Target{Kind: httpapi.KindTV}); err != nil {
		return httpapi.Reply{}, err
	}
	const scope = "tv-wanted\x00"
	limit := call.Limit
	if limit < 1 || limit > 500 {
		limit = 50
	}
	var after int64
	if call.Cursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(call.Cursor)
		value, found := strings.CutPrefix(string(raw), scope)
		id, parseErr := strconv.ParseInt(value, 10, 64)
		if err != nil || !found || parseErr != nil || id <= 0 {
			return httpapi.Reply{}, problem(http.StatusBadRequest, "cursor_mismatch", "Cursor does not match this list.")
		}
		after = id
	}
	result := gen.TVWantedPage{Items: []gen.TVWantedEpisode{}, NextCursor: nullable.NewNullNullable[string]()}
	now := app.clock()
	var last int64
	const batchSize = 100
	for {
		rows, err := app.store.Catalog.ItemSlot.Query().Where(itemslot.IDGT(after), itemslot.SlotDefinitionIDEQ(tvMonitoringSlotID),
			itemslot.MonitoredEQ(true), itemslot.CoverageNEQ(itemslot.CoverageComplete), itemslot.HasTitleSlotWith(titleslot.MonitoredEQ(true)),
			itemslot.HasItemWith(item.CatalogStateEQ(item.CatalogStateComplete), item.ReleaseAtLTE(now))).
			WithTitleSlot(withTVTitle).WithItem(func(query *ent.ItemQuery) {
			query.WithEpisodeInfo(func(info *ent.EpisodeInfoQuery) {
				info.WithSeason(func(season *ent.EntityQuery) { season.WithParent() })
			})
		}).Order(itemslot.ByID()).Limit(batchSize).All(ctx)
		if err != nil {
			return httpapi.Reply{}, err
		}
		for _, slot := range rows {
			after = slot.ID
			row := slot.Edges.Item
			info := row.Edges.EpisodeInfo
			episode := tvEpisodeBody(now, row, info, slot)
			if !episode.Wanted {
				continue
			}
			if len(result.Items) == limit {
				cursor := base64.RawURLEncoding.EncodeToString([]byte(scope + strconv.FormatInt(last, 10)))
				result.NextCursor = nullable.NewNullableWithValue(cursor)
				return response(http.StatusOK, result)
			}
			series := info.Edges.Season.Edges.Parent
			result.Items = append(result.Items, gen.TVWantedEpisode{SeriesId: strconv.FormatInt(series.ID, 10),
				SeriesTitle: series.Title, SeasonNumber: info.SeasonNumber, Episode: episode})
			last = slot.ID
		}
		if len(rows) < batchSize {
			return response(http.StatusOK, result)
		}
	}
}
