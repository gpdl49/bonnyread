package importing

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"

	"github.com/gpdl49/bonnyread/internal/domain/importing/recycle"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogextrafile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfileextra"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfilelink"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/subtitle"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// ErrSharedRetirement means another slot still uses a file in the retire set.
var ErrSharedRetirement = errors.New("a file in the retire set covers another slot")

func hasOtherFileLinks(ctx context.Context, c *ent.Client, slotID int64, files []model.RetiredFile) (bool, error) {
	ids := make([]int64, 0, len(files))
	for _, file := range files {
		if file.FileID != 0 {
			ids = append(ids, file.FileID)
		}
	}
	return c.CatalogFileLink.Query().Where(catalogfilelink.FileIDIn(ids...), catalogfilelink.ItemSlotIDNEQ(slotID)).Exist(ctx)
}

// retirementExtras adds paths owned exclusively by the files being
// replaced. A sidecar can be referenced by more than one file in a root.
func retirementExtras(ctx context.Context, c *ent.Client, files []model.RetiredFile) ([]model.RetiredFile, error) {
	ids := make([]int64, 0, len(files))
	for _, file := range files {
		ids = append(ids, file.FileID)
	}
	type location struct{ root, path string }
	seen := make(map[location]bool)
	rootsOf := make(map[int64]string)
	for _, file := range files {
		seen[location{file.RootID, file.RelPath}] = true
		rootsOf[file.FileID] = file.RootID
	}
	extras, err := c.CatalogFileExtra.Query().Where(catalogfileextra.FileIDIn(ids...)).Order(catalogfileextra.ByID()).All(ctx)
	if err != nil {
		return nil, err
	}
	paths := make([]location, 0, len(extras))
	for _, extra := range extras {
		paths = append(paths, location{rootsOf[extra.FileID], extra.Path})
	}
	sidecars, err := c.CatalogExtraFile.Query().Where(catalogextrafile.HasSubtitleWith(subtitle.MediaFileIDIn(ids...))).
		WithSubtitle().Order(catalogextrafile.ByID()).All(ctx)
	if err != nil {
		return nil, err
	}
	for _, extra := range sidecars {
		paths = append(paths, location{rootsOf[extra.Edges.Subtitle.MediaFileID], extra.Path})
	}
	for _, extra := range paths {
		rootID, rel := extra.root, filepath.ToSlash(extra.path)
		key := location{rootID, rel}
		if seen[key] {
			continue
		}
		seen[key] = true
		shared, err := c.CatalogFileExtra.Query().Where(catalogfileextra.PathEQ(extra.path), catalogfileextra.FileIDNotIn(ids...),
			catalogfileextra.HasFileWith(catalogfile.RootFolderIDEQ(rootID))).Exist(ctx)
		if err != nil {
			return nil, err
		}
		if shared {
			continue
		}
		shared, err = c.CatalogExtraFile.Query().Where(catalogextrafile.PathEQ(extra.path),
			catalogextrafile.HasSubtitleWith(subtitle.MediaFileIDNotIn(ids...), subtitle.HasMediaFileWith(catalogfile.RootFolderIDEQ(rootID)))).Exist(ctx)
		if err != nil {
			return nil, err
		}
		if shared {
			continue
		}
		root, err := c.RootFolder.Get(ctx, rootID)
		if err != nil {
			return nil, err
		}
		size, _, err := recycle.Stat(root.Path, filepath.FromSlash(rel))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		// An extra is removed from the catalog by its parent file's deletion.
		files = append(files, model.RetiredFile{RootID: rootID, RelPath: rel, SizeBytes: size})
	}
	return files, nil
}
