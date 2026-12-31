package tv

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strconv"

	"entgo.io/ent/dialect/sql"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/metrics"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// notifyPack publishes the pack message and queues any required refresh
// with the state change. The journal identifies files in partial imports.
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
	season, err := tx.Catalog.Entity.Query().Where(entity.IDEQ(pack.SeasonID)).WithParent().Only(ctx)
	if err != nil {
		return err
	}
	series, err := season.Edges.ParentOrErr()
	if err != nil {
		return err
	}
	redact := httpx.Redactor(row.NzbURL)
	scrub := func(text string) string { return metrics.Secrets.String(redact(text)) }

	first := row.Edges.Targets[0]
	subject := contract.Subject{Kind: access.KindTV, ID: strconv.FormatInt(first.ItemID, 10), Slot: first.SlotDefinitionID}
	targets := make([]map[string]string, 0, len(row.Edges.Targets))
	bySlot := make(map[int64]*ent.DownloadTarget, len(row.Edges.Targets))
	recorded := map[int64]int64{}
	replacements := map[string][]packReplacement{}
	if kind != contract.Grabbed {
		events, err := tx.Catalog.DownloadEvent.Query().Where(downloadevent.DownloadIDEQ(id),
			downloadevent.TypeEQ(downloads.TargetUpgradedEvent)).All(ctx)
		if err != nil {
			return err
		}
		for _, event := range events {
			var upgrade packUpgradeHistory
			if err := json.Unmarshal(event.Data, &upgrade); err != nil {
				return err
			}
			replacements[valueOf(event.Detail)] = upgrade.Replacements
		}
		journal, err := ReadPackJournal(ctx, tx.Catalog, row.ID)
		if err != nil {
			return err
		}
		for _, op := range journal {
			if op.FileID != nil {
				for _, slotID := range op.ItemSlotIds {
					recorded[slotID] = *op.FileID
				}
			}
		}
	}
	for _, target := range row.Edges.Targets {
		bySlot[target.ItemSlotID] = target
		targets = append(targets, map[string]string{"itemId": strconv.FormatInt(target.ItemID, 10), "slot": target.SlotDefinitionID})
	}

	offered := slices.Clone(pack.OfferSnapshot.Targets)
	if pack.OfferSnapshot.IdentityFolded {
		if err := useFoldedEpisodeNumbers(ctx, tx.Catalog, offered); err != nil {
			return err
		}
	}
	slices.SortStableFunc(offered, func(a, b model.TVPackTarget) int { return cmp.Compare(a.Episode, b.Episode) })
	episodes := make([]map[string]any, 0, len(offered))
	for _, entry := range offered {
		episode := map[string]any{"number": entry.Episode}
		target := bySlot[entry.ItemSlotID]
		switch {
		case !entry.Gain:
			episode["result"] = "Already in the library"
		case recorded[entry.ItemSlotID] != 0 || target != nil && target.MediaFileID != nil:
			episode["result"] = "Imported"
			if target != nil {
				if replaced := replacements[strconv.FormatInt(target.ID, 10)]; len(replaced) > 0 {
					episode["result"] = "Upgraded"
					episode["replacements"] = replaced
				}
			}
		case kind == contract.Grabbed:
			episode["result"] = "Grabbed"
		default:
			detail := row.Detail
			if target != nil && target.Reason != nil {
				detail = *target.Reason
			}
			episode["result"] = "Not imported"
			episode["reasonCode"], episode["reasonText"] = packNoticeReason(detail)
		}
		episodes = append(episodes, episode)
	}

	data := map[string]any{
		"downloadId": row.ID, "releaseTitle": scrub(row.ReleaseTitle), "targets": targets,
		"pack": map[string]any{"series": scrub(series.Title), "season": valueOf(season.Number), "episodes": episodes},
	}
	if row.TorrentTarget != "" {
		data["torrent"] = downloads.TorrentBody(row, nil)
	}
	fresh, err := claimPackRefresh(ctx, tx, row.ID, recorded)
	if err != nil {
		return err
	}
	var fileID int64
	if len(fresh) > 0 {
		fileID = fresh[0]
	}
	if kind == contract.DownloadImported && len(recorded) > 0 {
		fileID = slices.Min(slices.Collect(maps.Values(recorded)))
	}
	if fileID != 0 {
		file, err := tx.Catalog.CatalogFile.Get(ctx, fileID)
		if err != nil {
			return err
		}
		fileData := maps.Clone(data)
		addDownloadFile(fileData, row, file, scrub)
		if len(fresh) > 0 {
			var retired []packReplacement
			seen := map[packReplacement]bool{}
			for _, entry := range offered {
				target := bySlot[entry.ItemSlotID]
				if target == nil || !slices.Contains(fresh, recorded[entry.ItemSlotID]) {
					continue
				}
				for _, old := range replacements[strconv.FormatInt(target.ID, 10)] {
					if seen[old] {
						continue
					}
					seen[old] = true
					retired = append(retired, old)
				}
			}
			if len(retired) > 0 {
				fileData["retired"] = retired
			}
			fileData["seriesFolder"] = map[string]string{"rootId": pack.RootFolderID, "path": pack.PlacementPath}
		}
		if kind == contract.DownloadImported {
			return downloads.PublishNotice(ctx, tx, contract.FileImported, owner, "", subject, fileData)
		}
		payload, err := json.Marshal(fileData)
		if err != nil {
			return err
		}
		if err := tx.Publish(ctx, "notifications", contract.FileImported, contract.Source{
			Actor: contract.Actor{Type: "system", ID: "download"}, Subject: subject, OwnerID: owner, Data: payload, RefreshOnly: true,
		}); err != nil {
			return err
		}
	}
	var severity string
	switch kind {
	case "":
		return nil // abandoning a pack can refresh files without a user message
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
	}
	return downloads.PublishNotice(ctx, tx, kind, owner, severity, subject, data)
}

func packNoticeReason(detail string) (string, string) {
	switch detail {
	case packMixedGain:
		return detail, "One video contains both an episode this pack can replace and an episode it cannot replace."
	case string(evaluate.SameItems):
		return detail, "The existing file also covers another episode or slot."
	case "PackIncumbentChanged":
		return detail, "The library file changed during import."
	case string(evaluate.CutoffMet):
		return detail, "The existing file meets the quality profile cutoff."
	case string(evaluate.RepackGroupMismatch), string(evaluate.RepackGroupUnknown):
		return detail, "The repack does not have the same known release group as the existing file."
	case string(evaluate.ProperForOldFile), string(evaluate.PropersDisabled):
		return detail, "The proper release cannot replace this file under the current profile."
	case string(evaluate.BetterQuality), string(evaluate.CustomFormatScore), string(evaluate.BetterRevision),
		string(evaluate.QualityCutoff), string(evaluate.CustomFormatCutoff), string(evaluate.MinCustomFormatScore), string(evaluate.UpgradesNotAllowed):
		return detail, "The release does not improve on the existing file."
	default:
		return downloads.NoticeReason(detail)
	}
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

// claimPackRefresh records which journaled files have a durable refresh
// event. Releases that share one file across episodes still need one scan.
// The caller publishes that event in the same transaction as this claim.
func claimPackRefresh(ctx context.Context, tx *store.Tx, id string, recorded map[int64]int64) ([]int64, error) {
	if len(recorded) == 0 {
		return nil, nil
	}
	const kind = "pack_refresh_queued"
	last, err := tx.Catalog.DownloadEvent.Query().
		Where(downloadevent.DownloadIDEQ(id), downloadevent.TypeEQ(kind)).
		Order(downloadevent.ByID(sql.OrderDesc())).First(ctx)
	if err != nil && !ent.IsNotFound(err) {
		return nil, err
	}
	var covered []int64
	if last != nil {
		if err := json.Unmarshal(last.Data, &covered); err != nil {
			return nil, err
		}
	}
	files := slices.Sorted(maps.Values(recorded))
	var fresh []int64
	for _, fileID := range slices.Compact(files) {
		if !slices.Contains(covered, fileID) {
			covered = append(covered, fileID)
			fresh = append(fresh, fileID)
		}
	}
	if len(fresh) == 0 {
		return nil, nil
	}
	payload, err := json.Marshal(covered)
	if err != nil {
		return nil, err
	}
	return fresh, tx.Catalog.DownloadEvent.Create().SetDownloadID(id).SetType(kind).SetData(payload).Exec(ctx)
}

// The offer keeps its original episode numbers for payload matching.
// Notifications use the surviving catalogue's numbers after a fold.
func useFoldedEpisodeNumbers(ctx context.Context, catalog *ent.Client, targets []model.TVPackTarget) error {
	ids := make([]int64, 0, len(targets))
	for _, target := range targets {
		ids = append(ids, target.ItemSlotID)
	}
	slots, err := catalog.ItemSlot.Query().Where(itemslot.IDIn(ids...)).
		WithItem(func(q *ent.ItemQuery) { q.WithEpisodeInfo() }).All(ctx)
	if err != nil {
		return err
	}
	numbers := make(map[int64]int, len(slots))
	for _, slot := range slots {
		if episode := slot.Edges.Item; episode != nil && episode.Edges.EpisodeInfo != nil {
			numbers[slot.ID] = episode.Edges.EpisodeInfo.EpisodeNumber
		}
	}
	for i := range targets {
		if number, ok := numbers[targets[i].ItemSlotID]; ok {
			targets[i].Episode = number
		}
	}
	return nil
}
