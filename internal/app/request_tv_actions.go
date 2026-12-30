package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"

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

// The TVSearch row pins the episode and slot. Keep the approved placement and
// numbering in the job so a later catalog or root change cannot retarget it.
type tvRequestSearchScope struct {
	Root     string `json:"root"`
	SeriesID int64  `json:"seriesId,string"`
	SeasonID int64  `json:"seasonId,string"`
	Season   int    `json:"season"`
	Episode  int    `json:"episode"`
}

func requestTVSearchScope(slot *ent.ItemSlot) tvRequestSearchScope {
	placement := slot.Edges.TitleSlot
	info := slot.Edges.Item.Edges.EpisodeInfo
	return tvRequestSearchScope{Root: placement.RootFolderID, SeriesID: valueOf(placement.Edges.Title.EntityID),
		SeasonID: info.SeasonID, Season: info.SeasonNumber, Episode: info.EpisodeNumber}
}

func (scope tvRequestSearchScope) matches(ctx context.Context, c *ent.Client, slot *ent.ItemSlot) (bool, error) {
	if valueOf(slot.Edges.TitleSlot.Edges.Title.SeriesType) != title.SeriesTypeStandard ||
		scope != requestTVSearchScope(slot) || valueOf(slot.Edges.Item.ContainerID) != scope.SeasonID {
		return false, nil
	}
	return c.Entity.Query().Where(entity.IDEQ(scope.SeasonID), entity.KindEQ(entity.KindSeason),
		entity.CatalogStateEQ(entity.CatalogStateComplete), entity.NumberEQ(scope.Season),
		entity.HasParentWith(entity.IDEQ(scope.SeriesID), entity.KindEQ(entity.KindSeries),
			entity.CatalogStateEQ(entity.CatalogStateComplete))).Exist(ctx)
}

func (app *App) queueRequestTVSearch(ctx context.Context, tx *store.Tx, id int64) error {
	query := tx.Catalog.ItemSlot.Query().Where(itemslot.IDEQ(id))
	withTVSearchSlot(query)
	slot, err := query.Only(ctx)
	if err != nil {
		return err
	}
	if !eligibleTVSearch(slot, app.clock()) {
		return nil
	}
	scope := requestTVSearchScope(slot)
	active, err := requestpolicy.HasActiveTVSearch(ctx, tx, id, managed.IndexerSearchTTL, func(searchID string) (bool, error) {
		return app.matchesActiveTVRequestSearch(ctx, tx, searchID, scope)
	})
	if err != nil || active {
		return err
	}
	search, err := tx.QueueTVSearch(ctx, id)
	if err != nil {
		return err
	}
	_, err = app.enqueue(ctx, tx, workArgs{Action: tvSearchAction, Target: search.ID,
		Owner: app.server.OwnerName, TVRequestScope: &scope}, 0)
	return err
}

func (app *App) matchesActiveTVRequestSearch(ctx context.Context, tx *store.Tx, searchID string, scope tvRequestSearchScope) (bool, error) {
	jobs, err := app.store.Queue.JobListTx(ctx, tx.SQL, river.NewJobListParams().Kinds(workArgs{}.Kind()).First(1).
		States(rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRetryable,
			rivertype.JobStateScheduled, rivertype.JobStateRunning).
		Where("args ->> 'action' = @action AND args ->> 'target' = @target",
			river.NamedArgs{"action": tvSearchAction, "target": searchID}))
	if err != nil {
		return false, err
	}
	for _, job := range jobs.Jobs {
		var args workArgs
		if err := json.Unmarshal(job.EncodedArgs, &args); err != nil {
			return false, err
		}
		if args.TVRequestScope != nil && *args.TVRequestScope == scope {
			return true, nil
		}
	}
	return false, nil
}
