package tv

import (
	"context"
	"encoding/json"
	"strconv"

	importing "github.com/gpdl49/bonnyread/internal/domain/importing"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/metrics"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/tvpackdownload"
)

type NotificationAudience struct{}

func (NotificationAudience) CanReceive(ctx context.Context, catalog *ent.Client, principal access.Principal, kind contract.EventType, source contract.Source) (bool, error) {
	id, err := ParseCatalogID(source.Subject.ID)
	if err != nil || source.Subject.Slot != MonitoringSlotID {
		return false, nil
	}
	slot, err := catalog.ItemSlot.Query().Where(itemslot.ItemIDEQ(id), itemslot.SlotDefinitionIDEQ(source.Subject.Slot)).
		WithTitleSlot().Only(ctx)
	if ent.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	target, err := AcquisitionTarget(ctx, catalog, slot)
	if err != nil {
		return false, err
	}
	// A provider identity merge may move the episode's live placement.
	// Pack details also require access to the originally reserved root.
	var data struct {
		DownloadID string          `json:"downloadId"`
		Pack       json.RawMessage `json:"pack"`
	}
	if json.Unmarshal(source.Data, &data) == nil && len(data.Pack) > 0 {
		pack, err := catalog.TVPackDownload.Query().Where(tvpackdownload.DownloadIDEQ(data.DownloadID)).Only(ctx)
		if ent.IsNotFound(err) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		pinned, err := PackRootTarget(ctx, catalog, pack.RootFolderID)
		if err != nil {
			return false, err
		}
		if access.Authorize(principal, "library:read", &pinned) != nil {
			return false, nil
		}
	}
	target.OwnerID = source.OwnerID
	// TV activity is scoped by media kind. Notifications expose episode
	// acquisition details, which also require access to the placement's group.
	if kind.Permission != "library:read" && access.Authorize(principal, "library:read", &target) != nil {
		return false, nil
	}
	return access.Authorize(principal, kind.Permission, &target) == nil, nil
}

// NotifyObservation reports a phase that needs attention or leaves recorded
// pack files behind. The caller must have just changed the row in tx.
func NotifyObservation(ctx context.Context, tx *store.Tx, row *ent.Download, owner string) error {
	switch row.Phase {
	case download.PhaseFailed, download.PhaseImportBlocked:
	case download.PhaseAbandoned:
		if row.Detail != downloads.DetailUserIgnored {
			return nil
		}
	default:
		return nil
	}
	isPack, err := tx.Catalog.TVPackDownload.Query().Where(tvpackdownload.DownloadIDEQ(row.ID)).Exist(ctx)
	if err != nil {
		return err
	}
	if isPack {
		switch row.Phase {
		case download.PhaseFailed:
			return notifyPack(ctx, tx, row.ID, contract.DownloadFailed, owner)
		case download.PhaseImportBlocked:
			return notifyPack(ctx, tx, row.ID, contract.ManualInteraction, owner)
		case download.PhaseAbandoned:
			return notifyPack(ctx, tx, row.ID, "", owner)
		}
		return nil
	}
	var kind string
	switch row.Phase {
	case download.PhaseFailed:
		switch row.Detail {
		case "protocol_unsupported", "nzb_fetch_unavailable", "add_rejected", "native_failed", downloads.DetailUserFailed, downloads.DetailReleaseUnavailable:
		default:
			// A policy fail publishes download.failed too (DLD-089 step 5).
			if !downloads.PolicyFailureReason(row.Detail) {
				return nil
			}
		}
		kind = contract.DownloadFailed
	case download.PhaseImportBlocked:
		kind = contract.ManualInteraction
	default:
		return nil
	}
	slotID, err := downloadrow.DownloadItemSlot(ctx, tx.Catalog, row.ID)
	if err != nil {
		return err
	}
	slot, err := tx.Catalog.ItemSlot.Get(ctx, slotID)
	if err != nil {
		return err
	}
	return NotifyDownload(ctx, tx, kind, row, slot, owner, nil)
}

func NotifyDownload(ctx context.Context, tx *store.Tx, kind string, row *ent.Download, slot *ent.ItemSlot, owner string, file *ent.CatalogFile) error {
	subject := contract.Subject{Kind: access.KindTV, ID: strconv.FormatInt(slot.ItemID, 10), Slot: slot.SlotDefinitionID}
	redactURL := httpx.Redactor(row.NzbURL)
	scrub := func(value string) string { return metrics.Secrets.String(redactURL(value)) }
	data := map[string]any{
		"downloadId": row.ID, "releaseTitle": scrub(row.ReleaseTitle),
		"targets": []map[string]string{{"itemId": subject.ID, "slot": subject.Slot}},
	}
	var severity string
	switch kind {
	case contract.DownloadFailed:
		data["reason"], severity = scrub(row.Detail), "error"
	case contract.ManualInteraction:
		data["reason"] = scrub(row.Detail)
		retry := row.SourcePath != "" && row.LibraryPath != "" && row.Sha256 != "" && row.RootFolderID != nil &&
			store.CheckTVDownloadResumable(row) == nil
		return downloads.PublishBlockNotice(ctx, tx, owner, row.Detail, retry, subject, data)
	}
	if file != nil {
		addDownloadFile(data, row, file, scrub)
	}
	return downloads.PublishNotice(ctx, tx, kind, owner, severity, subject, data)
}

func addDownloadFile(data map[string]any, row *ent.Download, file *ent.CatalogFile, scrub func(string) string) {
	data["file"] = map[string]any{
		"id": strconv.FormatInt(file.ID, 10), "rootId": file.RootFolderID,
		"path": scrub(file.Path), "sizeBytes": file.SizeBytes,
	}
	data["source"], data["sourcePath"], data["transferMethod"] = "download", scrub(row.SourcePath), importing.TransferMethod(file)
	if file.TransferSourceKey != nil {
		data["inode"] = *file.TransferSourceKey
	}
}
