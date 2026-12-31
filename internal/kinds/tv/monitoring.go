package tv

import (
	"context"
	"errors"
	"github.com/gpdl49/bonnyread/internal/domain/library"
	"net/http"
	"strconv"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/model"

	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"

	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"

	"github.com/gpdl49/bonnyread/internal/domain/metadata"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/refresh"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tvdb"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfilelink"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/episodeinfo"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/qualityprofile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotprofile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
)

func SeriesRecord(ctx context.Context, catalog *ent.Client, seriesID int64) (*ent.ExternalID, error) {
	row, err := catalog.ExternalID.Query().Where(externalid.ProviderEQ(string(tvdb.SourceID)),
		externalid.NamespaceEQ(string(metadata.Series)), externalid.StateNEQ(externalid.StateMerged), externalid.EntityIDEQ(seriesID),
		externalid.HasEntityWith(entity.KindEQ(entity.KindSeries))).WithEntity().Order(externalid.ByState(), externalid.ByID()).First(ctx)
	return row, notFound(err, "TV series not found.")
}

func (s *Catalogue) ReadSeriesDetails(ctx context.Context, seriesID int64) (library.TVSeriesDetails, error) {
	catalog := s.db.Catalog
	record, err := SeriesRecord(ctx, catalog, seriesID)
	if err != nil {
		return library.TVSeriesDetails{}, err
	}
	configured, err := catalog.RootFolder.Get(ctx, MonitoringRootID)
	if err != nil && !ent.IsNotFound(err) {
		return library.TVSeriesDetails{}, err
	}
	seriesType, err := tvSeriesTypeState(ctx, catalog, seriesID)
	if err != nil {
		return library.TVSeriesDetails{}, err
	}
	titles, err := SeriesTitleIDs(ctx, catalog, seriesID)
	if err != nil {
		return library.TVSeriesDetails{}, err
	}
	result := library.TVSeriesDetails{
		Series: library.TVSeries{Entity: record.Edges.Entity, TVDBID: record.Value, TitleID: titles[seriesID]}, MonitoringConfigured: configured != nil,
		Seasons: []library.TVSeason{}, SeriesType: seriesType,
	}
	seasons, err := catalog.Entity.Query().Where(entity.ParentIDEQ(seriesID), entity.KindEQ(entity.KindSeason)).
		Order(entity.ByNumber(), entity.ByID()).All(ctx)
	if err != nil {
		return library.TVSeriesDetails{}, err
	}
	bySeason := make(map[int64]int, len(seasons))
	for _, row := range seasons {
		bySeason[row.ID] = len(result.Seasons)
		result.Seasons = append(result.Seasons, library.TVSeason{
			ID: strconv.FormatInt(row.ID, 10), Number: *row.Number, Title: row.Title, Episodes: []library.TVEpisode{},
		})
	}
	episodes, err := catalog.EpisodeInfo.Query().Where(episodeinfo.HasSeasonWith(entity.ParentIDEQ(seriesID)),
		episodeinfo.HasItemWith(item.CatalogStateEQ(item.CatalogStateComplete))).WithItem().Order(episodeinfo.ByEpisodeNumber()).All(ctx)
	if err != nil {
		return library.TVSeriesDetails{}, err
	}
	slots, err := catalog.ItemSlot.Query().Where(itemslot.SlotDefinitionIDEQ(MonitoringSlotID),
		itemslot.HasItemWith(item.HasContainerWith(entity.ParentIDEQ(seriesID)))).WithTitleSlot(WithTitle).All(ctx)
	if err != nil {
		return library.TVSeriesDetails{}, err
	}
	byEpisode := make(map[int64]*ent.ItemSlot, len(slots))
	slotIDs := make([]int64, 0, len(slots))
	for _, slot := range slots {
		byEpisode[slot.ItemID] = slot
		slotIDs = append(slotIDs, slot.ID)
	}
	links, err := catalog.CatalogFileLink.Query().Where(catalogfilelink.ItemSlotIDIn(slotIDs...),
		catalogfilelink.HasFileWith(catalogfile.StateEQ(catalogfile.StatePresent))).
		Order(catalogfilelink.ByFileID()).All(ctx)
	if err != nil {
		return library.TVSeriesDetails{}, err
	}
	filesBySlot := make(map[int64][]int64)
	for _, link := range links {
		filesBySlot[link.ItemSlotID] = append(filesBySlot[link.ItemSlotID], link.FileID)
	}
	now := s.now()
	for _, episode := range episodes {
		if index, ok := bySeason[episode.SeasonID]; ok {
			season := &result.Seasons[index]
			view := EpisodeView(now, episode.Edges.Item, episode, byEpisode[episode.ID])
			if view.ItemSlotID != nil {
				view.FileIDs = filesBySlot[*view.ItemSlotID]
			}
			season.Episodes = append(season.Episodes, view)
		}
	}
	return result, nil
}

func (s *Catalogue) RefreshSeries(ctx context.Context, seriesID int64, run func(context.Context, *ent.MetadataRefresh) (refresh.Result, error)) (library.TVSeriesDetails, error) {
	record, err := SeriesRecord(ctx, s.db.Catalog, seriesID)
	if err != nil {
		return library.TVSeriesDetails{}, err
	}
	if record.State != externalid.StateActive {
		return library.TVSeriesDetails{}, problem(http.StatusConflict, "conflict", "This series was removed from TVDB. Re-link it to resume refresh.")
	}
	// Manual refresh runs the planner's refresh in the interactive lane
	// (MET-077) and reschedules the root.
	root, err := metadatarepo.New(s.db).RefreshRoot(ctx, string(tvdb.SourceID), string(metadata.Series), record.Value)
	if ent.IsNotFound(err) {
		now := s.now()
		if _, err := metadatarepo.New(s.db).EnsureRefreshRoot(ctx, metadatarepo.RefreshRootInput{Source: string(tvdb.SourceID),
			Kind: string(metadata.Series), ID: record.Value, EntityID: seriesID, Policy: string(refresh.TVContinuing),
			NextDueAt: now}); err != nil {
			return library.TVSeriesDetails{}, err
		}
		root, err = metadatarepo.New(s.db).RefreshRoot(ctx, string(tvdb.SourceID), string(metadata.Series), record.Value)
	}
	if err != nil {
		return library.TVSeriesDetails{}, err
	}
	result, err := run(metadata.WithLane(ctx, metadata.LaneInteractive), root)
	if err != nil {
		return library.TVSeriesDetails{}, err
	}
	switch result.Outcome {
	case refresh.OutcomeApplied, refresh.OutcomeUnchanged, refresh.OutcomeStale:
	case refresh.OutcomeConflict:
		return library.TVSeriesDetails{}, problem(http.StatusConflict, "conflict", "TVDB metadata conflicts with this series in the catalog.")
	default:
		return library.TVSeriesDetails{}, ProviderProblem(result.Err)
	}
	survivor, err := metadatarepo.FindIdentity(ctx, s.db.Catalog, "tvdb", "series", record.Value)
	if err == nil && survivor != nil {
		seriesID = *survivor.EntityID
	}
	return s.ReadSeriesDetails(ctx, seriesID)
}

// tvSeriesTypeState reports the series type in use, which is the TV Title's
// stored choice or standard, beside the catalog suggestion and its origin
// (DOM-016, MET-021, MET-031). The suggestion is never applied here.
func tvSeriesTypeState(ctx context.Context, catalog *ent.Client, seriesID int64) (library.TVSeriesTypeState, error) {
	info, err := catalog.SeriesInfo.Get(ctx, seriesID)
	if err != nil {
		return library.TVSeriesTypeState{}, notFound(err, "TV series not found.")
	}
	state := library.TVSeriesTypeState{Selected: title.SeriesTypeStandard,
		Suggested: info.SuggestedSeriesType}
	if info.SuggestedSeriesTypeOrigin != nil {
		origin := *info.SuggestedSeriesTypeOrigin
		state.SuggestionOrigin = &origin
	}
	libraryTitle, err := catalog.Title.Query().Where(title.EntityIDEQ(seriesID), title.MediaKindEQ(title.MediaKindTv)).Only(ctx)
	if err != nil && !ent.IsNotFound(err) {
		return library.TVSeriesTypeState{}, err
	}
	if libraryTitle != nil && libraryTitle.SeriesType != nil {
		state.Selected = *libraryTitle.SeriesType
	}
	return state, nil
}

// setTVSeriesType stores the user's standard or daily choice (MET-021). The
// choice changes how wanted episodes are searched, matched and imported from
// now on; files already in the library keep their names.
func (s *Catalogue) SetSeriesType(ctx context.Context, seriesID int64, choice string) (library.TVSeriesDetails, error) {
	seriesType := title.SeriesType(choice)
	if seriesType != title.SeriesTypeStandard && seriesType != title.SeriesTypeDaily {
		return library.TVSeriesDetails{}, problem(http.StatusBadRequest, "validation_failed", "Choose standard or daily.")
	}
	err := s.db.Transact(ctx, func(tx *store.Tx) error {
		if _, err := SeriesRecord(ctx, tx.Catalog, seriesID); err != nil {
			return err
		}
		_, err := tvcatalog.SetTVSeriesType(ctx, tx, seriesID, seriesType)
		return notFound(err, "TV series not found.")
	})
	if err != nil {
		return library.TVSeriesDetails{}, err
	}
	return s.ReadSeriesDetails(ctx, seriesID)
}

// ConfiguredPlacement supplies the P1 slot, root and series path used
// when the series has no existing placement.
func ConfiguredPlacement(seriesID int64, tvdbID string) model.TVMonitoringInput {
	return model.TVMonitoringInput{SeriesID: seriesID, SlotDefinitionID: MonitoringSlotID,
		RootFolderID: MonitoringRootID, Path: "tvdb-" + tvdbID}
}

// ConfiguredProfile is the profile new placements in the P1 TV slot use:
// the slot's default TV profile when one is linked (PRF-084), else the
// built-in TV profile.
func ConfiguredProfile(ctx context.Context, c *ent.Client) (*ent.QualityProfile, error) {
	link, err := c.SlotProfile.Query().Where(slotprofile.MediaKindEQ(slotprofile.MediaKindTv), slotprofile.SlotEQ(MonitoringSlotID)).
		WithQualityProfile().Only(ctx)
	if err == nil {
		return link.Edges.QualityProfile, nil
	}
	if !ent.IsNotFound(err) {
		return nil, err
	}
	return c.QualityProfile.Query().Where(qualityprofile.NameEQ(MonitoringProfileName),
		qualityprofile.MediaKindEQ(qualityprofile.MediaKindTv)).Only(ctx)
}

func (s *Catalogue) SetEpisodeMonitoring(ctx context.Context, seriesID, episodeID int64, monitored bool, inspect func(*ent.RootFolder) string, resolveHolds func(context.Context, *store.Tx, ...int64) error) (library.TVEpisode, error) {
	var result library.TVEpisode
	err := s.db.Transact(ctx, func(tx *store.Tx) error {
		record, err := SeriesRecord(ctx, tx.Catalog, seriesID)
		if err != nil {
			return err
		}
		input := ConfiguredPlacement(seriesID, record.Value)
		input.EpisodeID, input.Monitored = episodeID, monitored
		if monitored {
			root, err := tx.Catalog.RootFolder.Get(ctx, MonitoringRootID)
			if ent.IsNotFound(err) {
				return problem(http.StatusConflict, "conflict", "Configure the TV library directory before monitoring an episode.")
			}
			if err != nil {
				return err
			}
			if inspect(root) != "" {
				return problem(http.StatusConflict, "conflict", "The configured TV library directory is unavailable.")
			}
			profile, err := ConfiguredProfile(ctx, tx.Catalog)
			if err != nil {
				return err
			}
			input.QualityProfileID = profile.ID
		}
		slot, changed, err := tvcatalog.SetTVEpisodeMonitoring(ctx, tx, input)
		if errors.Is(err, model.ErrTVEpisodeNotInSeries) {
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
			slot, err = tx.Catalog.ItemSlot.Query().Where(itemslot.IDEQ(slot.ID)).WithTitleSlot(WithTitle).Only(ctx)
			if err != nil {
				return err
			}
		}
		result = EpisodeView(s.now(), info.Edges.Item, info, slot)
		if !changed {
			return nil
		}
		// Holds covering the episode are re-evaluated (EVL-079).
		if err := resolveHolds(ctx, tx, slot.ID); err != nil {
			return err
		}
		return tx.Publish(ctx, "tv", "item_slot.monitoring_changed", map[string]any{
			"type": "item_slot.monitoring_changed", "item": result.ID, "slot": slot.SlotDefinitionID,
			"old": !result.Monitored, "new": result.Monitored, "cause": "manual", "version": slot.Version,
		})
	})
	if err != nil {
		return library.TVEpisode{}, err
	}
	return result, nil
}

func WithTitle(query *ent.TitleSlotQuery) { query.WithTitle() }

func EpisodeView(now time.Time, row *ent.Item, info *ent.EpisodeInfo, slot *ent.ItemSlot) library.TVEpisode {
	episode := library.TVEpisode{ID: strconv.FormatInt(row.ID, 10), Title: row.Title, Number: info.EpisodeNumber,
		AbsoluteNumber: info.AbsoluteNumber, AirDate: info.AirDate, ReleaseAt: row.ReleaseAt}
	if slot == nil {
		return episode
	}
	episode.Monitored = slot.Monitored
	episode.SearchHold, episode.ItemSlotID = slot.SearchHold, &slot.ID
	coverage := slot.Coverage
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

// SeriesTitleIDs maps series entity IDs to their library Titles; a series
// without a Title is absent.
func SeriesTitleIDs(ctx context.Context, catalog *ent.Client, entityIDs ...int64) (map[int64]int64, error) {
	out := make(map[int64]int64, len(entityIDs))
	if len(entityIDs) == 0 {
		return out, nil
	}
	rows, err := catalog.Title.Query().Where(title.EntityIDIn(entityIDs...)).All(ctx)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		out[*row.EntityID] = row.ID
	}
	return out, nil
}

func notFound(err error, detail string) error {
	if ent.IsNotFound(err) {
		return problem(http.StatusNotFound, "not_found", detail)
	}
	return err
}
