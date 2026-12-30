package tv

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"

	"context"
	"encoding/json"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	requestpolicy "github.com/gpdl49/bonnyread/internal/domain/request"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
)

func RequestSearchScope(slot *ent.ItemSlot) workflow.TVRequestSearchScope {
	placement := slot.Edges.TitleSlot
	info := slot.Edges.Item.Edges.EpisodeInfo
	return workflow.TVRequestSearchScope{Root: placement.RootFolderID, SeriesID: valueOf(placement.Edges.Title.EntityID),
		SeasonID: info.SeasonID, Season: info.SeasonNumber, Episode: info.EpisodeNumber}
}

func matchesRequestSearchScope(ctx context.Context, c *ent.Client, slot *ent.ItemSlot, scope workflow.TVRequestSearchScope) (bool, error) {
	if valueOf(slot.Edges.TitleSlot.Edges.Title.SeriesType) != title.SeriesTypeStandard ||
		scope != RequestSearchScope(slot) || valueOf(slot.Edges.Item.ContainerID) != scope.SeasonID {
		return false, nil
	}
	return c.Entity.Query().Where(entity.IDEQ(scope.SeasonID), entity.KindEQ(entity.KindSeason),
		entity.CatalogStateEQ(entity.CatalogStateComplete), entity.NumberEQ(scope.Season),
		entity.HasParentWith(entity.IDEQ(scope.SeriesID), entity.KindEQ(entity.KindSeries),
			entity.CatalogStateEQ(entity.CatalogStateComplete))).Exist(ctx)
}

func (s *Search) QueueRequestSearch(ctx context.Context, tx *store.Tx, id int64) error {
	query := tx.Catalog.ItemSlot.Query().Where(itemslot.IDEQ(id))
	WithSearchSlot(query)
	slot, err := query.Only(ctx)
	if err != nil {
		return err
	}
	if slot.Coverage == itemslot.CoverageComplete || !EligibleSearch(slot, s.clock()) {
		return nil
	}
	scope := RequestSearchScope(slot)
	active, err := requestpolicy.HasActiveTVSearch(ctx, tx, id, managed.IndexerSearchTTL, func(searchID string) (bool, error) {
		return s.matchesActiveTVRequestSearch(ctx, tx, searchID, scope)
	})
	if err != nil || active {
		return err
	}
	search, err := tvcatalog.QueueTVSearch(ctx, tx, id)
	if err != nil {
		return err
	}
	_, err = s.enqueue(ctx, tx, workflow.Args{Action: tvSearchAction, Target: search.ID,
		Owner: s.owner(), Automatic: true, TVRequestScope: &scope}, 0)
	return err
}

func (s *Search) matchesActiveTVRequestSearch(ctx context.Context, tx *store.Tx, searchID string, scope workflow.TVRequestSearchScope) (bool, error) {
	jobs, err := s.db.Queue.JobListTx(ctx, tx.SQL, river.NewJobListParams().Kinds(workflow.Args{}.Kind()).First(1).
		States(rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRetryable,
			rivertype.JobStateScheduled, rivertype.JobStateRunning).
		Where("args ->> 'action' = @action AND args ->> 'target' = @target",
			river.NamedArgs{"action": tvSearchAction, "target": searchID}))
	if err != nil {
		return false, err
	}
	for _, job := range jobs.Jobs {
		var args workflow.Args
		if err := json.Unmarshal(job.EncodedArgs, &args); err != nil {
			return false, err
		}
		if args.TVRequestScope != nil && *args.TVRequestScope == scope {
			return true, nil
		}
	}
	return false, nil
}
