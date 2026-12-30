package request

import (
	"context"
	"encoding/json"
	"strconv"

	"github.com/gpdl49/bonnyread/internal/domain/request/repo"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
)

func publishRequestEvent(ctx context.Context, tx *store.Tx, kind string, row *ent.Intent, actor string, auto bool) error {
	id := strconv.FormatInt(row.ID, 10)
	mediaKind := NotificationRequestDataMediaKind("tv")
	if row.ItemID != nil {
		movie, err := tx.Catalog.Item.Query().Where(item.IDEQ(*row.ItemID), item.KindEQ(item.KindMovie)).Exist(ctx)
		if err != nil {
			return err
		}
		if movie {
			mediaKind = NotificationRequestDataMediaKind("movie")
		}
	}
	data, err := json.Marshal(NotificationRequestData{RequestId: id, Status: NotificationRequestDataStatus(row.Status),
		MediaKind: mediaKind, SlotId: row.SlotDefinitionID, AutoApproved: &auto})
	if err != nil {
		return err
	}
	return tx.Publish(ctx, "notifications", kind, contract.Source{
		Actor:   contract.Actor{Type: "user", ID: actor},
		Subject: contract.Subject{Kind: "request", ID: id, Slot: row.SlotDefinitionID},
		OwnerID: repo.RequesterOf(row), Data: data,
	})
}
