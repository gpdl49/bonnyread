package tv

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"

	"context"
	"net/http"
	"strconv"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
)

func (s *Search) SeasonSearchArgs(ctx context.Context, catalog *ent.Client, series, season, requester string) (workflow.Args, error) {
	seriesID, err := ParseCatalogID(series)
	if err != nil {
		return workflow.Args{}, err
	}
	seasonID, err := ParseCatalogID(season)
	if err != nil {
		return workflow.Args{}, err
	}
	if err := tvSeasonBelongsToSeries(ctx, catalog, seriesID, seasonID); err != nil {
		return workflow.Args{}, err
	}
	placement, err := catalog.TitleSlot.Query().Where(titleslot.SlotDefinitionIDEQ(MonitoringSlotID),
		titleslot.HasTitleWith(title.KindEQ(title.KindSeries), title.MediaKindEQ(title.MediaKindTv), title.EntityIDEQ(seriesID))).Only(ctx)
	if ent.IsNotFound(err) {
		if err := s.authorize(ctx, SearchPermission, access.Target{Kind: access.KindTV}); err != nil {
			return workflow.Args{}, err
		}
		return workflow.Args{}, SeasonSearchConflict()
	}
	if err != nil {
		return workflow.Args{}, err
	}
	if err := AuthorizeSeasonPlacement(ctx, catalog, placement, s.authorize); err != nil {
		return workflow.Args{}, err
	}
	return workflow.Args{Action: workflow.TVSeasonSearchAction, Target: season, Requester: requester,
		TVSeasonPlacement: strconv.FormatInt(placement.ID, 10), TVSeasonRoot: placement.RootFolderID}, nil
}

func tvSeasonBelongsToSeries(ctx context.Context, catalog *ent.Client, series, season int64) error {
	found, err := catalog.Entity.Query().Where(entity.IDEQ(season), entity.KindEQ(entity.KindSeason), entity.ParentIDEQ(series)).Exist(ctx)
	if err == nil && !found {
		return problem(http.StatusNotFound, "not_found", "TV season not found in this series.")
	}
	return err
}

func (s *Search) AuthorizeSeasonSearchJob(ctx context.Context, catalog *ent.Client, args workflow.Args, requester string) error {
	if args.Requester == "" || args.Requester != requester {
		return SeasonSearchNotFound()
	}
	id, season, err := SeasonSearchIDs(args)
	if err != nil {
		return err
	}
	placement, err := catalog.TitleSlot.Query().Where(titleslot.IDEQ(id), titleslot.RootFolderIDEQ(args.TVSeasonRoot)).
		WithTitle().Only(ctx)
	if ent.IsNotFound(err) {
		return SeasonSearchNotFound()
	}
	if err != nil {
		return err
	}
	if err := AuthorizeSeasonPlacement(ctx, catalog, placement, s.authorize); err != nil {
		return err
	}
	if valueOf(placement.Edges.Title.SeriesType) == title.SeriesTypeDaily {
		return SeasonSearchNotFound()
	}
	return tvSeasonBelongsToSeries(ctx, catalog, valueOf(placement.Edges.Title.EntityID), season)
}

func (s *Search) CreateSeasonSearch(ctx context.Context, tx *store.Tx, args workflow.Args) (*rivertype.JobRow, error) {
	placement, season, err := SeasonSearchIDs(args)
	if err != nil {
		return nil, err
	}
	if err := tx.Catalog.ItemSlot.Update().Where(itemslot.TitleSlotIDEQ(placement), itemslot.MonitoredEQ(true),
		itemslot.SearchHoldEQ(true), itemslot.HasItemWith(item.KindEQ(item.KindEpisode), item.ContainerIDEQ(season))).
		SetSearchHold(false).AddVersion(1).Exec(ctx); err != nil {
		return nil, err
	}
	if _, err := s.ReadSeasonEvaluation(ctx, tx.Catalog, placement, season, s.clock(), ""); err != nil {
		return nil, err
	}
	args.Owner = s.owner()
	job, err := s.enqueue(ctx, tx, args, 0)
	if err != nil {
		return nil, err
	}
	return job, nil
}

func ScopeSeasonReplay(key, hash string, args workflow.Args) (string, string) {
	if key != "" {
		// Operation keys are stored in a shared table. Scope the key to the
		// requester and bind replay to the resolved placement and root.
		key = "tv-season:" + args.Requester + ":" + key
		hash += ":" + args.TVSeasonPlacement + ":" + args.TVSeasonRoot
	}
	return key, hash
}

func (s *Search) ReadSeasonSearchJob(ctx context.Context, jobID, requester string) (*rivertype.JobRow, error) {
	id, err := ParseCatalogID(jobID)
	if err != nil {
		return nil, err
	}
	job, err := s.db.Queue.JobGet(ctx, id)
	if errors.Is(err, rivertype.ErrNotFound) {
		return nil, SeasonSearchNotFound()
	}
	if err != nil {
		return nil, err
	}
	var args workflow.Args
	if job.Kind != args.Kind() || json.Unmarshal(job.EncodedArgs, &args) != nil || args.Action != workflow.TVSeasonSearchAction {
		return nil, SeasonSearchNotFound()
	}
	if err := s.AuthorizeSeasonSearchJob(ctx, s.db.Catalog, args, requester); err != nil {
		return nil, err
	}
	if time.Since(job.CreatedAt) > managed.IndexerSearchTTL {
		return nil, problem(http.StatusUnprocessableEntity, "search_expired", "Season search results have expired.")
	}
	return job, nil
}
func (*Search) ScopeSeasonReplay(key, hash string, args workflow.Args) (string, string) {
	return ScopeSeasonReplay(key, hash, args)
}
