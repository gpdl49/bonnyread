package tv

import (
	"cmp"
	"context"
	"slices"
	"strconv"

	"entgo.io/ent/dialect/sql"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/metrics"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// notifyPack publishes one event for the pack in the transaction that
// claims it or changes its phase. Read targets after settlement so partial
// results include the files already recorded by the journal.
func notifyPack(ctx context.Context, tx *store.Tx, id, kind, owner string) error {
	row, err := downloadrow.ReadTVPack(ctx, tx.Catalog, id)
	if err != nil {
		return err
	}
	pack := row.Edges.TvPack
	if len(row.Edges.Targets) == 0 || pack.OfferSnapshot == nil {
		return nil // legacy reservations have no episode snapshot
	}
	if owner == "" {
		owner = valueOf(pack.RequesterID)
	}
	series, err := tx.Catalog.Entity.Query().Where(entity.IDEQ(pack.SeasonID)).QueryParent().Only(ctx)
	if err != nil {
		return err
	}
	redact := httpx.Redactor(row.NzbURL)
	scrub := func(text string) string { return metrics.Secrets.String(redact(text)) }

	first := row.Edges.Targets[0]
	subject := contract.Subject{Kind: access.KindTV, ID: strconv.FormatInt(first.ItemID, 10), Slot: first.SlotDefinitionID}
	targets := make([]map[string]string, 0, len(row.Edges.Targets))
	bySlot := make(map[int64]*ent.DownloadTarget, len(row.Edges.Targets))
	var fileID int64
	for _, target := range row.Edges.Targets {
		bySlot[target.ItemSlotID] = target
		targets = append(targets, map[string]string{"itemId": strconv.FormatInt(target.ItemID, 10), "slot": target.SlotDefinitionID})
		if fileID == 0 && target.MediaFileID != nil {
			fileID = *target.MediaFileID
		}
	}

	offered := slices.Clone(pack.OfferSnapshot.Targets)
	slices.SortStableFunc(offered, func(a, b model.TVPackTarget) int { return cmp.Compare(a.Episode, b.Episode) })
	episodes := make([]map[string]any, 0, len(offered))
	for _, entry := range offered {
		episode := map[string]any{"number": entry.Episode}
		target := bySlot[entry.ItemSlotID]
		switch {
		case !entry.Gain:
			episode["result"] = "Already in the library"
		case target != nil && target.MediaFileID != nil:
			episode["result"] = "Imported"
		case kind == contract.Grabbed:
			episode["result"] = "Grabbed"
		default:
			detail := row.Detail
			if target != nil && target.Reason != nil {
				detail = *target.Reason
			}
			episode["result"] = "Not imported"
			episode["reasonCode"], episode["reasonText"] = downloads.NoticeReason(detail)
		}
		episodes = append(episodes, episode)
	}

	data := map[string]any{
		"downloadId": row.ID, "releaseTitle": scrub(row.ReleaseTitle), "targets": targets,
		"pack": map[string]any{"series": scrub(series.Title), "season": pack.OfferSnapshot.SeasonNumber, "episodes": episodes},
	}
	var severity string
	switch kind {
	case contract.ManualInteraction:
		changed, err := recordPackBlockNotice(ctx, tx, row)
		if err != nil || !changed {
			return err
		}
		data["reason"] = scrub(row.Detail)
		retry := row.NzbURL != "" && row.AddIntent && MatchesPackReservation(row)
		return downloads.PublishBlockNotice(ctx, tx, owner, row.Detail, retry, subject, data)
	case contract.DownloadFailed:
		data["reason"] = scrub(row.Detail)
		severity = "error"
	case contract.DownloadImported:
		if fileID != 0 {
			file, err := tx.Catalog.CatalogFile.Get(ctx, fileID)
			if err != nil {
				return err
			}
			kind = contract.FileImported
			addDownloadFile(data, row, file, scrub)
			data["seriesFolder"] = map[string]string{"rootId": pack.RootFolderID, "path": pack.PlacementPath}
		}
	}
	return downloads.PublishNotice(ctx, tx, kind, owner, severity, subject, data)
}

// The latest block notice survives an observation retry that returns the
// same pack to importing. Compare typed codes, including detail aliases.
func recordPackBlockNotice(ctx context.Context, tx *store.Tx, row *ent.Download) (bool, error) {
	const kind = "block_notified"
	code, _ := downloads.NoticeReason(row.Detail)
	previous, err := tx.Catalog.DownloadEvent.Query().
		Where(downloadevent.DownloadIDEQ(row.ID), downloadevent.TypeEQ(kind)).
		Order(downloadevent.ByID(sql.OrderDesc())).First(ctx)
	if err != nil && !ent.IsNotFound(err) {
		return false, err
	}
	if previous != nil && valueOf(previous.Reason) == code {
		return false, nil
	}
	return true, tx.Catalog.DownloadEvent.Create().SetDownloadID(row.ID).SetType(kind).SetReason(code).Exec(ctx)
}
