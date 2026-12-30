package pcdstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/gpdl49/bonnyread/internal/platform/store"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/merge"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcddatabase"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdentity"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// ErrPcdStalePin reports a refresh prepared against an obsolete pin revision.
var ErrPcdStalePin = errors.New("profile database pin changed since it was read")

// PcdPin is the upstream provenance committed for a database. An empty
// Commit means the database has never been pinned.
type PcdPin struct {
	Commit     string
	AppliedOps []model.PcdAppliedOp
	Revision   int64
}

// PcdUpstreamUpdate replaces an existing entity's upstream document. The
// document may change its name while retaining the entity's identity.
type PcdUpstreamUpdate struct {
	EntityID         int64
	ExpectedRevision int64
	Upstream         map[string]merge.Value
}

// PcdRefresh is a prepared refresh of existing entities at a target commit.
// Read the expected pin revision before preparing the entity updates.
type PcdRefresh struct {
	DatabaseID          int64
	ExpectedPinRevision int64
	TargetCommit        string
	AppliedOps          []model.PcdAppliedOp
	Updates             []PcdUpstreamUpdate
}

// PcdRefreshResult contains the committed pin and the results for the
// supplied updates, keyed by entity ID. A same-target retry has no updates.
type PcdRefreshResult struct {
	Pin     PcdPin
	Updates map[int64]PcdWriteResult
}

func (repo *Repository) ReadPcdPin(ctx context.Context, databaseID int64) (PcdPin, error) {
	row, err := repo.db.Catalog.PcdDatabase.Get(ctx, databaseID)
	if err != nil {
		return PcdPin{}, err
	}
	return pcdPin(row), nil
}

func pcdPin(row *ent.PcdDatabase) PcdPin {
	pin := PcdPin{Revision: row.PinRevision, AppliedOps: row.AppliedOps}
	if row.PinnedCommit != nil {
		pin.Commit = *row.PinnedCommit
	}
	return pin
}

// RefreshPcdUpstream commits upstream documents, their patch outcomes, and
// the pin together. The input contains prepared documents and a manifest
// of the files applied at the target commit.
func (repo *Repository) RefreshPcdUpstream(ctx context.Context, refresh PcdRefresh) (PcdRefreshResult, error) {
	if err := refresh.check(); err != nil {
		return PcdRefreshResult{}, err
	}
	var result PcdRefreshResult
	err := repo.db.Transact(ctx, func(tx *store.Tx) error {
		database, err := repo.lockPcdDatabase(ctx, tx, refresh.DatabaseID)
		if err != nil {
			return err
		}
		if database.Kind == pcddatabase.KindLocal {
			return fmt.Errorf("%w: local database %d has no upstream", ErrPcdUnsupported, database.ID)
		}
		result.Pin = pcdPin(database)
		if result.Pin.Commit == refresh.TargetCommit {
			return nil
		}
		if result.Pin.Revision != refresh.ExpectedPinRevision {
			return fmt.Errorf("%w: database %d is at revision %d, expected %d",
				ErrPcdStalePin, database.ID, result.Pin.Revision, refresh.ExpectedPinRevision)
		}

		result.Updates = make(map[int64]PcdWriteResult, len(refresh.Updates))
		for _, update := range refresh.Updates {
			row, err := tx.Catalog.PcdEntity.Query().
				Where(pcdentity.ID(update.EntityID), pcdentity.DatabaseID(database.ID)).Only(ctx)
			if err != nil {
				return err
			}
			state, patches, err := repo.loadPcdEntityForWrite(ctx, tx, database, row, update.ExpectedRevision)
			if err != nil {
				return err
			}
			write, err := repo.updatePcdUpstream(ctx, tx, state, patches, update.Upstream)
			if err != nil {
				return err
			}
			result.Updates[row.ID] = write
		}
		if _, err := repo.MaterialisePcd(ctx, tx, database.ID); err != nil {
			return err
		}

		ops := refresh.AppliedOps
		if ops == nil {
			ops = []model.PcdAppliedOp{}
		}
		row, err := tx.Catalog.PcdDatabase.UpdateOneID(database.ID).
			SetPinnedCommit(refresh.TargetCommit).SetAppliedOps(ops).AddPinRevision(1).Save(ctx)
		if err != nil {
			return err
		}
		result.Pin = pcdPin(row)
		return nil
	})
	if err != nil {
		return PcdRefreshResult{}, err
	}
	return result, nil
}

func (refresh PcdRefresh) check() error {
	if refresh.ExpectedPinRevision <= 0 {
		return fmt.Errorf("%w: a refresh must name the pin revision it was prepared against", ErrPcdStalePin)
	}
	if strings.TrimSpace(refresh.TargetCommit) == "" {
		return errors.New("PCD refresh requires a target commit")
	}
	paths := make(map[string]struct{}, len(refresh.AppliedOps))
	for _, op := range refresh.AppliedOps {
		hash, err := hex.DecodeString(op.SHA256)
		if op.Path == "" || err != nil || len(hash) != sha256.Size {
			return fmt.Errorf("invalid PCD applied operation %q", op.Path)
		}
		if _, duplicate := paths[op.Path]; duplicate {
			return fmt.Errorf("duplicate PCD applied operation %q", op.Path)
		}
		paths[op.Path] = struct{}{}
	}
	ids := make(map[int64]struct{}, len(refresh.Updates))
	for _, update := range refresh.Updates {
		if update.ExpectedRevision <= 0 {
			return errNoRevision
		}
		if _, duplicate := ids[update.EntityID]; duplicate {
			return fmt.Errorf("duplicate PCD refresh entity %d", update.EntityID)
		}
		ids[update.EntityID] = struct{}{}
	}
	return nil
}
