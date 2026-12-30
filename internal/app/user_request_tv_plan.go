package app

import (
	"context"
	"errors"
	"fmt"

	requestpolicy "github.com/gpdl49/bonnyread/internal/domain/request"
	request "github.com/gpdl49/bonnyread/internal/domain/request/model"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/episodeinfo"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
)

// tvRequestPlan describes work for an executor inside the same authorized
// transaction. SeriesID and SlotID identify the Title and TitleSlot to ensure;
// placement resolution, mutations and fulfilment attribution belong to that executor.
type tvRequestPlan struct {
	RequestedBy     string
	SeriesID        int64
	SlotID          string
	Preset          string
	IncludeSpecials bool
	SearchOnFulfil  bool
	FollowSeries    bool
	Seasons         []tvSeasonPlan
}

// The explicit all preset needs a season Follow(add=all, monitor=all)
// and a monitored ItemSlot for each listed episode in the requested slot.
type tvSeasonPlan struct {
	SeasonID   int64
	EpisodeIDs []int64
}

// planTVRequest reads only catalog identities and existing title settings.
// Other presets require different selection and Follow rules (DOM-082).
func planTVRequest(ctx context.Context, tx *store.Tx, intent request.Intent, preset string, searchOnFulfil bool) (*tvRequestPlan, error) {
	scope := intent.Scope()
	if intent.Status() != request.Pending || scope.Kind != "tv" || scope.EntityID <= 0 || preset != "all" {
		return nil, errors.New("TV planning requires a pending entity request and the explicit all preset")
	}
	c := tx.Catalog
	slot, err := c.SlotDefinition.Get(ctx, scope.SlotID)
	if err != nil {
		return nil, err
	}
	if slot.MediaKind != "tv" {
		return nil, errors.New("request slot is not a TV slot")
	}
	target, err := c.Entity.Get(ctx, scope.EntityID)
	if err != nil {
		return nil, err
	}
	seriesID := target.ID
	children := scope.ChildEntityIDs
	switch target.Kind {
	case entity.KindSeries:
	case entity.KindSeason:
		if target.ParentID == nil || len(children) != 0 {
			return nil, requestpolicy.NewProblem(422, "validation_failed", "A season target takes no child seasons.")
		}
		seriesID, children = *target.ParentID, []int64{target.ID}
	default:
		return nil, requestpolicy.NewProblem(422, "validation_failed", "Choose a series or season.")
	}
	if err := checkStandardRequestSeries(ctx, c, seriesID); err != nil {
		return nil, err
	}
	plan := &tvRequestPlan{RequestedBy: intent.RequestedBy(), SeriesID: seriesID, SlotID: scope.SlotID, Preset: preset,
		IncludeSpecials: scope.IncludeSpecials, SearchOnFulfil: searchOnFulfil, FollowSeries: len(children) == 0}
	if err := plan.loadSeasons(ctx, c, children); err != nil {
		return nil, err
	}
	return plan, nil
}

func checkStandardRequestSeries(ctx context.Context, c *ent.Client, seriesID int64) error {
	series, err := c.Entity.Query().Where(entity.IDEQ(seriesID), entity.KindEQ(entity.KindSeries), entity.ParentIDIsNil()).WithSeriesInfo().Only(ctx)
	if ent.IsNotFound(err) {
		return requestpolicy.BlockFulfilment(requestpolicy.RequestFulfilmentReasonCatalogRemoved, "The series metadata is incomplete.")
	}
	if err != nil {
		return err
	}
	const incomplete = "The series metadata is incomplete."
	switch series.CatalogState {
	case entity.CatalogStateComplete:
	case entity.CatalogStateStub:
		return requestpolicy.DeferFulfilment(requestpolicy.RequestFulfilmentReasonMetadataIncomplete, incomplete)
	default:
		return requestpolicy.BlockFulfilment(requestpolicy.RequestFulfilmentReasonCatalogRemoved, incomplete)
	}
	identities, err := c.ExternalID.Query().Where(externalid.EntityIDEQ(seriesID), externalid.ProviderEQ("tvdb"), externalid.NamespaceEQ("series"), externalid.StateEQ(externalid.StateActive)).Count(ctx)
	if err != nil {
		return err
	}
	if identities != 1 || series.Edges.SeriesInfo == nil {
		return requestpolicy.BlockFulfilment(requestpolicy.RequestFulfilmentReasonUnsupportedSeries, "The series needs one active TVDB identity.")
	}
	standard := series.Edges.SeriesInfo.SuggestedSeriesType == "standard"
	libraryTitle, err := c.Title.Query().Where(title.EntityIDEQ(seriesID)).Only(ctx)
	if err != nil && !ent.IsNotFound(err) {
		return err
	}
	if libraryTitle != nil {
		standard = libraryTitle.Kind == title.KindSeries && libraryTitle.MediaKind == title.MediaKindTv && libraryTitle.SeriesType != nil && *libraryTitle.SeriesType == title.SeriesTypeStandard && (libraryTitle.UseSceneNumbering == nil || !*libraryTitle.UseSceneNumbering)
	}
	if !standard {
		return requestpolicy.BlockFulfilment(requestpolicy.RequestFulfilmentReasonUnsupportedSeries, "Only series with standard numbering can be requested.")
	}

	return nil
}

// loadSeasons returns a deferred error for stubs only after it has checked the
// rest of the scope, so that a refusal takes precedence.
func (plan *tvRequestPlan) loadSeasons(ctx context.Context, c *ent.Client, children []int64) error {
	q := c.Entity.Query().Where(entity.ParentIDEQ(plan.SeriesID), entity.KindEQ(entity.KindSeason))
	if len(children) > 0 {
		q.Where(entity.IDIn(children...))
	}
	seasons, err := q.Order(entity.ByNumber(), entity.ByID()).All(ctx)
	if err != nil {
		return err
	}
	if len(children) > 0 && len(seasons) != len(children) {
		return requestpolicy.NewProblem(422, "validation_failed", "A requested season does not belong to this series.")
	}
	var waiting error
	var ids []int64
	indices := make(map[int64]int)
	seasonNumbers := make(map[int64]int)
	for _, s := range seasons {
		if s.Number == nil || *s.Number < 0 {
			return fmt.Errorf("invalid season numbering for entity %d", s.ID)
		}
		if *s.Number == 0 && !plan.IncludeSpecials {
			if len(children) > 0 {
				return requestpolicy.NewProblem(422, "validation_failed", "Requesting specials requires includeSpecials.")
			}
			continue
		}
		const incomplete = "A season in this scope has incomplete metadata."
		switch s.CatalogState {
		case entity.CatalogStateComplete:
		case entity.CatalogStateStub:
			waiting = requestpolicy.DeferFulfilment(requestpolicy.RequestFulfilmentReasonMetadataIncomplete, incomplete)
		default:
			return requestpolicy.BlockFulfilment(requestpolicy.RequestFulfilmentReasonCatalogRemoved, incomplete)
		}
		indices[s.ID] = len(plan.Seasons)
		seasonNumbers[s.ID] = *s.Number
		ids = append(ids, s.ID)
		plan.Seasons = append(plan.Seasons, tvSeasonPlan{SeasonID: s.ID})
	}
	if len(ids) == 0 {
		return nil
	}
	// Check both sides of membership so a stale container cannot move an
	// episode into or out of scope. Standard episode numbers are unique per season.
	items, err := c.Item.Query().Where(item.Or(item.ContainerIDIn(ids...), item.HasEpisodeInfoWith(episodeinfo.SeasonIDIn(ids...)))).
		WithEpisodeInfo().Order(item.ByEpisodeInfoField(episodeinfo.FieldEpisodeNumber), item.ByID()).All(ctx)
	if err != nil {
		return err
	}
	for _, ep := range items {
		const incomplete = "An episode in this scope has incomplete metadata."
		switch ep.CatalogState {
		case item.CatalogStateComplete:
		case item.CatalogStateStub:
			waiting = requestpolicy.DeferFulfilment(requestpolicy.RequestFulfilmentReasonMetadataIncomplete, incomplete)
			continue
		default:
			return requestpolicy.BlockFulfilment(requestpolicy.RequestFulfilmentReasonCatalogRemoved, incomplete)
		}
		info := ep.Edges.EpisodeInfo
		if ep.ContainerID == nil || ep.Kind != item.KindEpisode || info == nil || info.SeasonID != *ep.ContainerID || info.UnverifiedScene || info.EpisodeNumber <= 0 || seasonNumbers[info.SeasonID] != info.SeasonNumber {
			return requestpolicy.BlockFulfilment(requestpolicy.RequestFulfilmentReasonUnsupportedSeries, incomplete)
		}
		season := &plan.Seasons[indices[info.SeasonID]]
		season.EpisodeIDs = append(season.EpisodeIDs, ep.ID)
	}
	return waiting
}
