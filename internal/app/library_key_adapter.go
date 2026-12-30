package app

import (
	"context"
	"errors"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/importing"
	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/platform/jobkey"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
)

// ioQueue runs library file work: import, its Clean step, metadata writes,
// reindex and extraction (06-import.md IMP-093, 05-downloads.md DLD-119). It
// has PLT-032's two workers per node.
const ioQueue = downloads.ExtractQueue

// rootSlotWait is how long an import waits for a root I/O slot before it
// snoozes.
var rootSlotWait = 5 * time.Second

// libraryActions plan or execute file operations for one title, so each
// holds the title's concurrency key for its whole Plan and Execute (IMP-093).
var libraryActions = map[string]bool{
	"import":                        true,
	tvImportAction:                  true,
	releaseSourceAction:             true,
	tvReleaseSourceAction:           true,
	importing.RetireCleanAction:     true,
	importing.WriteMetadataAction:   true,
	importing.TVWriteMetadataAction: true,
	"reindex":                       true,
}

// holdLibraryKey takes the title key of a library action. It returns a nil
// ring for other actions and for a job whose subject no longer exists, which
// the action itself then handles.
func (work *attempt) holdLibraryKey(ctx context.Context) (context.Context, error) {
	if work.job.Args.Action == downloads.ExtractAction {
		return work.holdKey(ctx, libraryroots.ExtractKey(work.app.nodeID), libraryroots.ExtractBusySnooze)
	}
	if !libraryActions[work.job.Args.Action] {
		return ctx, nil
	}
	titleID, ok, err := workTitle(ctx, work.app.store.Catalog, work.job.Args)
	if err != nil || !ok {
		return ctx, err
	}
	return work.holdTitle(ctx, titleID)
}

func (work *attempt) holdTitle(ctx context.Context, titleID int64) (context.Context, error) {
	return work.holdKey(ctx, jobkey.Title(titleID), libraryroots.KeyBusySnooze)
}

// holdKey takes one slot of key for the attempt or snoozes the job.
func (work *attempt) holdKey(ctx context.Context, key string, busy func() error) (context.Context, error) {
	ring, ctx, err := work.app.holdKey(ctx, work.job.JobRow, key, busy)
	work.keys = ring
	return ctx, err
}

// releaseKeys frees the attempt's keys after it ends.
func (work attempt) releaseKeys(ctx context.Context) {
	if work.keys != nil {
		work.keys.Close(ctx)
	}
}

// checkKeys fences a completion transaction by the attempt's keys.
func (work attempt) checkKeys(ctx context.Context, tx *store.Tx) error {
	if work.keys == nil {
		return nil
	}
	return work.keys.Check(ctx, tx.SQL)
}

// holdRoot takes one of the root's I/O slots for the heavy part of an
// import. It waits briefly, then snoozes the job without spending an attempt.
// A job outside a key ring (none should reach here) runs unguarded.
func (work attempt) holdRoot(ctx context.Context, rootID string) (func(), error) {
	return holdRootSlot(ctx, work.keys, rootID)
}

// workTitle finds the title a library action works on: the title of the
// Download's first target, or of the movie item for reindex.
func workTitle(ctx context.Context, catalog *ent.Client, args workArgs) (int64, bool, error) {
	if args.Action == "reindex" {
		id, err := catalog.Title.Query().Where(title.ItemIDEQ(args.ItemID)).OnlyID(ctx)
		if ent.IsNotFound(err) {
			return 0, false, nil
		}
		return id, err == nil, err
	}
	return downloadTitle(ctx, catalog, args.Target)
}

// downloadTitle is the title of a Download's targets. Every target of one
// Download belongs to one title (EVL-091).
func downloadTitle(ctx context.Context, catalog *ent.Client, downloadID string) (int64, bool, error) {
	slotID, err := downloadrow.DownloadItemSlot(ctx, catalog, downloadID)
	if errors.Is(err, downloadrow.ErrDownloadTargetsMissing) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	slot, err := catalog.ItemSlot.Query().Where(itemslot.IDEQ(slotID)).QueryTitleSlot().Only(ctx)
	if ent.IsNotFound(err) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return slot.TitleID, true, nil
}

// holdPackTitle takes the title key of a TV pack import's series or snoozes
// the job.
func (app *App) holdPackTitle(ctx context.Context, job *rivertype.JobRow, titleSlotID int64) (*jobkey.Ring, context.Context, error) {
	slot, err := app.store.Catalog.TitleSlot.Get(ctx, titleSlotID)
	if err != nil {
		return nil, ctx, err
	}
	return app.holdKey(ctx, job, jobkey.Title(slot.TitleID), libraryroots.KeyBusySnooze)
}

// R8a keeps action dispatch and attempt lifecycle together.
func (app *App) holdKey(ctx context.Context, job *rivertype.JobRow, key string, busy func() error) (*jobkey.Ring, context.Context, error) {
	return libraryroots.HoldKey(ctx, app.store.State.DB, app.nodeID, job, key, busy)
}

func holdRootSlot(ctx context.Context, ring *jobkey.Ring, rootID string) (func(), error) {
	return libraryroots.HoldRootSlot(ctx, ring, rootID, rootSlotWait)
}
