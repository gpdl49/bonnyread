package store

import (
	"context"
	"errors"

	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
)

var (
	ErrTVRootKindMismatch = errors.New("root_kind_mismatch")
	ErrTVRootSlotMismatch = errors.New("root_slot_mismatch")
)

type TVSeriesInput = catalogrow.TVSeriesInput

func (store *Store) CreateTVSeries(ctx context.Context, input TVSeriesInput) (*ent.Entity, error) {
	var series *ent.Entity
	err := store.Transact(ctx, func(tx *Tx) (err error) {
		series, err = catalogrow.CreateTVSeries(ctx, tx.Catalog, input)
		return err
	})
	if err != nil {
		return nil, err
	}
	return series, nil
}

type TVSeasonInput = catalogrow.TVSeasonInput

func (store *Store) CreateTVSeason(ctx context.Context, input TVSeasonInput) (*ent.Entity, error) {
	var season *ent.Entity
	err := store.Transact(ctx, func(tx *Tx) error {
		series, err := tx.Catalog.Entity.Query().Where(entity.IDEQ(input.SeriesID), entity.KindEQ(entity.KindSeries)).Only(ctx)
		if err != nil {
			return err
		}
		season, err = catalogrow.CreateTVSeason(ctx, tx.Catalog, series, input)
		return err
	})
	if err != nil {
		return nil, err
	}
	return season, nil
}

type TVEpisodeInput = catalogrow.TVEpisodeInput

func (store *Store) CreateTVEpisode(ctx context.Context, input TVEpisodeInput) (*ent.EpisodeInfo, error) {
	if input.TVDBAiring != nil {
		if input.ReleaseAt != nil {
			return nil, errors.New("TV episode has both a release instant and a TVDB airing schedule")
		}
		releaseAt, err := input.TVDBAiring.ReleaseAt(input.AirDate)
		if err != nil {
			return nil, err
		}
		input.ReleaseAt = releaseAt
	}
	var episode *ent.EpisodeInfo
	err := store.Transact(ctx, func(tx *Tx) error {
		season, err := tx.Catalog.Entity.Query().Where(entity.IDEQ(input.SeasonID), entity.KindEQ(entity.KindSeason),
			entity.HasParentWith(entity.KindEQ(entity.KindSeries))).Only(ctx)
		if err != nil {
			return err
		}
		impact := AvailabilityImpact{Seasons: []AvailabilitySeason{{ID: season.ID, SeriesID: *season.ParentID, Specials: *season.Number == 0}}}
		if err := tx.BeforeAvailabilityChange(ctx, impact); err != nil {
			return err
		}
		episode, err = catalogrow.CreateTVEpisode(ctx, tx.Catalog, season, input)
		return err
	})
	if err != nil {
		return nil, err
	}
	return episode, nil
}

func (store *Store) TVSeriesByTVDBID(ctx context.Context, tvdbID int64) (*ent.Entity, error) {
	return store.Catalog.ExternalID.Query().Where(catalogrow.TVDBIdentity(entity.KindSeries.String(), tvdbID)).
		QueryEntity().Where(entity.KindEQ(entity.KindSeries)).Only(ctx)
}

func (store *Store) TVEpisodeByTVDBID(ctx context.Context, tvdbID int64) (*ent.EpisodeInfo, error) {
	return store.Catalog.ExternalID.Query().Where(catalogrow.TVDBIdentity(item.KindEpisode.String(), tvdbID)).
		QueryItem().Where(item.KindEQ(item.KindEpisode)).QueryEpisodeInfo().WithItem().Only(ctx)
}

func (store *Store) TVSeason(ctx context.Context, seriesID int64, number int) (*ent.Entity, error) {
	return store.Catalog.Entity.Query().Where(entity.KindEQ(entity.KindSeason), entity.ParentIDEQ(seriesID), entity.NumberEQ(number), entity.CatalogStateNEQ(entity.CatalogStateTombstoned),
		entity.HasParentWith(entity.KindEQ(entity.KindSeries))).Only(ctx)
}
