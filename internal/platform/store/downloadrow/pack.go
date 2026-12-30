package downloadrow

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
)

// ReadTVPack reads a season pack Download with its provenance and its
// targets in ItemSlot order. A Download that is not a pack is not found.
func ReadTVPack(ctx context.Context, client *ent.Client, id string) (*ent.Download, error) {
	return client.Download.Query().Where(download.IDEQ(id), download.HasTvPack()).WithTvPack().
		WithTargets(func(q *ent.DownloadTargetQuery) { q.Order(downloadtarget.ByItemSlotID()) }).Only(ctx)
}
