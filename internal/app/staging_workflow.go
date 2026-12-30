package app

import (
	"context"
	"strconv"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/importing"

	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/extract"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/domain/importing/fileclass"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
)

func jobKind(args workArgs) string {
	if args.ItemID == 0 {
		return extract.KindTV
	}
	return extract.KindMovie
}

func publishDownloadRow(ctx context.Context, tx *store.Tx, row *ent.Download, version int64) error {
	resource := "download"
	if row.RootFolderID != nil || isTVDownload(ctx, tx.Catalog, row.ID) {
		resource = "tv_download"
	}
	return publishChange(ctx, tx, "activity", resource, row.ID, "updated", version)
}

func isTVDownload(ctx context.Context, catalog *ent.Client, id string) bool {
	kind, err := downloadMediaKind(ctx, catalog, id)
	return err == nil && kind == extract.KindTV
}

// downloadMediaKind returns movie or tv from the Download's first target.
func downloadMediaKind(ctx context.Context, catalog *ent.Client, id string) (string, error) {
	target, err := catalog.DownloadTarget.Query().Where(downloadtarget.DownloadIDEQ(id)).
		Order(ent.Asc(downloadtarget.FieldID)).WithItem().First(ctx)
	if err != nil {
		return "", err
	}
	if target.Edges.Item != nil && target.Edges.Item.Kind == item.KindEpisode {
		return extract.KindTV, nil
	}
	return extract.KindMovie, nil
}

// leaveHold moves an extracting or processing download to failed or
// import_blocked through the movie or TV observation path, which notifies,
// blocklists (unless the detail is release-neutral) and resolves holds.
func (work attempt) leaveHold(ctx context.Context, row *ent.Download, phase download.Phase, detail, next string, delay time.Duration) error {
	if jobKind(work.job.Args) == extract.KindTV {
		return work.recordTV(ctx, row, store.TVObservation{Phase: phase, Detail: detail, ClientID: row.ClientID, HeldClientID: row.HeldClientID}, next, delay)
	}
	return work.recordAndFollow(ctx, row, nzbfast.Observation{Phase: string(phase), Detail: detail}, nil, next, delay)
}

// continueImport enters the existing movie or TV import hand-off with
// storage as the payload.
func (work attempt) continueImport(ctx context.Context, row *ent.Download, storage, detail string) error {
	if jobKind(work.job.Args) == extract.KindTV {
		return work.recordTVPayload(ctx, row, store.TVObservation{Phase: download.PhaseImporting, Detail: detail,
			ClientID: row.ClientID, HeldClientID: row.HeldClientID}, storage)
	}
	return work.recordObservation(ctx, row, nzbfast.Observation{Phase: "importing", Detail: detail, Storage: storage})
}

func (app *App) inspectStaged(ctx context.Context, id, storage string) (placement.Effect, error) {
	return importing.InspectStaged(ctx, app.files, app.staging().Dir(id), app.downloadDir, id, storage)
}

func stagingSubject(ctx context.Context, tx *store.Tx, row *ent.Download) (contract.Subject, error) {
	target, err := tx.Catalog.DownloadTarget.Query().Where(downloadtarget.DownloadIDEQ(row.ID)).
		Order(ent.Asc(downloadtarget.FieldID)).WithItem().WithItemSlot().First(ctx)
	if err != nil {
		return contract.Subject{}, err
	}
	subject := contract.Subject{Kind: "movie", ID: strconv.FormatInt(target.ItemID, 10), Slot: Slot}
	if target.Edges.Item != nil && target.Edges.Item.Kind == item.KindEpisode {
		subject = contract.Subject{Kind: access.KindTV, ID: strconv.FormatInt(target.ItemID, 10), Slot: target.SlotDefinitionID}
	}
	return subject, nil
}

func (app *App) downloadStaging() *downloads.Staging {
	return downloads.NewStaging(app.store, app.downloadDir)
}

func (app *App) staging() extract.Staging { return app.downloadStaging().Layout() }
func (app *App) staged(path string) bool  { return app.downloadStaging().Contains(path) }

// R8a supplies dispatch and the completion fence. R8b and R8c supply the kind-specific import handoff.
func (work attempt) stagingAttempt() *downloads.StagingAttempt {
	var row *rivertype.JobRow
	var args workArgs
	if work.job != nil {
		row, args = work.job.JobRow, work.job.Args
	}
	return downloads.NewStagingAttempt(work.app.downloadStaging(), work.fence, row,
		args.Target, args.TorrentTarget, args.Action, args.Requester, jobKind(args),
		work.complete,
		func(ctx context.Context, tx *store.Tx, action string, target *string, delay time.Duration) error {
			args := work.job.Args
			args.Action = action
			if target != nil {
				args.TorrentTarget = *target
			}
			_, err := work.app.enqueue(ctx, tx, args, delay)
			return err
		},
		fileclass.Classify,
		publishDownloadRow, stagingSubject, work.leaveHold, work.continueImport)
}

func (work attempt) settleCompletion(ctx context.Context, row *ent.Download, storage string) (bool, error) {
	return work.stagingAttempt().SettleCompletion(ctx, row, storage)
}

func (work attempt) extractPayload(ctx context.Context) error {
	return work.stagingAttempt().ExtractPayload(ctx)
}

func (work attempt) processingStep(ctx context.Context) error {
	return work.stagingAttempt().ProcessingStep(ctx)
}
