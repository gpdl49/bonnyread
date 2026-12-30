package importing

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strconv"

	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	importpipeline "github.com/gpdl49/bonnyread/internal/domain/importing/pipeline"
	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/metrics"
	"github.com/gpdl49/bonnyread/internal/platform/metrics/series"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfilelink"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
)

// The import events of 06-import.md IMP-095 that the movie and TV episode
// importers publish in their Record or refusal transaction:
// import.completed when an import ends (imported, not_an_upgrade, failed)
// and import.rejected when the reason policy acts on a refusal. file.renamed
// and extra.* are published where renames and sidecars are written.

// Import statuses of import.completed.
const (
	ImportStatusImported     = "imported"
	ImportStatusNotAnUpgrade = "not_an_upgrade"
	ImportStatusFailed       = "failed"
)

// downloadNotice reads a Download's targets for an import event: the
// notification subject (its first target) and each target's result.
func downloadNotice(ctx context.Context, catalog *ent.Client, row *ent.Download) (contract.Subject, []map[string]string, error) {
	targets, err := catalog.DownloadTarget.Query().Where(downloadtarget.DownloadIDEQ(row.ID)).
		WithItem().WithMediaFile().Order(downloadtarget.ByID()).All(ctx)
	if err != nil {
		return contract.Subject{}, nil, err
	}
	out := make([]map[string]string, 0, len(targets))
	var subject contract.Subject
	for i, t := range targets {
		itemID := strconv.FormatInt(t.ItemID, 10)
		if i == 0 {
			subject = contract.Subject{Kind: "movie", ID: itemID, Slot: t.SlotDefinitionID}
			if t.Edges.Item != nil && t.Edges.Item.Kind == item.KindEpisode {
				subject.Kind = access.KindTV
			}
		}
		entry := map[string]string{"itemId": itemID, "slot": t.SlotDefinitionID, "result": string(t.Outcome)}
		if t.Reason != nil {
			entry["reason"] = *t.Reason
		}
		if file := t.Edges.MediaFile; file != nil {
			entry["mediaFileId"] = strconv.FormatInt(file.ID, 10)
			entry["transferMethod"] = TransferMethod(file)
		}
		out = append(out, entry)
	}
	return subject, out, nil
}

func publishImportEvent(ctx context.Context, tx *store.Tx, kind string, row *ent.Download, owner string, data map[string]any) error {
	subject, targets, err := downloadNotice(ctx, tx.Catalog, row)
	if err != nil {
		return err
	}
	if subject.ID == "" {
		return nil // a Download from before targets has no subject to notify about
	}
	scrub := httpx.Redactor(row.NzbURL)
	data["downloadId"], data["releaseTitle"] = row.ID, metrics.Secrets.String(scrub(row.ReleaseTitle))
	if _, ok := data["targets"]; !ok {
		data["targets"] = targets
	} else {
		plain := make([]map[string]string, 0, len(targets))
		for _, t := range targets {
			plain = append(plain, map[string]string{"itemId": t["itemId"], "slot": t["slot"]})
		}
		data["targets"] = plain
	}
	payload, err := json.Marshal(data)
	if err != nil {
		return err
	}
	actor := contract.Actor{Type: "system", ID: "download"}
	if owner != "" {
		actor = contract.Actor{Type: "user", ID: owner}
	}
	return tx.Publish(ctx, "notifications", kind, contract.Source{Actor: actor, Subject: subject, OwnerID: owner, Data: payload})
}

// NotifyImportCompleted publishes import.completed after the Download's
// targets are settled.
//
// The import metrics count here, as the event is staged: an attempt whose
// transaction then rolls back and is retried counts twice.
// overrides are the overridable codes the reason policy accepted on the
// way (DLD-085 records them in history).
func NotifyImportCompleted(ctx context.Context, tx *store.Tx, row *ent.Download, owner, status string, overrides ...importpipeline.Code) error {
	kind := "movie"
	if row.RootFolderID != nil && *row.RootFolderID == libraryroots.TVMonitoringRootID {
		kind = "tv"
	}
	series.ImportOutcome(kind, status)
	data := map[string]any{"status": status}
	if len(overrides) > 0 {
		codes := make([]string, 0, len(overrides))
		for _, code := range overrides {
			codes = append(codes, string(code))
		}
		data["overrides"] = codes
	}
	return publishImportEvent(ctx, tx, contract.ImportCompleted, row, owner, data)
}

// NotifyImportRejected publishes import.rejected for a refusal the reason
// policy acted on: code is the refusal's code (empty when its detail names
// none) and next what the lifecycle did.
func NotifyImportRejected(ctx context.Context, tx *store.Tx, row *ent.Download, owner string, code importpipeline.Code, next importpipeline.Next) error {
	series.ImportRejection(string(code), string(next))
	rejections := []map[string]string{}
	if code != "" {
		reasons, err := LoadReasonPolicy(ctx, tx.Catalog)
		if err != nil {
			return err
		}
		r := importpipeline.Reject(code, nil)
		rejections = append(rejections, map[string]string{"code": string(code), "class": string(reasons.Class(code)), "scope": string(r.Scope)})
	}
	return publishImportEvent(ctx, tx, contract.ImportRejected, row, owner,
		map[string]any{"next": string(next), "rejections": rejections, "targets": nil})
}

// NotifyImportRefused publishes import.rejected, and import.completed when
// the refusal failed the Download, for a refusal described by a workflow
// detail.
func NotifyImportRefused(ctx context.Context, tx *store.Tx, row *ent.Download, owner, detail string, next importpipeline.Next) error {
	code, _ := importpipeline.DetailCode(detail)
	if err := NotifyImportRejected(ctx, tx, row, owner, code, next); err != nil {
		return err
	}
	if next == importpipeline.NextFail {
		return NotifyImportCompleted(ctx, tx, row, owner, ImportStatusFailed)
	}
	return nil
}

// FileSubject is the notification subject of a library file: its first
// linked item and slot.
func FileSubject(ctx context.Context, catalog *ent.Client, fileID int64) (contract.Subject, error) {
	link, err := catalog.CatalogFileLink.Query().Where(catalogfilelink.FileIDEQ(fileID)).
		WithItemSlot(func(q *ent.ItemSlotQuery) { q.WithItem() }).Order(ent.Asc(catalogfilelink.FieldItemSlotID)).First(ctx)
	if ent.IsNotFound(err) {
		return contract.Subject{Kind: "media_file", ID: strconv.FormatInt(fileID, 10)}, nil
	}
	if err != nil {
		return contract.Subject{}, err
	}
	slot := link.Edges.ItemSlot
	subject := contract.Subject{Kind: "movie", ID: strconv.FormatInt(slot.ItemID, 10), Slot: slot.SlotDefinitionID}
	if slot.Edges.Item != nil && slot.Edges.Item.Kind == item.KindEpisode {
		subject.Kind = access.KindTV
	}
	return subject, nil
}

// NotifyFileRenamed publishes file.renamed (IMP-095) for a renamed file.
func NotifyFileRenamed(ctx context.Context, tx *store.Tx, file *ent.CatalogFile, from, to string, extras int) error {
	subject, err := FileSubject(ctx, tx.Catalog, file.ID)
	if err != nil {
		return err
	}
	data := map[string]any{
		"file": map[string]any{"id": strconv.FormatInt(file.ID, 10), "rootId": file.RootFolderID, "path": filepath.ToSlash(to), "sizeBytes": file.SizeBytes},
		"from": filepath.ToSlash(from), "to": filepath.ToSlash(to), "extrasMoved": extras,
	}
	if subject.Kind != "media_file" {
		data["itemId"], data["slot"] = subject.ID, subject.Slot
	}
	payload, err := json.Marshal(data)
	if err != nil {
		return err
	}
	return tx.Publish(ctx, "notifications", contract.FileRenamed, contract.Source{
		Actor: contract.Actor{Type: "system", ID: "rename"}, Subject: subject, Data: payload})
}

// NotifyExtra publishes extra.written or extra.deleted (IMP-095) for a
// sidecar of fileID.
func NotifyExtra(ctx context.Context, tx *store.Tx, kind string, actor string, extra *ent.CatalogFileExtra, rootID string) error {
	subject, err := FileSubject(ctx, tx.Catalog, extra.FileID)
	if err != nil {
		return err
	}
	data := map[string]any{
		"extra":  map[string]any{"id": strconv.FormatInt(extra.ID, 10), "rootId": rootID, "path": filepath.ToSlash(extra.Path), "kind": string(extra.Kind)},
		"fileId": strconv.FormatInt(extra.FileID, 10),
	}
	if subject.Kind != "media_file" {
		data["itemId"], data["slot"] = subject.ID, subject.Slot
	}
	payload, err := json.Marshal(data)
	if err != nil {
		return err
	}
	return tx.Publish(ctx, "notifications", kind, contract.Source{
		Actor: contract.Actor{Type: "system", ID: actor}, Subject: subject, Data: payload})
}
