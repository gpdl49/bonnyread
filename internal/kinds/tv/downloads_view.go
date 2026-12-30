package tv

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
)

// WithTargetSlot loads a TV download's one target with its ItemSlot.
func WithTargetSlot(slot func(*ent.ItemSlotQuery)) func(*ent.DownloadTargetQuery) {
	return func(target *ent.DownloadTargetQuery) { target.WithItemSlot(slot) }
}

// TargetSlot is the ItemSlot of a TV download loaded with WithTargetSlot.
// A TV episode download has exactly one target.
func TargetSlot(row *ent.Download) *ent.ItemSlot { return row.Edges.Targets[0].Edges.ItemSlot }

func ReadDownloads(ctx context.Context, catalog *ent.Client, after string, limit int) ([]*ent.Download, error) {
	// Season packs have their own activity projection.
	query := catalog.Download.Query().Where(downloadrow.TargetsItemKind(item.KindEpisode), downloadrow.NotTVPack()).Order(download.ByID()).Limit(limit + 1)
	if after != "" {
		query.Where(download.IDGT(after))
	}
	// Project the public activity fields. The row's credentials, provenance
	// and import journal stay private to the worker.
	rows, err := query.Select(download.FieldID, download.FieldReleaseTitle, download.FieldPhase, download.FieldDetail,
		download.FieldVersion, download.FieldClientID, download.FieldHeldClientID).
		WithTargets(WithTargetSlot(func(slot *ent.ItemSlotQuery) {
			slot.Select(itemslot.FieldItemID, itemslot.FieldTitleSlotID).
				WithTitleSlot(func(placement *ent.TitleSlotQuery) {
					placement.Select(titleslot.FieldTitleID).WithTitle(func(series *ent.TitleQuery) {
						series.Select(title.FieldEntityID)
					})
				})
		})).All(ctx)
	if err != nil {
		return nil, err
	}
	return rows, nil
}
