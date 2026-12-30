package tv

import (
	"context"
	"path/filepath"

	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

type PackEvidence struct{}

func (PackEvidence) VerifyImportedPack(ctx context.Context, catalog *ent.Client, row *ent.Download) error {
	// Season packs journal each placement separately. Check their files
	// again at cleanup, since a file can disappear after import commits.
	pack, err := row.QueryTvPack().Only(ctx)
	if ent.IsNotFound(err) {
		return placement.ErrConflict
	}
	if err != nil {
		return err
	}
	journal, err := ReadPackJournal(ctx, catalog, row.ID)
	if err != nil {
		return err
	}
	if len(journal) == 0 {
		return placement.ErrConflict
	}
	root, err := catalog.RootFolder.Get(ctx, pack.RootFolderID)
	if ent.IsNotFound(err) {
		return placement.ErrConflict
	}
	if err != nil {
		return err
	}
	library, err := placement.OpenLibrary(root.Path)
	if err != nil {
		return err
	}
	defer library.Close()
	if err := placement.VerifyMarker(library, root.Marker); err != nil {
		return err
	}
	for _, op := range journal {
		if !op.Cleaned || op.FileID == nil || op.RootMarker != root.Marker {
			return placement.ErrConflict
		}
		if err := placement.VerifyPublishedFile(library, filepath.FromSlash(op.LibraryPath), op.SizeBytes); err != nil {
			return err
		}
	}
	return nil
}
