package importing

import (
	"context"
	"errors"
	os "os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	importpipeline "github.com/gpdl49/bonnyread/internal/domain/importing/pipeline"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
)

// Per-target import (EVL-090, IMP-036/037). A Download's first target is
// journaled and placed as before. Every other pending target, typically
// one attached by a later grab of the same release (EVL-091), gets its own
// library file under its slot's root and naming scheme:
//
//  1. Plan: the destination is computed once and journaled on the
//     DownloadTarget before anything is placed (IMP-042).
//  2. Place: after the first target's file, with the retain-source order,
//     so the first target's move is the one that releases the source
//     (IMP-052). Each placement replays like the first one's.
//  3. Record: in the first target's Record Tx, each placed target gets its
//     MediaFile and is imported; a refused target is settled not_wanted or
//     rejected(code) under the reason policy, which frees its slot.
//
// A refused extra target does not hold back the first one: the Download
// still completes. DLD-087's import_blocked(partial) needs the accept-partial
// and manual-import actions, which are not built, so it would never clear.

// TargetPlacement is what became of one extra target before Record.
type TargetPlacement struct {
	Target   *ent.DownloadTarget
	Root     *ent.RootFolder
	Transfer placement.Transfer
	// code is set when the target was refused before Record.
	Code importpipeline.Code
}

// TargetEffectID is the journal effect id of an extra target's placement.
// It stays within placement's 64-character id alphabet.
func TargetEffectID(downloadID string, targetID int64) string {
	return downloadID + "-t" + strconv.FormatInt(targetID, 10)
}

// planExtraTarget journals an extra target's destination in its own fenced
// Tx, unless it already has one.
func PlanExtraTarget(ctx context.Context, db *store.Store, checkFence func(context.Context, *store.Tx) error, target *ent.DownloadTarget, plan func() (rootID, libraryPath string, err error)) (*ent.DownloadTarget, error) {
	if target.LibraryPath != nil {
		return target, nil
	}
	rootID, libraryPath, err := plan()
	if err != nil {
		return nil, err
	}
	var journaled *ent.DownloadTarget
	err = db.Transact(ctx, func(tx *store.Tx) error {
		if err := checkFence(ctx, tx); err != nil {
			return err
		}
		journaled, err = JournalDownloadTarget(ctx, tx, target.ID, rootID, libraryPath)
		return err
	})
	return journaled, err
}

// DestinationClaims are the destinations a Download's placements took, per
// root. Two placements of one import never share a path (IMP-040), and a
// later one would otherwise replay against the earlier one's file.
type DestinationClaims map[string][]string

func (claims DestinationClaims) Take(rootID, libraryPath string) bool {
	key := placement.LibraryPathKey(libraryPath)
	for _, other := range claims[rootID] {
		if other == key || strings.HasPrefix(other, key+"/") || strings.HasPrefix(key, other+"/") {
			return false
		}
	}
	claims[rootID] = append(claims[rootID], key)
	return true
}

// placeExtraTarget places one journaled extra target. Refusals return a
// code; other errors fail the attempt so the job retries.
func PlaceExtraTarget(ctx context.Context, catalog *ent.Client, place func(context.Context, *ent.RootFolder, placement.Effect) (placement.Transfer, error), beforeCopy func(*os.Root) error, row *ent.Download, target *ent.DownloadTarget, claims DestinationClaims) (TargetPlacement, error) {
	p := TargetPlacement{Target: target}
	if !claims.Take(*target.RootFolderID, *target.LibraryPath) {
		p.Code = importpipeline.DestinationOccupied
		return p, nil
	}
	root, err := catalog.RootFolder.Get(ctx, *target.RootFolderID)
	if ent.IsNotFound(err) {
		p.Code = importpipeline.RootFolderMissing
		return p, nil
	}
	if err != nil {
		return p, err
	}
	p.Root = root
	p.Transfer, err = place(ctx, root, placement.Effect{
		ID: TargetEffectID(row.ID, target.ID), Source: filepath.FromSlash(row.SourcePath), Destination: filepath.FromSlash(*target.LibraryPath),
		Fingerprint: placement.Fingerprint{Size: row.SizeBytes, SHA256: row.Sha256},
		BeforeCopy:  beforeCopy,
		Mode:        placement.ModeRetain,
	})
	switch {
	case errors.Is(err, downloads.ErrMinimumFreeSpace):
		p.Code = importpipeline.MinimumFreeSpace
	case errors.Is(err, placement.ErrRootMarkerMissing), errors.Is(err, placement.ErrRootMarkerMismatch):
		p.Code = importpipeline.RootFolderMissing
	case errors.Is(err, placement.ErrConflict):
		p.Code = importpipeline.DestinationOccupied
	case err != nil:
		return p, err
	}
	return p, nil
}

// SlotCovered reports whether an extra target's slot already has its file.
func SlotCovered(ctx context.Context, catalog *ent.Client, itemSlotID int64) (bool, error) {
	return catalog.ItemSlot.Query().Where(itemslot.IDEQ(itemSlotID), itemslot.CoverageEQ(itemslot.CoverageComplete)).Exist(ctx)
}

func SettleRefusedTargets(ctx context.Context, tx *store.Tx, downloadID string, refused map[int64]importpipeline.Code) error {
	if len(refused) == 0 {
		return nil
	}
	reasons, err := LoadReasonPolicy(ctx, tx.Catalog)
	if err != nil {
		return err
	}
	settled := make([]TargetSettlement, 0, len(refused))
	for id, code := range refused {
		s := TargetSettlement{TargetID: id, Outcome: downloadtarget.OutcomeRejected, Reason: string(code)}
		if reasons.Action(code) == importpipeline.ActionNotWanted || importpipeline.Reject(code, nil).Benign {
			s.Outcome, s.Reason = downloadtarget.OutcomeNotWanted, ""
		}
		settled = append(settled, s)
	}
	return SettleDownloadTargets(ctx, tx, downloadID, settled)
}

// planMovieSlot plans an extra movie target: its TitleSlot's root, that
// root's naming scheme, and the movie's name (IMP-037).
