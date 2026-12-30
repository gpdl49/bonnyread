package movie

import (
	"context"
	"path"

	importing "github.com/gpdl49/bonnyread/internal/domain/importing"

	"github.com/gpdl49/bonnyread/internal/domain/importing/metadatawriter"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
)

// movieFolder is the file's folder, unless it is the root itself or also holds
// another title's file.
func movieFolder(ctx context.Context, catalog *ent.Client, file *ent.CatalogFile) (string, error) {
	folder := path.Dir(file.Path)
	if folder == "." {
		return "", nil
	}
	shared, err := catalog.CatalogFile.Query().Where(catalogfile.RootFolderIDEQ(file.RootFolderID),
		catalogfile.PathHasPrefix(folder+"/"),
		catalogfile.Or(catalogfile.TitleSlotIDIsNil(), catalogfile.TitleSlotIDNEQ(*file.TitleSlotID))).Exist(ctx)
	if err != nil || shared {
		return "", err
	}
	return folder, nil
}

func SidecarSubject(ctx context.Context, catalog *ent.Client, file *ent.CatalogFile, node *ent.Item, readItem func(context.Context, *ent.Client, metadatawriter.ItemType, *ent.Item) (metadatawriter.Item, error)) (importing.SidecarSubject, bool, error) {
	var none importing.SidecarSubject
	movie, err := readItem(ctx, catalog, metadatawriter.ItemMovie, node)
	if err != nil {
		return none, false, err
	}
	if movie.Folder, err = movieFolder(ctx, catalog, file); err != nil {
		return none, false, err
	}
	return importing.SidecarSubject{Kind: metadatawriter.KindMovie, Item: movie, Files: []metadatawriter.Item{movie}}, true, nil

}

func (work *DownloadAttempt) WriteMetadata(ctx context.Context, write func(context.Context, int64, []metadatawriter.MetadataWriter) error) error {
	files := func(ctx context.Context) ([]int64, error) {
		return importing.ImportedFiles(ctx, work.db.Catalog, work.Job.Args.Target, work.Job.Args.RootID, nil)
	}
	return importing.WriteMetadata(ctx, work.db, work.roots.RLocker(), files, write, work.complete)
}
