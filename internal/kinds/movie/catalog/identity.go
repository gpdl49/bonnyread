package catalog

import (
	"context"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/importing"
	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
)

func MergeMovie(ctx context.Context, tx *store.Tx, from *ent.ExternalID, value string, at time.Time) error {
	to, err := metadatarepo.FindIdentity(ctx, tx.Catalog, from.Provider, from.Namespace, value)
	if err != nil {
		return err
	}
	if to == nil || *from.ItemID == *to.ItemID {
		if err := metadatarepo.Rekey(ctx, tx, from, value, at); err != nil {
			return err
		}
		if err := metadatarepo.TrackMovieRefresh(ctx, tx, *from.ItemID, at); err != nil {
			return err
		}
		return metadatarepo.PublishRekey(ctx, tx, "movie", *from.ItemID)
	}
	if to.State != externalid.StateActive {
		return metadatarepo.ErrIdentityChanged
	}
	if err := importing.CheckCatalogueFold(ctx, tx, []int64{*from.ItemID, *to.ItemID}, nil); err != nil {
		return err
	}
	if err := tx.BeforeAvailabilityChange(ctx, store.AvailabilityImpact{ItemIDs: []int64{*from.ItemID, *to.ItemID}}); err != nil {
		return err
	}
	if err := metadatarepo.FoldTitles(ctx, tx, "movie", *from.ItemID, *to.ItemID); err != nil {
		return err
	}
	old, err := tx.Catalog.Item.Get(ctx, *from.ItemID)
	if err != nil {
		return err
	}
	current, err := tx.Catalog.Item.Get(ctx, *to.ItemID)
	if err != nil {
		return err
	}
	if err := metadatarepo.PreserveFoldTitle(ctx, tx, "movie", current.ID, old.Title, current.Title); err != nil {
		return err
	}
	if err := metadatarepo.FoldItem(ctx, tx, *from.ItemID, *to.ItemID, at); err != nil {
		return err
	}
	if err := metadatarepo.TrackMovieRefresh(ctx, tx, *to.ItemID, at); err != nil {
		return err
	}
	return metadatarepo.PublishMerge(ctx, tx, "movie", *from.ItemID, *to.ItemID)
}
