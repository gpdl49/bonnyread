package movie

import (
	"context"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/extract"
	"github.com/gpdl49/bonnyread/internal/domain/importing/fileclass"
	"github.com/gpdl49/bonnyread/internal/platform/store"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
)

func (work *DownloadAttempt) LeaveHold(ctx context.Context, row *ent.Download, phase download.Phase, detail, next string, delay time.Duration) error {
	return work.RecordAndFollow(ctx, row, nzbfast.Observation{Phase: string(phase), Detail: detail}, nil, next, delay)
}

func (work *DownloadAttempt) ContinueImport(ctx context.Context, row *ent.Download, storage, detail string) error {
	return work.RecordObservation(ctx, row, nzbfast.Observation{Phase: "importing", Detail: detail, Storage: storage})
}

// Staging binds the movie continuation to the generic extraction and
// processing worker for this attempt.
func (work *DownloadAttempt) Staging() *downloads.StagingAttempt {
	args := work.Job.Args
	return downloads.NewStagingAttempt(downloads.NewStaging(work.db, work.downloadDir), work.Fence, work.Job.JobRow,
		args.Target, args.TorrentTarget, args.Action, args.Requester, extract.KindMovie, work.complete,
		func(ctx context.Context, tx *store.Tx, action string, target *string, delay time.Duration) error {
			args := work.Job.Args
			args.Action = action
			if target != nil {
				args.TorrentTarget = *target
			}
			_, err := work.enqueue(ctx, tx, args, delay)
			return err
		},
		fileclass.Classify, work.ports.PublishDownload, work.ports.StagingSubject, work.LeaveHold, work.ContinueImport)
}
