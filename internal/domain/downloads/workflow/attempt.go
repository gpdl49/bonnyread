package workflow

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	"github.com/gpdl49/bonnyread/internal/domain/importing"
	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"
	"github.com/gpdl49/bonnyread/internal/platform/jobkey"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
)

type Attempt struct {
	Job   *river.Job[Args]
	Fence store.Fence
	// Keys holds a library action's concurrency keys (IMP-093, IMP-094).
	Keys *jobkey.Ring
	// The title key protects the current owner of a download's placement.
	// A catalogue fold can retarget the download between attempts.
	downloadTitleID int64
}

// IOQueue runs library file work: import, its Clean step, metadata writes,
// reindex and extraction (06-import.md IMP-093, 05-downloads.md DLD-119). It
// has PLT-032's two workers per node.
const IOQueue = downloads.ExtractQueue

// libraryActions plan or execute file operations for one title, so each
// holds the title's concurrency key for its whole Plan and Execute (IMP-093).
var libraryActions = map[string]bool{
	"import":                        true,
	TVImportAction:                  true,
	ReleaseSourceAction:             true,
	TVReleaseSourceAction:           true,
	importing.RetireCleanAction:     true,
	importing.WriteMetadataAction:   true,
	importing.TVWriteMetadataAction: true,
	"reindex":                       true,
}

// HoldLibraryKey takes the title key of a library action. It returns a nil
// ring for other actions and for a job whose subject no longer exists, which
// the action itself then handles.
func (work *Attempt) HoldLibraryKey(ctx context.Context, db *store.Store, nodeID string, reindexTitle ReindexTitle) (context.Context, error) {
	if work.Job.Args.Action == downloads.ExtractAction {
		return work.holdKey(ctx, db, nodeID, libraryroots.ExtractKey(nodeID), libraryroots.ExtractBusySnooze)
	}
	if !IsLibraryAction(work.Job.Args.Action) {
		return ctx, nil
	}
	titleID, ok, err := workTitle(ctx, db.Catalog, work.Job.Args, reindexTitle)
	if err != nil || !ok {
		return ctx, err
	}
	if work.Job.Args.Action != "reindex" {
		work.downloadTitleID = titleID
	}
	return work.HoldTitle(ctx, db, nodeID, titleID)
}

func (work *Attempt) HoldTitle(ctx context.Context, db *store.Store, nodeID string, titleID int64) (context.Context, error) {
	ctx, err := work.holdKey(ctx, db, nodeID, jobkey.Title(titleID), libraryroots.KeyBusySnooze)
	if err != nil {
		return ctx, err
	}
	pending, err := importing.HasPendingAutomaticRename(ctx, db.Catalog, titleID)
	if err == nil && pending {
		err = libraryroots.KeyBusySnooze()
	}
	if err != nil {
		work.ReleaseKeys(ctx)
		work.Keys = nil
	}
	return ctx, err
}

// holdKey takes one slot of key for the attempt or snoozes the job.
func (work *Attempt) holdKey(ctx context.Context, db *store.Store, nodeID string, key string, busy func() error) (context.Context, error) {
	ring, ctx, err := HoldKey(ctx, db, nodeID, work.Job.JobRow, key, busy)
	work.Keys = ring
	return ctx, err
}

func (work Attempt) ReleaseKeys(ctx context.Context) {
	libraryroots.ReleaseKeys(ctx, work.Keys)
}

func (work Attempt) CheckKeys(ctx context.Context, tx *store.Tx) error {
	if err := libraryroots.CheckKeys(ctx, work.Keys, tx); err != nil {
		return err
	}
	if work.downloadTitleID != 0 {
		titleID, ok, err := downloadTitle(ctx, tx.Catalog, work.Job.Args.Target)
		if err != nil {
			return err
		}
		if ok && titleID != work.downloadTitleID {
			return river.JobSnooze(time.Second)
		}
	}
	return nil
}

// ReindexTitle resolves the title for a movie item.
type ReindexTitle func(context.Context, *ent.Client, int64) (int64, bool, error)

func IsLibraryAction(action string) bool {
	return libraryActions[action]
}

// workTitle finds the title a library action works on: the title of the
// Download's first target, or of the movie item for reindex.
func workTitle(ctx context.Context, catalog *ent.Client, args Args, reindexTitle ReindexTitle) (int64, bool, error) {
	if args.Action == "reindex" {
		return reindexTitle(ctx, catalog, args.ItemID)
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

func HoldKey(ctx context.Context, db *store.Store, nodeID string, job *rivertype.JobRow, key string, busy func() error) (*jobkey.Ring, context.Context, error) {
	return libraryroots.HoldKey(ctx, db.State.DB, nodeID, job, key, busy)
}

// RootSlotWait is how long an import waits for a root I/O slot before snoozing.
const RootSlotWait = 5 * time.Second

// HoldRoot takes a root I/O slot for the heavy part of an import.
func (work Attempt) HoldRoot(ctx context.Context, rootID string, wait time.Duration) (func(), error) {
	return libraryroots.HoldRootSlot(ctx, work.Keys, rootID, wait)
}

func (work Attempt) Complete(ctx context.Context, db *store.Store, fn func(*store.Tx) error) error {
	return store.Complete(ctx, db, work.Fence, work.Job, func(tx *store.Tx) error {
		if err := work.CheckKeys(ctx, tx); err != nil {
			return err
		}
		if err := fn(tx); err != nil {
			return err
		}
		return tx.Publish(ctx, "jobs", "job", map[string]any{
			"type": "job", "id": strconv.FormatInt(work.Job.ID, 10), "state": "succeeded",
		})
	})
}

const clientTargetRetry = time.Minute

func WaitForClientTarget[T river.JobArgs](ctx context.Context, db *store.Store, fence store.Fence, job *river.Job[T], record func(*store.Tx) error) error {
	if err := db.Transact(ctx, func(tx *store.Tx) error {
		if err := db.CheckFence(ctx, tx, fence, job.JobRow); err != nil {
			return err
		}
		return record(tx)
	}); err != nil {
		return err
	}
	return river.JobSnooze(clientTargetRetry)
}

// ObservationDelay spaces consecutive observations of a download.
const ObservationDelay = 2 * time.Second
