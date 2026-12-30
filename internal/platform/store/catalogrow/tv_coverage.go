package catalogrow

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfilelink"
)

func PresentItemSlots(ctx context.Context, client *ent.Client, ids []int64) ([]int64, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	links, err := client.CatalogFileLink.Query().Where(catalogfilelink.ItemSlotIDIn(ids...),
		catalogfilelink.HasFileWith(catalogfile.StateEQ(catalogfile.StatePresent))).All(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]int64, 0, len(links))
	for _, link := range links {
		out = append(out, link.ItemSlotID)
	}
	return out, nil
}
