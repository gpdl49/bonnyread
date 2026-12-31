package importing

import (
	"context"
	"errors"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfilelink"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// ErrSharedRetirement means another slot still uses a file in the retire set.
var ErrSharedRetirement = errors.New("a file in the retire set covers another slot")

func hasOtherFileLinks(ctx context.Context, c *ent.Client, slots []int64, files []model.RetiredFile) (bool, error) {
	ids := make([]int64, 0, len(files))
	for _, file := range files {
		ids = append(ids, file.FileID)
	}
	return c.CatalogFileLink.Query().Where(catalogfilelink.FileIDIn(ids...), catalogfilelink.ItemSlotIDNotIn(slots...)).Exist(ctx)
}
