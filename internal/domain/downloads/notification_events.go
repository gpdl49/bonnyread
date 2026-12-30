package downloads

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strconv"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
)

func PublishDownload(ctx context.Context, tx *store.Tx, kind string, row *ent.Download, owner, reason, slot string, file *ent.CatalogFile, transfer string) error {
	movieID, err := downloadrow.DownloadItemID(ctx, tx.Catalog, row.ID)
	if err != nil {
		return err
	}
	item := strconv.FormatInt(movieID, 10)
	data := map[string]any{
		"downloadId": row.ID, "releaseTitle": row.ReleaseTitle,
		"targets": []map[string]string{{"itemId": item, "slot": slot}},
	}
	severity := ""
	if reason != "" {
		data["reason"] = reason
		severity = "error"
	}
	if kind == contract.ManualInteraction {
		severity = "warning"
		// This slice surfaces the reason but has no manual resolution action.
		data["actions"] = []string{}
	}
	if file != nil {
		data["file"] = map[string]any{"id": strconv.FormatInt(file.ID, 10), "rootId": file.RootFolderID, "path": filepath.ToSlash(file.Path), "sizeBytes": file.SizeBytes}
		data["source"], data["sourcePath"], data["transferMethod"] = "download", filepath.ToSlash(row.SourcePath), transfer
		if file.TransferSourceKey != nil {
			data["inode"] = *file.TransferSourceKey
		}
	}
	payload, err := json.Marshal(data)
	if err != nil {
		return err
	}
	actor := contract.Actor{Type: "system", ID: "download"}
	if owner != "" {
		actor = contract.Actor{Type: "user", ID: owner}
	}
	return tx.Publish(ctx, "notifications", kind, contract.Source{
		Actor: actor, Subject: contract.Subject{Kind: "movie", ID: item, Slot: slot},
		OwnerID: owner, Severity: severity, Data: payload,
	})
}

func PublishObservation(ctx context.Context, tx *store.Tx, row *ent.Download, owner, phase, detail, slot string) error {
	if string(row.Phase) == phase {
		// A blackhole download past max_age keeps its phase; the first
		// observation of the condition notifies once (DLD-057 notify).
		if detail == "max_age" && row.Detail != detail {
			return PublishDownload(ctx, tx, contract.ManualInteraction, row, owner, detail, slot, nil, "")
		}
		return nil
	}
	switch phase {
	case "failed":
		return PublishDownload(ctx, tx, contract.DownloadFailed, row, owner, detail, slot, nil, "")
	case "import_blocked":
		return PublishDownload(ctx, tx, contract.ManualInteraction, row, owner, detail, slot, nil, "")
	default:
		return nil
	}
}

func PublishImport(ctx context.Context, tx *store.Tx, row *ent.Download, owner, rootID, slot string, transferMethod func(*ent.CatalogFile) string) error {
	file, err := tx.Catalog.CatalogFile.Query().Where(catalogfile.RootFolderIDEQ(rootID), catalogfile.PathEQ(row.LibraryPath)).Only(ctx)
	if err != nil {
		return err
	}
	if err := PublishDownload(ctx, tx, contract.FileImported, row, owner, "", slot, file, transferMethod(file)); err != nil {
		return err
	}
	return PublishDownload(ctx, tx, contract.DownloadImported, row, owner, "", slot, nil, "")
}
