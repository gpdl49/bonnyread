package movie

import (
	"context"
	"errors"
	"path/filepath"

	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	namingsvc "github.com/gpdl49/bonnyread/internal/domain/naming/service"

	importing "github.com/gpdl49/bonnyread/internal/domain/importing"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	importpipeline "github.com/gpdl49/bonnyread/internal/domain/importing/pipeline"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
)

// placeTVTargets plans and places every pending extra target of a TV
// Download whose first file is placed.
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
	destination, _ := namingsvc.RenderMovieScheme(scheme, NamingMovie(engine, movie, releaseTitle), filepath.Base(source))
	if destination == "" {
		return "", "", errUnsafeImportName
	}
	return root.ID, destination, nil
}

var errMovieTargetRoot = errors.New("the movie slot has no writable movie root")

// placeMovieTargets plans and places every pending extra target of a movie
// Download whose first file is placed.
func (work *DownloadAttempt) placeMovieTargets(ctx context.Context, row *ent.Download, movie *catalogrow.Movie, rootID string, reserve int64) ([]importing.TargetPlacement, error) {
	claims := importing.DestinationClaims{}
	claims.Take(rootID, filepath.ToSlash(row.LibraryPath))
	catalog := work.db.Catalog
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
			return planMovieSlot(ctx, work.engine, catalog, movie, row.ReleaseTitle, row.SourcePath, target.ItemSlotID)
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
		p, err := work.placeExtraTarget(ctx, row, journaled, work.roots.Adoption(), reserve, claims)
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
