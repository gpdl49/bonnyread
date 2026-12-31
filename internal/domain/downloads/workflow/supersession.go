package workflow

import (
	"context"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/blackholestate"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/tvpackdownload"
	"github.com/riverqueue/river/rivertype"
)

func CommitReplacement(ctx context.Context, tx *store.Tx, r downloads.GrabReplacement, replacement *ent.Download,
	db *store.Store, itemID int64, owner func() string,
	enqueue func(context.Context, *store.Tx, Args, time.Duration) (*rivertype.JobRow, error)) error {
	cleanup := func(ctx context.Context, tx *store.Tx, row *ent.Download) error {
		_, err := enqueue(ctx, tx, Args{Action: downloads.ClientCleanupAction, ItemID: itemID, Target: row.ID,
			Owner: owner(), UsenetTarget: row.UsenetTarget, TorrentTarget: row.TorrentTarget}, 0)
		return err
	}
	return r.Apply(ctx, tx, replacement, func(ctx context.Context, tx *store.Tx, old *ent.Download) error {
		if store.CheckTVDownloadResumable(old) != nil {
			return nil
		}
		if old.TorrentTarget == "" {
			return downloads.NewCleanup(db, false, false, cleanup).PlanUsenetCleanup(ctx, tx, old.ID, download.RemovalRemoveData)
		}
		if !old.AddIntent && old.ClientID == "" {
			return nil
		}
		blackhole, err := tx.Catalog.BlackholeState.Query().Where(blackholestate.DownloadIDEQ(old.ID)).Exist(ctx)
		if err != nil || blackhole {
			return err
		}
		update := tx.Catalog.Download.UpdateOneID(old.ID)
		pack, err := tx.Catalog.TVPackDownload.Query().Where(tvpackdownload.DownloadIDEQ(old.ID)).Exist(ctx)
		if err != nil {
			return err
		}
		if !pack && downloads.KnownPublic(old.Private) {
			update.SetRemoval(download.RemovalRemoveData)
		}
		if old.ClientID == "" {
			row, err := update.Save(ctx)
			if err != nil {
				return err
			}
			return cleanup(ctx, tx, row)
		}
		row, err := update.SetRetention(download.RetentionSeeding).SetRetentionDetail(downloads.RetentionSeeding).Save(ctx)
		if err != nil {
			return err
		}
		return EnqueueSeed(ctx, tx, row, 0, owner, enqueue)
	})
}
