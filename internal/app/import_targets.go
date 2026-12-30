package app

import (
	"context"
	"errors"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	importpipeline "github.com/gpdl49/bonnyread/internal/domain/importing/pipeline"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	libraryadoption "github.com/gpdl49/bonnyread/internal/domain/library/adoption"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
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

// targetPlacement is what became of one extra target before Record.
type targetPlacement struct {
	target   *ent.DownloadTarget
	root     *ent.RootFolder
	transfer placement.Transfer
	// code is set when the target was refused before Record.
	code importpipeline.Code
}

// targetEffectID is the journal effect id of an extra target's placement.
// It stays within placement's 64-character id alphabet.
func targetEffectID(downloadID string, targetID int64) string {
	return downloadID + "-t" + strconv.FormatInt(targetID, 10)
}

// planExtraTarget journals an extra target's destination in its own fenced
// Tx, unless it already has one.
func (work attempt) planExtraTarget(ctx context.Context, target *ent.DownloadTarget, plan func() (rootID, libraryPath string, err error)) (*ent.DownloadTarget, error) {
	if target.LibraryPath != nil {
		return target, nil
	}
	rootID, libraryPath, err := plan()
	if err != nil {
		return nil, err
	}
	var journaled *ent.DownloadTarget
	err = work.app.store.Transact(ctx, func(tx *store.Tx) error {
		if err := work.app.store.CheckFence(ctx, tx, work.fence, work.job.JobRow); err != nil {
			return err
		}
		journaled, err = tx.JournalDownloadTarget(ctx, target.ID, rootID, libraryPath)
		return err
	})
	return journaled, err
}

// destinationClaims are the destinations a Download's placements took, per
// root. Two placements of one import never share a path (IMP-040), and a
// later one would otherwise replay against the earlier one's file.
type destinationClaims map[string][]string

func (claims destinationClaims) take(rootID, libraryPath string) bool {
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
func (work attempt) placeExtraTarget(ctx context.Context, row *ent.Download, target *ent.DownloadTarget, adoption *libraryadoption.Library, reserve int64, claims destinationClaims) (targetPlacement, error) {
	p := targetPlacement{target: target}
	if !claims.take(*target.RootFolderID, *target.LibraryPath) {
		p.code = importpipeline.DestinationOccupied
		return p, nil
	}
	root, err := work.app.store.Catalog.RootFolder.Get(ctx, *target.RootFolderID)
	if ent.IsNotFound(err) {
		p.code = importpipeline.RootFolderMissing
		return p, nil
	}
	if err != nil {
		return p, err
	}
	p.root = root
	p.transfer, err = work.placeImport(ctx, root, adoption, placement.Effect{
		ID: targetEffectID(row.ID, target.ID), Source: filepath.FromSlash(row.SourcePath), Destination: filepath.FromSlash(*target.LibraryPath),
		Fingerprint: placement.Fingerprint{Size: row.SizeBytes, SHA256: row.Sha256},
		BeforeCopy:  downloads.ImportSpaceCheck(availableDirectoryBytes, row.SizeBytes, reserve),
		Mode:        placement.ModeRetain,
	})
	switch {
	case errors.Is(err, downloads.ErrMinimumFreeSpace):
		p.code = importpipeline.MinimumFreeSpace
	case errors.Is(err, placement.ErrRootMarkerMissing), errors.Is(err, placement.ErrRootMarkerMismatch):
		p.code = importpipeline.RootFolderMissing
	case errors.Is(err, placement.ErrConflict):
		p.code = importpipeline.DestinationOccupied
	case err != nil:
		return p, err
	}
	return p, nil
}

// slotCovered reports whether an extra target's slot already has its file.
func slotCovered(ctx context.Context, catalog *ent.Client, itemSlotID int64) (bool, error) {
	return catalog.ItemSlot.Query().Where(itemslot.IDEQ(itemSlotID), itemslot.CoverageEQ(itemslot.CoverageComplete)).Exist(ctx)
}

// placeTVTargets plans and places every pending extra target of a TV
// Download whose first file is placed.
func (work attempt) placeTVTargets(ctx context.Context, row *ent.Download, adoption *libraryadoption.Library, reserve int64) ([]targetPlacement, error) {
	claims := destinationClaims{}
	claims.take(*row.RootFolderID, row.LibraryPath)
	catalog := work.app.store.Catalog
	targets, err := store.ExtraImportTargets(ctx, catalog, row.ID)
	if err != nil {
		return nil, err
	}
	out := make([]targetPlacement, 0, len(targets))
	payload := placement.Effect{ID: row.ID, Source: filepath.FromSlash(row.SourcePath),
		Fingerprint: placement.Fingerprint{Size: row.SizeBytes, SHA256: row.Sha256}}
	for _, target := range targets {
		if covered, err := slotCovered(ctx, catalog, target.ItemSlotID); err != nil {
			return nil, err
		} else if covered {
			out = append(out, targetPlacement{target: target, code: importpipeline.AlreadyImported})
			continue
		}
		journaled, err := work.planExtraTarget(ctx, target, func() (string, string, error) {
			journal, err := planTVSlot(ctx, catalog, row, target.ItemSlotID, payload)
			return journal.RootFolderID, journal.LibraryPath, err
		})
		if detail := tvPlanRefusal(err); detail != "" {
			code, _ := importpipeline.DetailCode(detail)
			out = append(out, targetPlacement{target: target, code: code})
			continue
		}
		if err != nil {
			return nil, err
		}
		p, err := work.placeExtraTarget(ctx, row, journaled, adoption, reserve, claims)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

// recordTVTargets is the Record step of the extra targets, in the first
// target's Record Tx.
func (work attempt) recordTVTargets(ctx context.Context, tx *store.Tx, row, updated *ent.Download, placed []targetPlacement) error {
	refused := map[int64]importpipeline.Code{}
	for _, p := range placed {
		if p.code != "" {
			refused[p.target.ID] = p.code
			continue
		}
		file, err := tx.RecordTVTargetImport(ctx, row, p.target, fileTransfer(p.transfer))
		if detail := tvImportRefusal(err); detail != "" {
			code, _ := importpipeline.DetailCode(detail)
			refused[p.target.ID] = code
			continue
		}
		if err != nil {
			return err
		}
		slot, err := tx.Catalog.ItemSlot.Get(ctx, p.target.ItemSlotID)
		if err != nil {
			return err
		}
		if err := notifyTVDownload(ctx, tx, contract.FileImported, updated, slot, work.job.Args.Requester, file); err != nil {
			return err
		}
	}
	return settleRefusedTargets(ctx, tx, row.ID, refused)
}

// settleRefusedTargets records each refused extra target as not_wanted or
// rejected(code), per the reason policy's action for its code (DLD-086
// step 3). Settling frees the slot, so a later grab can fill it.
func settleRefusedTargets(ctx context.Context, tx *store.Tx, downloadID string, refused map[int64]importpipeline.Code) error {
	if len(refused) == 0 {
		return nil
	}
	reasons, err := loadImportReasonPolicy(ctx, tx.Catalog)
	if err != nil {
		return err
	}
	settled := make([]store.TargetSettlement, 0, len(refused))
	for id, code := range refused {
		s := store.TargetSettlement{TargetID: id, Outcome: downloadtarget.OutcomeRejected, Reason: string(code)}
		if reasons.Action(code) == importpipeline.ActionNotWanted || importpipeline.Reject(code, nil).Benign {
			s.Outcome, s.Reason = downloadtarget.OutcomeNotWanted, ""
		}
		settled = append(settled, s)
	}
	return tx.SettleDownloadTargets(ctx, downloadID, settled)
}

// planMovieSlot plans an extra movie target: its TitleSlot's root, that
// root's naming scheme, and the movie's name (IMP-037).
func planMovieSlot(ctx context.Context, engine releaseparser.Engine, catalog *ent.Client, movie *store.Movie, releaseTitle, source string, itemSlotID int64) (string, string, error) {
	slot, err := catalog.ItemSlot.Query().Where(itemslot.IDEQ(itemSlotID)).
		WithTitleSlot(func(query *ent.TitleSlotQuery) { query.WithRootFolder() }).Only(ctx)
	if err != nil {
		return "", "", err
	}
	root := slot.Edges.TitleSlot.Edges.RootFolder
	if root == nil || root.MediaKind != rootfolder.MediaKindMovie || root.ReadOnly {
		return "", "", errMovieTargetRoot
	}
	scheme, err := movieRootScheme(ctx, catalog, root)
	if err != nil {
		return "", "", err
	}
	destination, _ := renderMovieScheme(scheme, namingMovie(engine, movie, releaseTitle), filepath.Base(source))
	if destination == "" {
		return "", "", errUnsafeImportName
	}
	return root.ID, destination, nil
}

var errMovieTargetRoot = errors.New("the movie slot has no writable movie root")

// placeMovieTargets plans and places every pending extra target of a movie
// Download whose first file is placed.
func (work attempt) placeMovieTargets(ctx context.Context, row *ent.Download, movie *store.Movie, rootID string, reserve int64) ([]targetPlacement, error) {
	claims := destinationClaims{}
	claims.take(rootID, filepath.ToSlash(row.LibraryPath))
	catalog := work.app.store.Catalog
	targets, err := store.ExtraImportTargets(ctx, catalog, row.ID)
	if errors.Is(err, downloadrow.ErrDownloadTargetsMissing) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out := make([]targetPlacement, 0, len(targets))
	for _, target := range targets {
		if covered, err := slotCovered(ctx, catalog, target.ItemSlotID); err != nil {
			return nil, err
		} else if covered {
			out = append(out, targetPlacement{target: target, code: importpipeline.AlreadyImported})
			continue
		}
		journaled, err := work.planExtraTarget(ctx, target, func() (string, string, error) {
			return planMovieSlot(ctx, work.app.releaseParser, catalog, movie, row.ReleaseTitle, row.SourcePath, target.ItemSlotID)
		})
		switch {
		case errors.Is(err, errMovieTargetRoot):
			out = append(out, targetPlacement{target: target, code: importpipeline.RootFolderMissing})
			continue
		case errors.Is(err, errUnsafeImportName):
			out = append(out, targetPlacement{target: target, code: importpipeline.DestinationInvalid})
			continue
		case err != nil:
			return nil, err
		}
		p, err := work.placeExtraTarget(ctx, row, journaled, work.app.rootMu.Adoption(), reserve, claims)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

// recordMovieTargets is the Record step of the extra movie targets, in the
// first target's Record Tx.
func recordMovieTargets(ctx context.Context, tx *store.Tx, row *ent.Download, movieID int64, placed []targetPlacement) error {
	refused := map[int64]importpipeline.Code{}
	for _, p := range placed {
		if p.code != "" {
			refused[p.target.ID] = p.code
			continue
		}
		fileID, err := writeImportedFile(ctx, tx, p.root.ID, movieID, *p.target.LibraryPath, row.SizeBytes, fileTransfer(p.transfer))
		if err != nil {
			return err
		}
		if err := downloadrow.ImportDownloadTarget(ctx, tx.Catalog, row.ID, p.target.ItemSlotID, fileID); err != nil {
			return err
		}
	}
	return settleRefusedTargets(ctx, tx, row.ID, refused)
}
