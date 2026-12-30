package app

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

// Capture routing only for a new reservation in its grab transaction.
func (app *App) captureNZBFastTarget(ctx context.Context, tx *store.Tx, row *ent.Download) error {
	if app.nzbfastTarget == "" {
		return nil
	}
	if err := tx.Catalog.Download.UpdateOneID(row.ID).SetUsenetTarget(app.nzbfastTarget).Exec(ctx); err != nil {
		return err
	}
	row.UsenetTarget = app.nzbfastTarget
	return nil
}

func recordBlockedSubmission(ctx context.Context, tx *store.Tx, row *ent.Download) error {
	if row.Detail == downloads.DetailClientTargetChanged {
		return nil
	}
	updated, err := downloadrow.ChangeDownload(ctx, tx.Catalog, row.ID, row.Version, row.Phase, row.Phase,
		func(update *ent.DownloadUpdateOne) { update.SetDetail(downloads.DetailClientTargetChanged) })
	if err != nil {
		return err
	}
	if err := downloads.RecordClientTargetBlocked(ctx, tx, row.ID, "submission"); err != nil {
		return err
	}
	return publishDownloadRow(ctx, tx, updated, updated.Version)
}

func (work attempt) blockClientSubmission(ctx context.Context, row *ent.Download) error {
	return work.complete(ctx, func(tx *store.Tx) error { return recordBlockedSubmission(ctx, tx, row) })
}
