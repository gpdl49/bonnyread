package catalog

import (
	"context"
	"fmt"
	"time"

	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfilelink"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/follow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intentscope"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/issue"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/tvpackdownload"
)

func DeleteUpstreamTV(ctx context.Context, tx *store.Tx, id *ent.ExternalID, at time.Time) error {
	needed, err := retainTVChild(ctx, tx, id)
	if err != nil {
		return err
	}
	if id.Namespace == "series" || needed {
		if id.ItemID != nil {
			if err := tx.BeforeAvailabilityChange(ctx, store.AvailabilityImpact{ItemIDs: []int64{*id.ItemID}}); err != nil {
				return err
			}
			if err := tx.Catalog.EpisodeInfo.UpdateOneID(*id.ItemID).SetProviderDeleted(true).Exec(ctx); err != nil {
				return err
			}
		}
		if err := metadatarepo.Tombstone(ctx, tx, id, at); err != nil {
			return err
		}
		var name string
		if id.EntityID != nil {
			row, err := tx.Catalog.Entity.Get(ctx, *id.EntityID)
			if err != nil {
				return err
			}
			name = row.Title
		} else {
			row, err := tx.Catalog.Item.Get(ctx, *id.ItemID)
			if err != nil {
				return err
			}
			name = row.Title
		}
		return metadatarepo.IdentityIssue(ctx, tx, metadatarepo.RemovedUpstream, metadatarepo.IdentitySubject(id),
			map[string]string{"message": "Removed from TVDB", "providerId": id.Value, "kind": id.Namespace, "title": name}, at)
	}
	if err := metadatarepo.IdentityIssue(ctx, tx, metadatarepo.RemovedUpstream, metadatarepo.IdentitySubject(id), nil, at); err != nil {
		return err
	}
	if id.ItemID != nil {
		if err := tx.BeforeAvailabilityChange(ctx, store.AvailabilityImpact{ItemIDs: []int64{*id.ItemID}}); err != nil {
			return err
		}
		if err := tx.Catalog.Issue.Update().Where(issue.ItemIDEQ(*id.ItemID)).ClearItemID().Exec(ctx); err != nil {
			return err
		}
		return tx.Catalog.Item.DeleteOneID(*id.ItemID).Exec(ctx)
	}
	if err := tx.Catalog.Issue.Update().Where(issue.EntityIDEQ(*id.EntityID)).ClearEntityID().Exec(ctx); err != nil {
		return err
	}
	return tx.Catalog.Entity.DeleteOneID(*id.EntityID).Exec(ctx)
}

func retainTVChild(ctx context.Context, tx *store.Tx, id *ent.ExternalID) (bool, error) {
	c := tx.Catalog
	switch id.Namespace {
	case "series":
		return true, nil
	case "episode":
		tests := []func(context.Context) (bool, error){
			c.CatalogFileLink.Query().Where(catalogfilelink.HasItemSlotWith(itemslot.ItemIDEQ(*id.ItemID))).Exist,
			c.Intent.Query().Where(intent.ItemIDEQ(*id.ItemID)).Exist,
			c.DownloadTarget.Query().Where(downloadtarget.ItemIDEQ(*id.ItemID)).Exist,
		}
		for _, exists := range tests {
			if found, err := exists(ctx); found || err != nil {
				return found, err
			}
		}
	case "season":
		tests := []func(context.Context) (bool, error){
			c.Item.Query().Where(item.ContainerIDEQ(*id.EntityID)).Exist,
			c.Intent.Query().Where(intent.EntityIDEQ(*id.EntityID)).Exist,
			c.IntentScope.Query().Where(intentscope.EntityIDEQ(*id.EntityID)).Exist,
			c.Follow.Query().Where(follow.EntityIDEQ(*id.EntityID)).Exist,
			c.TVPackDownload.Query().Where(tvpackdownload.SeasonIDEQ(*id.EntityID)).Exist,
		}
		for _, exists := range tests {
			if found, err := exists(ctx); found || err != nil {
				return found, err
			}
		}
	default:
		return false, fmt.Errorf("unsupported TV identity %q", id.Namespace)
	}
	return false, nil
}
