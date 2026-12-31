package importing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/domain/importing/recycle"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/importop"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

type mutationCheckpointKey struct{}
type deletionSharedLockKey struct{}

var localDeletionLocks sync.Map // root marker (uuid.UUID) -> release notification (chan struct{})

// holdDeletionMutationLock uses the filesystem lock when available. On a
// filesystem without shared locks, P1's single server process serialises
// deletions and their recovery by root marker.
func holdDeletionMutationLock(ctx context.Context, root *os.Root, marker uuid.UUID) (func(), error) {
	holdShared := placement.HoldRequiredMutationLock
	if override, ok := ctx.Value(deletionSharedLockKey{}).(func(context.Context, *os.Root) (func(), error)); ok {
		holdShared = override
	}
	unlock, err := holdShared(ctx, root)
	if !errors.Is(err, placement.ErrMutationLockUnsupported) {
		return unlock, err
	}
	released := make(chan struct{})
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		current, held := localDeletionLocks.LoadOrStore(marker, released)
		if !held {
			return func() {
				localDeletionLocks.Delete(marker)
				close(released)
			}, nil
		}
		select {
		case <-current.(chan struct{}):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// LibraryMove belongs to a recorded rename or deletion. An empty To path
// retires the file without publishing a replacement.
type LibraryMove struct {
	SearchAgain bool
	TitleSlotID int64
	FileID      int64
	ExtraID     int64
	From, To    string
	Fingerprint placement.Fingerprint
	Witness     model.FileWitness
}

// LibraryMutation finds the unfinished immutable plan for this owner. A later
// invocation must continue the original paths even if naming has changed.
func LibraryMutation(ctx context.Context, catalog *ent.Client, owner string) (ImportOpPlan, bool, error) {
	row, err := catalog.ImportOp.Query().Where(importop.OwnerEQ(owner),
		importop.StateNotIn(importop.StateDone, importop.StateFailed)).Only(ctx)
	if ent.IsNotFound(err) {
		return ImportOpPlan{}, false, nil
	}
	var plan ImportOpPlan
	if err == nil {
		err = json.Unmarshal(row.Plan, &plan)
	}
	return plan, err == nil, err
}

func LibraryMutationOwners(ctx context.Context, catalog *ent.Client, prefix string) ([]string, error) {
	return catalog.ImportOp.Query().Where(importop.OwnerHasPrefix(prefix),
		importop.StateNotIn(importop.StateDone, importop.StateFailed)).Select(importop.FieldOwner).Strings(ctx)
}

const AutomaticRenameOwner = "rename:auto:"

func AutomaticRenameTitle(titleID int64) string {
	return AutomaticRenameOwner + strconv.FormatInt(titleID, 10) + ":"
}

// HasPendingAutomaticRename lets imports wait for a crashed rename even
// after the crashed worker's title key expires.
func HasPendingAutomaticRename(ctx context.Context, catalog *ent.Client, titleID int64) (bool, error) {
	return catalog.ImportOp.Query().Where(importop.OwnerHasPrefix(AutomaticRenameTitle(titleID)),
		importop.StateNotIn(importop.StateDone, importop.StateFailed)).Exist(ctx)
}

// PendingRenamePaths excludes unfinished library mutations from scan
// reconciliation, including an original temporarily held under a hidden name.
func PendingRenamePaths(ctx context.Context, catalog *ent.Client, rootID string) (map[string]bool, error) {
	rows, err := catalog.ImportOp.Query().Where(importop.Or(importop.OwnerHasPrefix("rename:"), importop.OwnerHasPrefix(deleteOwnerPrefix)),
		importop.StateNotIn(importop.StateDone, importop.StateFailed)).All(ctx)
	if err != nil {
		return nil, err
	}
	paths := make(map[string]bool)
	for _, row := range rows {
		var plan ImportOpPlan
		if err := json.Unmarshal(row.Plan, &plan); err != nil {
			return nil, err
		}
		if plan.RootID == rootID {
			for _, move := range plan.Moves {
				paths[placement.LibraryPathKey(move.From)] = true
				if move.To != "" {
					paths[placement.LibraryPathKey(move.To)] = true
				}
				if plan.RenameFolderKey != "" {
					if relative, ok := strings.CutPrefix(move.From, plan.RenameFolderFrom+"/"); ok {
						paths[placement.LibraryPathKey(plan.RenameFolderTo+"/"+relative)] = true
					}
				}
			}
		}
	}
	return paths, nil
}

// ExecuteLibraryMutation runs moves and deletes through the same journal
// and retains the verified old paths through Record. The caller's record
// callback only writes the catalogue and outbox.
var ErrMutationRejected = errors.New("the catalogue no longer allows this operation")

func ExecuteLibraryMutation(ctx context.Context, db *store.Store, owner string, plan ImportOpPlan,
	suppress func(string, string), record func(*store.Tx) error) error {
	return executeLibraryMutation(ctx, db, owner, plan, suppress, nil, record, "")
}

// ExecuteLibraryMutationFenced checks the caller's claim at every journal write.
func ExecuteLibraryMutationFenced(ctx context.Context, db *store.Store, owner string, plan ImportOpPlan,
	suppress func(string, string), check ImportFence, record func(*store.Tx) error) error {
	return executeLibraryMutation(ctx, db, owner, plan, suppress, check, record, "")
}

// recoveryID identifies an existing journal. Recovery must never create or
// replay the unrecorded part of an operation.
func executeLibraryMutation(ctx context.Context, db *store.Store, owner string, plan ImportOpPlan,
	suppress func(string, string), check ImportFence, record func(*store.Tx) error, recoveryID string) (result error) {
	registered, err := db.Catalog.RootFolder.Get(ctx, plan.RootID)
	if err != nil {
		return err
	}
	if registered.Marker != plan.RootMarker || registered.ReadOnly {
		return placement.ErrConflict
	}
	plan.RootPath = registered.Path
	root, err := placement.OpenLibrary(plan.RootPath)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := placement.VerifyMarker(root, plan.RootMarker); err != nil {
		return err
	}
	var unlock func()
	if strings.HasPrefix(owner, deleteOwnerPrefix) {
		unlock, err = holdDeletionMutationLock(ctx, root, plan.RootMarker)
	} else {
		unlock, err = placement.HoldMutationLock(ctx, root)
	}
	if err != nil {
		return err
	}
	defer unlock()
	fence := func(ctx context.Context, tx *store.Tx) error {
		row, err := tx.Catalog.RootFolder.Get(ctx, plan.RootID)
		if err != nil {
			return err
		}
		if row.Path != plan.RootPath || row.Marker != plan.RootMarker || row.ReadOnly {
			return placement.ErrConflict
		}
		if check != nil {
			return check(ctx, tx)
		}
		return nil
	}
	if recoveryID != "" {
		// The listing that prompted recovery may have caught a live
		// deletion. Read its state only after acquiring its root lock.
		return recoverLibraryDeletion(ctx, db, root, plan, fence, recoveryID, suppress)
	}
	if strings.HasPrefix(owner, deleteOwnerPrefix) {
		file, err := db.Catalog.CatalogFile.Get(ctx, plan.Moves[0].FileID)
		if err != nil {
			return err
		}
		if err := checkFileImports(ctx, db.Catalog, file); err != nil {
			return err
		}
	}
	if plan.RenameFolderFrom != "" && plan.RenameFolderKey == "" {
		started, err := db.Catalog.ImportOp.Query().Where(importop.IDEQ(importOperationID(owner, plan.EffectID))).Exist(ctx)
		if err != nil {
			return err
		}
		if !started {
			// Check again under the filesystem lock. Another title may have
			// taken the folder between planning and the first journal write.
			if _, err := root.Lstat(filepath.FromSlash(plan.RenameFolderTo)); !errors.Is(err, fs.ErrNotExist) {
				return errors.Join(placement.ErrConflict, err)
			}
			paths := make([]string, 0, len(plan.Moves))
			for _, move := range plan.Moves {
				paths = append(paths, move.From)
			}
			if err := placement.VerifyFolderContents(root, plan.RenameFolderFrom, paths); err != nil {
				return err
			}
		}
	}
	op, err := openImportOperation(ctx, db, fence, owner, plan)
	if err != nil {
		return err
	}

	if op.row.State == importop.StateFailed {
		return ErrMutationRejected
	}
	if observe, ok := ctx.Value(mutationCheckpointKey{}).(func(importop.State)); ok {
		op.checkpoint = observe
		observe(op.row.State)
	}
	moves := plan.Moves
	caseFolder := plan.RenameFolderKey != ""
	if caseFolder {
		moves = make([]LibraryMove, 0, len(plan.Moves))
		for _, move := range plan.Moves {
			suppress(plan.RootID, move.From)
			suppress(plan.RootID, move.To)
			relative, ok := strings.CutPrefix(move.From, plan.RenameFolderFrom+"/")
			if !ok {
				return ErrMutationRejected
			}
			move.From = plan.RenameFolderTo + "/" + relative
			if move.From != move.To {
				moves = append(moves, move)
			}
		}
		// Resume a directory move that stopped at its temporary name
		// before either staging or compensating the individual files.
		if op.row.State == importop.StatePlanned && !op.evidence.Compensating {
			if _, err := root.Lstat(filepath.FromSlash(plan.RenameFolderFrom)); err == nil {
				exact, err := placement.ExactLibraryEntry(root, plan.RenameFolderFrom)
				if err != nil {
					return err
				}
				if exact {
					paths := make([]string, 0, len(plan.Moves))
					for _, move := range plan.Moves {
						paths = append(paths, move.From)
					}
					if err := placement.VerifyFolderContents(root, plan.RenameFolderFrom, paths); err != nil {
						if errors.Is(err, placement.ErrConflict) {
							return errors.Join(err, op.advance(ctx, op.row.State, importop.StateFailed))
						}
						return err
					}
				}
			}
			if err := placement.RestyleFolder(root, plan.RenameFolderFrom, plan.RenameFolderTo, op.row.ID, plan.RenameFolderKey); err != nil {
				exact, checkErr := placement.ExactLibraryEntry(root, plan.RenameFolderFrom)
				if (errors.Is(err, placement.ErrConflict) || errors.Is(err, fs.ErrExist)) && checkErr == nil && exact {
					return errors.Join(err, op.advance(ctx, op.row.State, importop.StateFailed))
				}
				// A directory at the temporary name still needs replay.
				return fmt.Errorf("case-only folder rename remains pending: %v", errors.Join(err, checkErr))
			}
		}
	}
	undo := func() error {
		if caseFolder {
			exact, err := placement.ExactLibraryEntry(root, plan.RenameFolderFrom)
			if err != nil {
				return err
			}
			if exact {
				key, err := placement.RenameFolderKey(root, plan.RenameFolderFrom)
				if err != nil || key != plan.RenameFolderKey {
					return errors.Join(placement.ErrConflict, err)
				}
				return op.advance(ctx, op.row.State, importop.StateFailed)
			}
			staged, err := placement.FolderRenameAtStage(root, plan.RenameFolderFrom, op.row.ID)
			if err != nil {
				return err
			}
			if staged {
				if err := placement.RestyleFolder(root, plan.RenameFolderTo, plan.RenameFolderFrom, op.row.ID, plan.RenameFolderKey); err != nil {
					return err
				}
				return op.advance(ctx, op.row.State, importop.StateFailed)
			}
		}
		for i := len(moves) - 1; i >= 0; i-- {
			move := moves[i]
			if err := placement.UndoLibraryMove(ctx, root, op.row.ID, move.From, move.To, move.Fingerprint, move.Witness); err != nil {
				return err
			}
		}
		if caseFolder {
			if err := placement.RestyleFolder(root, plan.RenameFolderTo, plan.RenameFolderFrom, op.row.ID, plan.RenameFolderKey); err != nil {
				return err
			}
		}
		return op.advance(ctx, op.row.State, importop.StateFailed)
	}
	if op.evidence.Compensating {
		if err := undo(); err != nil {
			return err
		}
		return ErrMutationRejected
	}
	defer func() {
		if !errors.Is(result, ErrMutationRejected) && !errors.Is(result, fs.ErrExist) && !errors.Is(result, placement.ErrConflict) {
			return
		}
		switch op.row.State {
		case importop.StatePlanned, importop.StateStaged, importop.StateTransformed, importop.StateRetired, importop.StateCommitted:
			op.evidence.Compensating = true
			if err := op.advance(ctx, op.row.State, op.row.State); err != nil {
				result = errors.Join(result, err)
				return
			}
			result = errors.Join(result, undo())
		}
	}()
	if op.row.State == importop.StatePlanned {
		for _, move := range moves {
			if err := placement.StageLibraryMove(ctx, root, op.row.ID, move.From, move.To, move.Fingerprint, move.Witness); err != nil {
				return err
			}
		}
		if err := op.advance(ctx, importop.StatePlanned, importop.StateStaged); err != nil {
			return err
		}
	}
	if err := op.advance(ctx, importop.StateStaged, importop.StateTransformed); err != nil {
		return err
	}
	if op.row.State == importop.StateTransformed {
		for _, move := range moves {
			old := filepath.FromSlash(move.From)
			if err := placement.VerifyLibraryMoveSource(ctx, root, op.row.ID, move.From, move.To, move.Fingerprint, move.Witness); err != nil {
				return err
			}
			suppress(plan.RootID, move.From)
			if err := placement.Retire(plan.RootPath, plan.RootMarker, old, op.row.ID); err != nil {
				return err
			}
		}
		if err := op.advance(ctx, importop.StateTransformed, importop.StateRetired); err != nil {
			return err
		}
	}
	if op.row.State == importop.StateRetired {
		for _, move := range moves {
			if move.To != "" {
				suppress(plan.RootID, move.To)
				if err := placement.PublishLibraryMove(ctx, root, op.row.ID, move.To, move.Fingerprint, move.Witness); err != nil {
					return err
				}
			}
		}
		if err := op.advance(ctx, importop.StateRetired, importop.StateCommitted); err != nil {
			return err
		}
	}
	if op.row.State == importop.StateCommitted {
		if err := verifyLibraryMoveTargets(ctx, root, plan.Moves); err != nil {
			return err
		}
		if err := db.Transact(ctx, func(tx *store.Tx) error {
			if err := fence(ctx, tx); err != nil {
				return err
			}
			if err := RecordImportOp(ctx, tx, owner, plan.EffectID); err != nil {
				return err
			}
			return record(tx)
		}); err != nil {
			return err
		}
		op.row.State = importop.StateRecorded
		if op.checkpoint != nil {
			op.checkpoint(op.row.State)
		}
	}
	return cleanLibraryMutation(ctx, root, op, plan, moves)
}

// moves are plan.Moves as they appear after a folder rename, if any.
func cleanLibraryMutation(ctx context.Context, root *os.Root, op *importOperation, plan ImportOpPlan, moves []LibraryMove) error {
	if op.row.State == importop.StateRecorded {
		if err := verifyLibraryMoveTargets(ctx, root, plan.Moves); err != nil {
			return err
		}
		for i, move := range moves {
			if i < len(plan.Retire) && plan.Retire[i].BinPath != "" {
				retired := filepath.FromSlash(placement.RetiredName(move.From, op.row.ID))
				witness := move.Witness
				if err := placement.VerifyWitness(ctx, root, retired, move.Fingerprint, &witness, true); err != nil && !errors.Is(err, fs.ErrNotExist) {
					return err
				}
				file := plan.Retire[i]
				if err := recycle.MoveTo(plan.RootPath, retired, file.Bin, file.BinPath); err != nil {
					return err
				}
			}
			if err := placement.CleanLibraryMove(ctx, root, op.row.ID, move.From, move.To, move.Fingerprint, move.Witness); err != nil {
				return err
			}
			placement.RemoveEmptyParents(root, move.From, plan.KeepDir)
		}
		if err := op.advance(ctx, importop.StateRecorded, importop.StateCleaned); err != nil {
			return err
		}
	}
	return op.advance(ctx, importop.StateCleaned, importop.StateDone)
}

func verifyLibraryMoveTargets(ctx context.Context, root *os.Root, moves []LibraryMove) error {
	for _, move := range moves {
		if move.To != "" {
			saved := move.Witness
			if err := placement.VerifyWitness(ctx, root, filepath.FromSlash(move.To), move.Fingerprint, &saved, true); err != nil {
				return err
			}
		}
	}
	return nil
}
