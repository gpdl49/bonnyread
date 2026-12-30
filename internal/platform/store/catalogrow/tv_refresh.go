package catalogrow

import (
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"

	"context"
	"fmt"
	"strconv"
)

type TVRefreshSnapshot struct {
	Seasons     []*ent.Entity
	Episodes    []*ent.Item
	SeasonByID  map[int64]*ent.Entity
	EpisodeByID map[int64]*ent.Item
	SeasonByRow map[int64]*ent.Entity
}

func ReadTVRefreshSnapshot(ctx context.Context, catalog *ent.Client, series *ent.Entity) (*TVRefreshSnapshot, error) {
	rows := &TVRefreshSnapshot{
		SeasonByID: map[int64]*ent.Entity{}, EpisodeByID: map[int64]*ent.Item{}, SeasonByRow: map[int64]*ent.Entity{},
	}
	inSeries := entity.And(entity.KindEQ(entity.KindSeason), entity.ParentIDEQ(series.ID))
	var err error
	if rows.Seasons, err = catalog.Entity.Query().Where(inSeries).All(ctx); err != nil {
		return nil, err
	}
	if rows.Episodes, err = catalog.Item.Query().Where(item.KindEQ(item.KindEpisode), item.HasContainerWith(inSeries)).
		WithEpisodeInfo().All(ctx); err != nil {
		return nil, err
	}
	nodes := make(map[int64]*ent.Item, len(rows.Episodes))
	for _, node := range rows.Episodes {
		if node.Edges.EpisodeInfo == nil {
			return nil, fmt.Errorf("catalog episode %d has no episode info", node.ID)
		}
		nodes[node.ID] = node
	}
	for _, season := range rows.Seasons {
		rows.SeasonByRow[season.ID] = season
	}
	active := externalid.And(externalid.ProviderEQ("tvdb"), externalid.StateEQ(externalid.StateActive))
	ids, err := catalog.ExternalID.Query().Where(active, externalid.Or(
		externalid.And(externalid.NamespaceEQ(entity.KindSeason.String()), externalid.HasEntityWith(inSeries)),
		externalid.And(externalid.NamespaceEQ(item.KindEpisode.String()), externalid.HasItemWith(item.HasContainerWith(inSeries))),
	)).All(ctx)
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		value, err := strconv.ParseInt(id.Value, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("catalog has an invalid TVDB %s ID: %w", id.Namespace, err)
		}
		if id.EntityID != nil {
			rows.SeasonByID[value] = rows.SeasonByRow[*id.EntityID]
		} else if node := nodes[*id.ItemID]; node != nil {
			rows.EpisodeByID[value] = node
		}
	}
	return rows, nil
}
