package downloads

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"

	importpipeline "github.com/gpdl49/bonnyread/internal/domain/importing/pipeline"
	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/metrics"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"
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
		"downloadId": row.ID, "releaseTitle": metrics.Secrets.String(httpx.Redactor(row.NzbURL)(row.ReleaseTitle)),
		"targets": []map[string]string{{"itemId": item, "slot": slot}},
	}
	severity := ""
	if reason != "" {
		data["reason"] = metrics.Secrets.String(httpx.Redactor(row.NzbURL)(reason))
		severity = "error"
	}
	if kind == contract.ManualInteraction {
		retry := row.SourcePath != "" && row.LibraryPath != "" && row.Sha256 != "" && store.CheckTVDownloadResumable(row) == nil
		return PublishBlockNotice(ctx, tx, owner, reason, retry,
			contract.Subject{Kind: "movie", ID: item, Slot: slot}, data)
	}
	if file != nil {
		data["file"] = map[string]any{"id": strconv.FormatInt(file.ID, 10), "rootId": file.RootFolderID, "path": filepath.ToSlash(file.Path), "sizeBytes": file.SizeBytes}
		data["source"], data["sourcePath"], data["transferMethod"] = "download", filepath.ToSlash(row.SourcePath), transfer
		if file.TransferSourceKey != nil {
			data["inode"] = *file.TransferSourceKey
		}
	}
	return PublishNotice(ctx, tx, kind, owner, severity, contract.Subject{Kind: "movie", ID: item, Slot: slot}, data)
}

// PublishNotice records the notification and its routing job with the caller's state change.
func PublishNotice(ctx context.Context, tx *store.Tx, kind, owner, severity string, subject contract.Subject, data map[string]any) error {
	payload, err := json.Marshal(data)
	if err != nil {
		return err
	}
	actor := contract.Actor{Type: "system", ID: "download"}
	if owner != "" {
		actor = contract.Actor{Type: "user", ID: owner}
	}
	return tx.Publish(ctx, "notifications", kind, contract.Source{
		Actor: actor, Subject: subject,
		OwnerID: owner, Severity: severity, Data: payload,
	})
}

func PublishObservation(ctx context.Context, tx *store.Tx, row *ent.Download, owner, phase, detail, slot string) error {
	if string(row.Phase) == phase && (phase != "import_blocked" || row.Detail == detail) {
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

// PublishBlockNotice describes a block using safe text and supported actions.
func PublishBlockNotice(ctx context.Context, tx *store.Tx, owner, detail string, retry bool, subject contract.Subject, data map[string]any) error {
	code, message := NoticeReason(detail)
	actions := []string{"fail", "ignore"}
	if retry {
		actions = append([]string{"retry"}, actions...)
	}
	data["reasonCode"], data["reasonText"], data["actions"] = code, message, actions
	return PublishNotice(ctx, tx, contract.ManualInteraction, owner, "warning", subject, data)
}

// NoticeReason translates stable workflow codes without rendering upstream
// diagnostic strings, which may contain credentials or private paths.
func NoticeReason(detail string) (string, string) {
	code, _ := importpipeline.DetailCode(detail)
	switch detail {
	case "disk_full":
		code = importpipeline.MinimumFreeSpace
	case "processing_copy_failed":
		code = importpipeline.ProcessingFailed
	case "unpack_blocked":
		return detail, "The download client could not unpack the payload."
	case "move_failed":
		return detail, "The download client could not move the payload to its completed folder."
	case "incomplete_history":
		return detail, "The download client has no completed payload for this release."
	case "max_age":
		return "max_age", "The download has exceeded its time limit."
	case DetailUserFailed:
		return detail, "An operator marked the download as failed."
	case DetailReleaseUnavailable:
		return detail, "The release is no longer available from the indexer."
	case "encrypted":
		return string(importpipeline.ExtractPasswordRequired), "The archive is encrypted."
	case "submission_revalidation_refused":
		return detail, "The release no longer matches the season or its reserved placement."
	case "nzb_fetch_unavailable", "add_rejected", "native_failed", "protocol_unsupported":
		return detail, map[string]string{
			"nzb_fetch_unavailable": "The NZB could not be fetched.",
			"add_rejected":          "The download client rejected the release.",
			"native_failed":         "The download client reported a terminal failure.",
			"protocol_unsupported":  "The download protocol is unsupported.",
		}[detail]
	}
	switch code {
	case importpipeline.PartialSeason:
		return string(code), "The pack is missing one or more required episodes."
	case importpipeline.DestinationOccupied:
		return string(code), "The destination is already occupied."
	case importpipeline.DestinationInvalid:
		return string(code), "The library destination path is invalid."
	case importpipeline.RootFolderMissing:
		return string(code), "The library root folder is unavailable."
	case importpipeline.MinimumFreeSpace:
		return string(code), "There is not enough free disk space."
	case importpipeline.TransientExhausted:
		return string(code), "The import ran out of retries."
	case importpipeline.ExtractPasswordRequired:
		return string(code), "The archive requires a password."
	case "":
		return "download_unavailable", "The download could not continue."
	default:
		var words strings.Builder
		var previous rune
		for _, letter := range code {
			if letter == '_' || (unicode.IsUpper(letter) && unicode.IsLower(previous)) {
				words.WriteByte(' ')
			}
			if letter != '_' {
				words.WriteRune(unicode.ToLower(letter))
			}
			previous = letter
		}
		message := words.String()
		return string(code), strings.ToUpper(message[:1]) + message[1:] + "."
	}
}
