package importing

import (
	"context"
	"encoding/json"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/importop"
)

// PlanPackImportOp persists a pack's immutable file effect alongside its slot
// mapping. Legacy mappings without this row are adopted using the same plan.
func PlanPackImportOp(ctx context.Context, tx *store.Tx, owner string, plan ImportOpPlan) error {
	data, err := json.Marshal(plan)
	if err != nil {
		return err
	}
	return tx.Catalog.ImportOp.Create().SetID(importOperationID(owner, plan.EffectID)).
		SetOwner(owner).SetPlan(data).SetState(importop.StatePlanned).Exec(ctx)
}

func VerifyPackImportOp(ctx context.Context, catalog *ent.Client, owner string, plan ImportOpPlan) error {
	transfer, err := PlacementWitness(ctx, catalog, owner, plan.EffectID)
	if err != nil {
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
	return placement.VerifyOwnedWitness(ctx, root, plan.Destination, plan.Fingerprint, &transfer.PublishedWitness, false)
}

// UndoPackImportOp compensates an unrecorded file effect. The pack has no
// retire set. A subsequent operator retry can stage again from its source.
func UndoPackImportOp(ctx context.Context, db *store.Store, fence ImportFence, owner string, plan ImportOpPlan) error {
	row, err := db.Catalog.ImportOp.Get(ctx, importOperationID(owner, plan.EffectID))
	if ent.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	op := importOperation{db: db, fence: fence, row: row}
	if err := json.Unmarshal(row.Plan, &op.plan); err != nil {
		return err
	}
	if !sameImportIdentity(plan, op.plan) {
		return placement.ErrConflict
	}
	if err := decodeImportEvidence(row, &op.evidence); err != nil {
		return err
	}
	if row.State == importop.StatePlanned && op.evidence.Attempt == uuid.Nil {
		return nil
	}
	switch row.State {
	case importop.StateRecorded, importop.StateCleaned, importop.StateDone:
		return store.ErrStaleClaim
	}
	root, err := placement.OpenLibrary(plan.RootPath)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := placement.VerifyMarker(root, plan.RootMarker); err != nil {
		return err
	}
	unlock, err := placement.HoldMutationLock(ctx, root)
	if err != nil {
		return err
	}
	defer unlock()
	if err := db.Transact(ctx, func(tx *store.Tx) error { return fence(ctx, tx) }); err != nil {
		return err
	}
	effect := placement.Effect{ID: plan.EffectID, Destination: plan.Destination, Fingerprint: plan.Fingerprint}
	if err := placement.UndoPackPlacement(ctx, root, effect, op.evidence.Stage); err != nil {
		return err
	}
	for _, attempt := range append(op.evidence.Incomplete, op.evidence.Attempt) {
		if attempt != uuid.Nil && (attempt != op.evidence.Attempt || op.evidence.Stage.Name == "") {
			if err := placement.RemoveIncompleteStage(root, effect, attempt); err != nil {
				return err
			}
		}
	}
	op.evidence = importOpEvidence{Resume: importop.StatePlanned}
	return op.advance(ctx, row.State, importop.StateFailed)
}
