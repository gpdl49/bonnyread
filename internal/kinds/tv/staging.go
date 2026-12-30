package tv

import (
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"

	"context"
	"time"

	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/extract"
	"github.com/gpdl49/bonnyread/internal/domain/importing/fileclass"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
)

func (work *DownloadAttempt) Staging() *downloads.StagingAttempt {
	var row *rivertype.JobRow
	var args workflow.Args
	if work.Job != nil {
		row, args = work.Job.JobRow, work.Job.Args
	}
	return downloads.NewStagingAttempt(downloads.NewStaging(work.search.db, work.downloadDir), work.Fence, row,
		args.Target, args.TorrentTarget, args.Action, args.Requester, extract.KindTV,
		work.complete,
		func(ctx context.Context, tx *store.Tx, action string, target *string, delay time.Duration) error {
			args := work.Job.Args
			args.Action = action
			if target != nil {
				args.TorrentTarget = *target
			}
			_, err := work.search.enqueue(ctx, tx, args, delay)
			return err
		},
		fileclass.Classify,
		work.ports.PublishDownload, work.ports.StagingSubject, work.leaveHold, work.continueImport)
}

// leaveHold moves an extracting or processing download to failed or
// import_blocked through the movie or TV observation path, which notifies,
// blocklists (unless the detail is release-neutral) and resolves holds.
func (work *DownloadAttempt) leaveHold(ctx context.Context, row *ent.Download, phase download.Phase, detail, next string, delay time.Duration) error {
	return work.RecordObservation(ctx, row, store.TVObservation{Phase: phase, Detail: detail, ClientID: row.ClientID, HeldClientID: row.HeldClientID}, next, delay)
}

// continueImport enters the existing movie or TV import hand-off with
// storage as the payload.
func (work *DownloadAttempt) continueImport(ctx context.Context, row *ent.Download, storage, detail string) error {
	return work.RecordPayload(ctx, row, store.TVObservation{Phase: download.PhaseImporting, Detail: detail,
		ClientID: row.ClientID, HeldClientID: row.HeldClientID}, storage)
}
