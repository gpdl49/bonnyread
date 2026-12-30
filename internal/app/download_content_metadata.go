package app

import (
	"context"
	"encoding/json"
	"log/slog"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"

	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadfile"
)

// contentAppliedEvent records that checkpoint 2 ran for a torrent: its
// files were checked and the unwanted ones skipped in the client.
const contentAppliedEvent = "content_applied"

// torrentContentAfterMetadata is the post-metadata file checkpoint of
// DLD-064 for clients with file selection. Once the client knows the
// torrent's files, a magnet's file list is checked like a .torrent's at
// grab (DLD-063), and the files the check did not allow, for magnets and
// .torrent files alike, are skipped in the client by a client_action job.
// It runs once per Download and returns a failure reason when the content
// is blocked. A client error listing files leaves it for the next
// observation.
func (work attempt) torrentContentAfterMetadata(ctx context.Context, row *ent.Download, adapter dlclient.TorrentAdapter, mediaKind string, match *dlclient.Observation) (string, error) {
	caps := adapter.Caps()
	if !caps.FileSelection || row.Phase != download.PhaseDownloading || match == nil || match.Ref == "" ||
		match.State == dlclient.StateMetadata {
		return "", nil
	}
	done, err := work.app.store.Catalog.DownloadEvent.Query().
		Where(downloadevent.DownloadIDEQ(row.ID), downloadevent.TypeIn(contentAppliedEvent, "content_blocked")).Exist(ctx)
	if err != nil || done {
		return "", err
	}
	recorded, err := work.app.store.Catalog.DownloadFile.Query().Where(downloadfile.DownloadIDEQ(row.ID)).
		Order(ent.Asc(downloadfile.FieldIdx)).All(ctx)
	if err != nil {
		return "", err
	}
	if len(recorded) == 0 && qbittorrent.Magnet(row.NzbURL) {
		files, err := adapter.Files(ctx, match.Ref)
		if err != nil {
			slog.DebugContext(ctx, "Could not list torrent files", "download", row.ID, "error", err)
			return "", nil
		}
		if len(files) == 0 {
			// The metadata is not in yet.
			return "", nil
		}
		reason, err := work.contentCheck(ctx, row, mediaKind, files, caps)
		if err != nil || reason != "" {
			return reason, err
		}
		if recorded, err = work.app.store.Catalog.DownloadFile.Query().Where(downloadfile.DownloadIDEQ(row.ID)).
			Order(ent.Asc(downloadfile.FieldIdx)).All(ctx); err != nil {
			return "", err
		}
	}
	var skip []int
	for _, file := range recorded {
		if file.Verdict != downloadfile.VerdictAllow {
			skip = append(skip, file.Idx)
		}
	}
	data, err := json.Marshal(map[string]any{"files": len(recorded), "skipped": len(skip)})
	if err != nil {
		return "", err
	}
	return "", work.app.store.Transact(ctx, func(tx *store.Tx) error {
		if err := work.app.store.CheckFence(ctx, tx, work.fence, work.job.JobRow); err != nil {
			return err
		}
		if err := tx.Catalog.DownloadEvent.Create().SetDownloadID(row.ID).SetType(contentAppliedEvent).SetReason(mediaKind).
			SetData(data).Exec(ctx); err != nil {
			return err
		}
		if len(skip) == 0 {
			return nil
		}
		// The client skips the files in its own job (DLD-119), which
		// retries a rejected call.
		return work.app.downloadWorkers().EnqueueClientAction(ctx, tx, downloads.ClientActionArgs{Client: torrenttransport.MovieClientID, Download: row.ID,
			Action: downloads.ClientSkipFiles, Ref: string(match.Ref), Files: skip})
	})
}
