package app

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"

	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	"github.com/gpdl49/bonnyread/internal/domain/importing"
	"github.com/gpdl49/bonnyread/internal/domain/library/monitoring"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

func (app *App) DeleteLibraryFile(ctx context.Context, id int64, searchAgain bool) error {
	err := importing.DeleteLibraryFile(ctx, app.store, id, searchAgain, app.clock(), app.SuppressWatch,
		func(ctx context.Context, catalog *ent.Client, file *ent.CatalogFile) error {
			root, err := catalog.RootFolder.Get(ctx, file.RootFolderID)
			if err != nil {
				return err
			}
			groups, err := identity.RootLibraryGroups(ctx, catalog, []string{root.ID})
			if err != nil {
				return err
			}
			return authorizeTarget(ctx, "library:delete", access.Target{Kind: string(root.MediaKind), LibraryGroups: groups})
		})
	return app.recordScopeDenied(ctx, err)
}

func (app *App) ClearLibrarySearchHold(ctx context.Context, id int64) error {
	err := app.auditTransact(ctx, func(tx *store.Tx, _ *identity.AuditSink) error {
		slot, err := tx.Catalog.ItemSlot.Get(ctx, id)
		if err != nil {
			return err
		}
		placement, err := tx.Catalog.TitleSlot.Get(ctx, slot.TitleSlotID)
		if err != nil {
			return err
		}
		title, err := tx.Catalog.Title.Get(ctx, placement.TitleID)
		if err != nil {
			return err
		}
		groups, err := identity.RootLibraryGroups(ctx, tx.Catalog, []string{placement.RootFolderID})
		if err != nil {
			return err
		}
		if err := authorizeTarget(ctx, "library:execute:search", access.Target{Kind: string(title.MediaKind), LibraryGroups: groups}); err != nil {
			return err
		}
		return monitoring.ClearSearchHold(ctx, tx, id)
	})
	return app.recordScopeDenied(ctx, err)
}

func (app *App) disposeRemovedTitleDownload(ctx context.Context, tx *store.Tx, row *ent.Download) error {
	if row.TorrentTarget == "" {
		return app.planUsenetCleanup(ctx, tx, row.ID, download.RemovalRemove)
	}
	if row.ClientID == "" {
		return app.enqueueCleanup(ctx, tx, row)
	}
	if row.Retention == download.RetentionSeeding {
		return app.enqueueSeed(ctx, tx, row, 0)
	}
	return nil
}
