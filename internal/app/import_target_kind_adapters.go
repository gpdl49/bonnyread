package app

import (
	"context"
	"errors"
	"path/filepath"

	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	namingsvc "github.com/gpdl49/bonnyread/internal/domain/naming/service"

	importing "github.com/gpdl49/bonnyread/internal/domain/importing"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	importpipeline "github.com/gpdl49/bonnyread/internal/domain/importing/pipeline"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	libraryadoption "github.com/gpdl49/bonnyread/internal/domain/library/adoption"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
)

// placeTVTargets plans and places every pending extra target of a TV
// Download whose first file is placed.
func (work attempt) placeTVTargets(ctx context.Context, row *ent.Download, adoption *libraryadoption.Library, reserve int64) ([]importing.TargetPlacement, error) {
	claims := importing.DestinationClaims{}
	claims.Take(*row.RootFolderID, row.LibraryPath)
	catalog := work.app.store.Catalog
	targets, err := importing.ExtraImportTargets(ctx, catalog, row.ID)
	if err != nil {
		return nil, err
	}
	out := make([]importing.TargetPlacement, 0, len(targets))
	payload := placement.Effect{ID: row.ID, Source: filepath.FromSlash(row.SourcePath),
		Fingerprint: placement.Fingerprint{Size: row.SizeBytes, SHA256: row.Sha256}}
	for _, target := range targets {
		if covered, err := importing.SlotCovered(ctx, catalog, target.ItemSlotID); err != nil {
			return nil, err
		} else if covered {
			out = append(out, importing.TargetPlacement{Target: target, Code: importpipeline.AlreadyImported})
			continue
		}
		journaled, err := work.planExtraTarget(ctx, target, func() (string, string, error) {
			journal, err := planTVSlot(ctx, catalog, row, target.ItemSlotID, payload)
			return journal.RootFolderID, journal.LibraryPath, err
		})
		if detail := tvPlanRefusal(err); detail != "" {
			code, _ := importpipeline.DetailCode(detail)
			out = append(out, importing.TargetPlacement{Target: target, Code: code})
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
func (work attempt) recordTVTargets(ctx context.Context, tx *store.Tx, row, updated *ent.Download, placed []importing.TargetPlacement) error {
	refused := map[int64]importpipeline.Code{}
	for _, p := range placed {
		if p.Code != "" {
			refused[p.Target.ID] = p.Code
			continue
		}
		file, err := tx.RecordTVTargetImport(ctx, row, p.Target, importing.FileTransfer(p.Transfer))
		if detail := tvImportRefusal(err); detail != "" {
			code, _ := importpipeline.DetailCode(detail)
			refused[p.Target.ID] = code
			continue
		}
		if err != nil {
			return err
		}
		slot, err := tx.Catalog.ItemSlot.Get(ctx, p.Target.ItemSlotID)
		if err != nil {
			return err
		}
		if err := notifyTVDownload(ctx, tx, contract.FileImported, updated, slot, work.job.Args.Requester, file); err != nil {
			return err
		}
	}
	return importing.SettleRefusedTargets(ctx, tx, row.ID, refused)
}

// importing.SettleRefusedTargets records each refused extra target as not_wanted or
// rejected(code), per the reason policy's action for its code (DLD-086
// step 3). Settling frees the slot, so a later grab can fill it.
func planMovieSlot(ctx context.Context, engine releaseparser.Engine, catalog *ent.Client, movie *catalogrow.Movie, releaseTitle, source string, itemSlotID int64) (string, string, error) {
	slot, err := catalog.ItemSlot.Query().Where(itemslot.IDEQ(itemSlotID)).
		WithTitleSlot(func(query *ent.TitleSlotQuery) { query.WithRootFolder() }).Only(ctx)
	if err != nil {
		return "", "", err
	}
	root := slot.Edges.TitleSlot.Edges.RootFolder
	if root == nil || root.MediaKind != rootfolder.MediaKindMovie || root.ReadOnly {
		return "", "", errMovieTargetRoot
	}
	scheme, err := namingsvc.MovieRootScheme(ctx, catalog, root)
	if err != nil {
		return "", "", err
	}
	destination, _ := namingsvc.RenderMovieScheme(scheme, namingMovie(engine, movie, releaseTitle), filepath.Base(source))
	if destination == "" {
		return "", "", errUnsafeImportName
	}
	return root.ID, destination, nil
}

var errMovieTargetRoot = errors.New("the movie slot has no writable movie root")

// placeMovieTargets plans and places every pending extra target of a movie
// Download whose first file is placed.
func (work attempt) placeMovieTargets(ctx context.Context, row *ent.Download, movie *catalogrow.Movie, rootID string, reserve int64) ([]importing.TargetPlacement, error) {
	claims := importing.DestinationClaims{}
	claims.Take(rootID, filepath.ToSlash(row.LibraryPath))
	catalog := work.app.store.Catalog
	targets, err := importing.ExtraImportTargets(ctx, catalog, row.ID)
	if errors.Is(err, downloadrow.ErrDownloadTargetsMissing) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out := make([]importing.TargetPlacement, 0, len(targets))
	for _, target := range targets {
		if covered, err := importing.SlotCovered(ctx, catalog, target.ItemSlotID); err != nil {
			return nil, err
		} else if covered {
			out = append(out, importing.TargetPlacement{Target: target, Code: importpipeline.AlreadyImported})
			continue
		}
		journaled, err := work.planExtraTarget(ctx, target, func() (string, string, error) {
			return planMovieSlot(ctx, work.app.releaseParser, catalog, movie, row.ReleaseTitle, row.SourcePath, target.ItemSlotID)
		})
		switch {
		case errors.Is(err, errMovieTargetRoot):
			out = append(out, importing.TargetPlacement{Target: target, Code: importpipeline.RootFolderMissing})
			continue
		case errors.Is(err, errUnsafeImportName):
			out = append(out, importing.TargetPlacement{Target: target, Code: importpipeline.DestinationInvalid})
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
func recordMovieTargets(ctx context.Context, tx *store.Tx, row *ent.Download, movieID int64, placed []importing.TargetPlacement) error {
	refused := map[int64]importpipeline.Code{}
	for _, p := range placed {
		if p.Code != "" {
			refused[p.Target.ID] = p.Code
			continue
		}
		fileID, err := writeImportedFile(ctx, tx, p.Root.ID, movieID, *p.Target.LibraryPath, row.SizeBytes, importing.FileTransfer(p.Transfer))
		if err != nil {
			return err
		}
		if err := downloadrow.ImportDownloadTarget(ctx, tx.Catalog, row.ID, p.Target.ItemSlotID, fileID); err != nil {
			return err
		}
	}
	return importing.SettleRefusedTargets(ctx, tx, row.ID, refused)
}

// R8b and R8c bind their kind-specific destination plans here.
func (work attempt) planExtraTarget(ctx context.Context, target *ent.DownloadTarget, plan func() (string, string, error)) (*ent.DownloadTarget, error) {
	return importing.PlanExtraTarget(ctx, work.app.store, func(ctx context.Context, tx *store.Tx) error {
		return work.app.store.CheckFence(ctx, tx, work.fence, work.job.JobRow)
	}, target, plan)
}

func (work attempt) placeExtraTarget(ctx context.Context, row *ent.Download, target *ent.DownloadTarget, adoption *libraryadoption.Library, reserve int64, claims importing.DestinationClaims) (importing.TargetPlacement, error) {
	return importing.PlaceExtraTarget(ctx, work.app.store.Catalog,
		func(ctx context.Context, root *ent.RootFolder, effect placement.Effect) (placement.Transfer, error) {
			return work.placeImport(ctx, root, adoption, effect)
		}, downloads.ImportSpaceCheck(availableDirectoryBytes, row.SizeBytes, reserve), row, target, claims)
}
