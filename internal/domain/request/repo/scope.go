package repo

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
)

// requestSeriesRoot is the root folder that holds a series in one slot, or ""
// if the series has no placement there.
func SeriesRoot(ctx context.Context, tx *store.Tx, seriesID int64, slotID string) (string, error) {
	placement, err := tx.Catalog.TitleSlot.Query().Where(titleslot.SlotDefinitionIDEQ(slotID),
		titleslot.HasTitleWith(title.EntityIDEQ(seriesID), title.MediaKindEQ(title.MediaKindTv))).Only(ctx)
	if ent.IsNotFound(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return placement.RootFolderID, nil
}

// RequesterOf returns a request's requester, or "" once the user is deleted
// (requested_by is SET NULL on user deletion).
func RequesterOf(row *ent.Intent) string {
	if row.RequestedBy == nil {
		return ""
	}
	return *row.RequestedBy
}

// IsMovie reports a request for a movie item.
func IsMovie(row *ent.Intent) bool {
	return row.ItemID != nil && row.Edges.SlotDefinition != nil && row.Edges.SlotDefinition.MediaKind == slotdefinition.MediaKindMovie
}
