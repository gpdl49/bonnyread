package importing

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/importop"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// ImportOpPlan is the immutable input to one placement. EffectID also
// names retirement entries written by versions predating ImportOp.
type ImportOpPlan struct {
	EffectID    string
	RootID      string
	RootPath    string
	RootMarker  uuid.UUID
	Source      string
	Destination string
	Fingerprint placement.Fingerprint
	Mode        placement.Mode
	Methods     []placement.Method
	Private     bool
	Retire      []model.RetiredFile
	Moves       []LibraryMove
	MovieID     int64
	KeepDir     string
}

type ImportFence func(context.Context, *store.Tx) error

type importOperation struct {
	db       *store.Store
	fence    ImportFence
	row      *ent.ImportOp
	evidence importOpEvidence
}

type importOpEvidence struct {
	Stage      placement.StagedTransfer
	Attempt    uuid.UUID
	Incomplete []uuid.UUID
	Resume     importop.State
}

func importOperationID(owner, effectID string) string {
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte("bonnyread/import/v1/"+owner+"/"+effectID)).String()
}

func openImportOperation(ctx context.Context, db *store.Store, fence ImportFence, owner string, plan ImportOpPlan) (*importOperation, error) {
	data, err := json.Marshal(plan)
	if err != nil {
		return nil, err
	}
	id := importOperationID(owner, plan.EffectID)
	op := &importOperation{db: db, fence: fence}
	err = db.Transact(ctx, func(tx *store.Tx) error {
		if err := fence(ctx, tx); err != nil {
			return err
		}
		row, err := tx.Catalog.ImportOp.Get(ctx, id)
		if ent.IsNotFound(err) {
			row, err = tx.Catalog.ImportOp.Create().SetID(id).SetOwner(owner).SetPlan(data).SetState(importop.StatePlanned).Save(ctx)
		}
		if err != nil {
			return err
		}
		if !bytes.Equal(row.Plan, data) {
			return fmt.Errorf("%w: the stored import plan differs", placement.ErrConflict)
		}
		op.row = row
		if len(row.Evidence) == 0 {
			return nil
		}
		return json.Unmarshal(row.Evidence, &op.evidence)
	})
	return op, err
}

func (op *importOperation) advance(ctx context.Context, from, to importop.State) error {
	if op.row.State != from {
		return nil
	}
	evidence, err := json.Marshal(op.evidence)
	if err != nil {
		return err
	}
	err = op.db.Transact(ctx, func(tx *store.Tx) error {
		if err := op.fence(ctx, tx); err != nil {
			return err
		}
		count, err := tx.Catalog.ImportOp.Update().Where(importop.IDEQ(op.row.ID), importop.StateEQ(from)).
			SetState(to).SetEvidence(evidence).Save(ctx)
		if err == nil && count != 1 {
			return store.ErrStaleClaim
		}
		return err
	})
	if err == nil {
		op.row.State = to
	}
	return err
}

func (op *importOperation) resumePlacement(ctx context.Context) error {
	if op.row.State != importop.StateFailed {
		return nil
	}
	resume := op.evidence.Resume
	if resume == "" || resume == importop.StateFailed {
		return placement.ErrConflict
	}
	op.evidence.Resume = ""
	return op.advance(ctx, importop.StateFailed, resume)
}

func (op *importOperation) blockPlacement(ctx context.Context) error {
	op.evidence.Resume = op.row.State
	return op.advance(ctx, op.row.State, importop.StateFailed)
}

func (op *importOperation) startPlacement(ctx context.Context, root *os.Root, effect *placement.Effect) error {
	if op.row.State != importop.StatePlanned {
		return nil
	}
	if op.evidence.Attempt != uuid.Nil {
		op.evidence.Incomplete = append(op.evidence.Incomplete, op.evidence.Attempt)
	}
	op.evidence.Attempt = effect.AttemptID
	if err := op.advance(ctx, importop.StatePlanned, importop.StatePlanned); err != nil {
		return err
	}
	for _, attempt := range op.evidence.Incomplete {
		if err := placement.RemoveIncompleteStage(root, *effect, attempt); err != nil {
			return err
		}
	}
	op.evidence.Incomplete = nil
	return nil
}

func (op *importOperation) transferJournal(ctx context.Context, effect *placement.Effect) error {
	switch op.row.State {
	case importop.StatePlanned, importop.StateStaged, importop.StateTransformed, importop.StateRetired, importop.StateCommitted:
	default:
		return fmt.Errorf("%w: cannot place an import in state %s", placement.ErrConflict, op.row.State)
	}
	retire := effect.BeforePublish
	effect.BeforePublish = func(published bool) error {
		if op.row.State == importop.StatePlanned && published {
			// Placement selects legacy evidence after verifying the existing
			// file. Retirement still has to run for every other old path.
			if retire != nil {
				return retire(true)
			}
			return nil
		}
		if retire != nil {
			if err := op.db.Transact(ctx, func(tx *store.Tx) error { return op.fence(ctx, tx) }); err != nil {
				return err
			}
			if err := retire(published); err != nil {
				return err
			}
		}
		return op.advance(ctx, importop.StateTransformed, importop.StateRetired)
	}
	effect.Journal = &placement.TransferJournal{
		Retired:   op.row.State == importop.StateRetired || op.row.State == importop.StateCommitted,
		KeepStage: effect.RequireWitness,
		Select: func(stage placement.StagedTransfer) error {
			op.evidence.Stage = stage
			err := op.advance(ctx, importop.StatePlanned, importop.StateStaged)
			if errors.Is(err, store.ErrStaleClaim) {
				return errors.Join(err, placement.ErrStageUnselected)
			}
			return err
		},
		Transformed: func() error {
			return op.advance(ctx, importop.StateStaged, importop.StateTransformed)
		},
		Published: func() error {
			// An already published legacy file has no selected staging name.
			if op.evidence.Stage.Name == "" {
				if err := op.advance(ctx, importop.StateTransformed, importop.StateRetired); err != nil {
					return err
				}
			}
			if op.row.State == importop.StateCommitted {
				return nil
			}
			if op.row.State != importop.StateRetired {
				return errors.New("import publication has no recorded retirement checkpoint")
			}
			return op.advance(ctx, importop.StateRetired, importop.StateCommitted)
		},
	}
	if op.row.State != importop.StatePlanned {
		effect.Journal.Selected = &op.evidence.Stage
	}
	return nil
}

// VerifyCommittedImportOps verifies the saved publication after the other
// targets have been placed and immediately before the caller enters Record.
func VerifyCommittedImportOps(ctx context.Context, catalog *ent.Client, owner string) error {
	rows, err := catalog.ImportOp.Query().Where(importop.OwnerEQ(owner), importop.StateEQ(importop.StateCommitted)).All(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		var plan ImportOpPlan
		if err := json.Unmarshal(row.Plan, &plan); err != nil {
			return err
		}
		if err := verifyImportPublication(ctx, plan); err != nil {
			return err
		}
	}
	return nil
}

// RecordImportOps records the placements in the same transaction as their
// catalogue rows and Download outcomes.
func RecordImportOps(ctx context.Context, tx *store.Tx, downloadID string) error {
	_, err := tx.Catalog.ImportOp.Update().Where(importop.OwnerEQ(downloadID), importop.StateEQ(importop.StateCommitted)).
		SetState(importop.StateRecorded).Save(ctx)
	return err
}

// RecordImportOp settles a single placement atomically with the kind's
// catalogue work. Packs can record each file independently.
func RecordImportOp(ctx context.Context, tx *store.Tx, owner, effectID string) error {
	updated, err := tx.Catalog.ImportOp.Update().Where(importop.IDEQ(importOperationID(owner, effectID)),
		importop.StateEQ(importop.StateCommitted)).SetState(importop.StateRecorded).Save(ctx)
	if err == nil && updated != 1 {
		return store.ErrStaleClaim
	}
	return err
}

// CleanPackImportOp accepts recorded legacy evidence, verifies the published
// file and reconciles the old stage before marking the shared op cleaned.
func CleanPackImportOp(ctx context.Context, db *store.Store, fence ImportFence, owner string, plan ImportOpPlan, cleanLegacy func() error) error {
	op, err := openImportOperation(ctx, db, fence, owner, plan)
	if err != nil {
		return err
	}
	switch op.row.State {
	case importop.StateDone, importop.StateCleaned:
		return nil
	case importop.StateRecorded, importop.StatePlanned:
	default:
		return store.ErrStaleClaim
	}
	if err := verifyImportPublication(ctx, plan); err != nil {
		return err
	}
	if err := op.advance(ctx, importop.StatePlanned, importop.StateRecorded); err != nil {
		return err
	}
	root, err := placement.OpenLibrary(plan.RootPath)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := placement.VerifyMarker(root, plan.RootMarker); err != nil {
		return err
	}
	if err := placement.CleanSelectedStage(ctx, root, placement.Effect{ID: plan.EffectID, Destination: plan.Destination,
		Fingerprint: plan.Fingerprint}, op.evidence.Stage.Name); err != nil {
		return err
	}
	if err := cleanLegacy(); err != nil {
		return err
	}
	return op.advance(ctx, importop.StateRecorded, importop.StateCleaned)
}

func FinishImportOp(ctx context.Context, tx *store.Tx, owner, effectID string) error {
	return tx.Catalog.ImportOp.Update().Where(importop.IDEQ(importOperationID(owner, effectID)),
		importop.StateEQ(importop.StateCleaned)).SetState(importop.StateDone).Exec(ctx)
}

func cleanImportSources(ctx context.Context, catalog *ent.Client, row *ent.Download, keepCompleted bool, files SourceReleaser) error {
	rows, err := catalog.ImportOp.Query().Where(importop.OwnerEQ(row.ID),
		importop.StateIn(importop.StateRecorded, importop.StateCleaned, importop.StateDone)).All(ctx)
	if err != nil {
		return err
	}
	if len(rows) == 0 && row.LibraryPath != "" {
		return verifyLegacyPublication(ctx, catalog, row)
	}
	plans := make([]ImportOpPlan, 0, len(rows))
	for _, row := range rows {
		if row.State != importop.StateRecorded {
			continue
		}
		var plan ImportOpPlan
		if err := json.Unmarshal(row.Plan, &plan); err != nil {
			return err
		}
		root, err := catalog.RootFolder.Get(ctx, plan.RootID)
		if err != nil {
			return err
		}
		if root.Path != plan.RootPath || root.Marker != plan.RootMarker {
			return placement.ErrConflict
		}
		if err := verifyImportPublication(ctx, plan); err != nil {
			return fmt.Errorf("cleanup withheld because the recorded destination %q could not be verified: %w", plan.Destination, err)
		}
		plans = append(plans, plan)
	}
	if !keepCompleted {
		for _, plan := range plans {
			if plan.Mode == placement.ModeRelease {
				if err := files.ReleaseSource(placement.Effect{ID: plan.EffectID, Source: plan.Source, Destination: plan.Destination,
					RootPath: plan.RootPath, RootMarker: plan.RootMarker, Fingerprint: plan.Fingerprint}); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func verifyLegacyPublication(ctx context.Context, catalog *ent.Client, row *ent.Download) error {
	var root *ent.RootFolder
	var err error
	if row.RootFolderID == nil {
		root, err = libraryroots.DefaultMovieRoot(ctx, catalog)
	} else {
		root, err = catalog.RootFolder.Get(ctx, *row.RootFolderID)
	}
	if err != nil {
		return err
	}
	return verifyImportPublication(ctx, ImportOpPlan{RootPath: root.Path, RootMarker: root.Marker,
		Destination: filepath.FromSlash(row.LibraryPath),
		Fingerprint: placement.Fingerprint{SHA256: row.Sha256, Size: row.SizeBytes}})
}

func verifyImportPublication(ctx context.Context, plan ImportOpPlan) error {
	root, err := placement.OpenLibrary(plan.RootPath)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := placement.VerifyMarker(root, plan.RootMarker); err != nil {
		return err
	}
	return placement.VerifyFingerprint(ctx, root, plan.Destination, plan.Fingerprint)
}
