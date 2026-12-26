package store

import (
	"context"
	"errors"

	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/store/ent/catalogfilelink"
	"github.com/gpdl49/bonnyread/internal/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/store/ent/predicate"
)

// ErrMovieHasNoSlot reports a movie that has no TitleSlot to hold files: no
// movie root folder or no movie quality profile exists.
var ErrMovieHasNoSlot = errors.New("the movie has no library slot: configure a movie root folder and quality profile")

// MovieFile is a catalog file linked to a movie's ItemSlot.
type MovieFile struct {
	*ent.CatalogFile
	ItemID     int64
	ItemSlotID int64
}

// IsMovieFile matches catalog files linked to a movie item.
func IsMovieFile() predicate.CatalogFile {
	return catalogfile.HasLinksWith(catalogfilelink.HasItemSlotWith(itemslot.HasItemWith(item.KindEQ(item.KindMovie))))
}

// MovieFiles returns the movie catalog files matching preds, ordered by
// path, with the movie item each belongs to.
func MovieFiles(ctx context.Context, client *ent.Client, preds ...predicate.CatalogFile) ([]MovieFile, error) {
	rows, err := client.CatalogFile.Query().Where(append(preds, IsMovieFile())...).
		WithLinks(func(q *ent.CatalogFileLinkQuery) { q.WithItemSlot() }).
		Order(ent.Asc(catalogfile.FieldPath), ent.Asc(catalogfile.FieldID)).All(ctx)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	out := make([]MovieFile, 0, len(rows))
	for _, row := range rows {
		for _, link := range row.Edges.Links {
			if link.Edges.ItemSlot != nil {
				out = append(out, MovieFile{CatalogFile: row, ItemID: link.Edges.ItemSlot.ItemID, ItemSlotID: link.ItemSlotID})
				break
			}
		}
	}
	return out, nil
}

// MovieFilesOf returns the catalog files of one movie item.
func MovieFilesOf(ctx context.Context, client *ent.Client, itemID int64, preds ...predicate.CatalogFile) ([]MovieFile, error) {
	return MovieFiles(ctx, client, append(preds, catalogfile.HasLinksWith(catalogfilelink.HasItemSlotWith(itemslot.ItemIDEQ(itemID))))...)
}

// MovieFile returns one movie catalog file by id.
func MovieFileByID(ctx context.Context, client *ent.Client, id int64) (MovieFile, error) {
	files, err := MovieFiles(ctx, client, catalogfile.IDEQ(id))
	if err != nil {
		return MovieFile{}, err
	}
	if len(files) == 0 {
		return MovieFile{}, &ent.NotFoundError{}
	}
	return files[0], nil
}

// MovieFileInput describes a file added to a movie's slot.
type MovieFileInput struct {
	RootID      string
	Path        string
	SizeBytes   int64
	MtimeNs     int64
	FileKey     string
	Source      catalogfile.Source
	CandidateID string
	Transfer    catalogfile.Transfer
}

// AddMovieFile records a file of the movie in its TitleSlot and links it to
// the movie's ItemSlot. Callers publish the change with MovieFilesChanged.
func AddMovieFile(ctx context.Context, tx *Tx, itemID int64, input MovieFileInput) (*ent.CatalogFile, error) {
	anchor, err := movieAnchor(ctx, tx.Catalog, itemID)
	if ent.IsNotFound(err) {
		return nil, ErrMovieHasNoSlot
	}
	if err != nil {
		return nil, err
	}
	projection, err := projectMovie(ctx, tx, anchor, false, &movieFileAt{input.RootID, input.Path})
	if err != nil {
		return nil, err
	}
	if projection.ItemSlotID == 0 {
		return nil, ErrMovieHasNoSlot
	}
	create := tx.Catalog.CatalogFile.Create().SetRootFolderID(input.RootID).SetPath(input.Path).
		SetTitleSlotID(projection.TitleSlotID).SetSizeBytes(input.SizeBytes).SetMtimeNs(input.MtimeNs).SetSource(input.Source)
	if input.FileKey != "" {
		create.SetFileKey(input.FileKey)
	}
	if input.CandidateID != "" {
		create.SetCandidateID(input.CandidateID)
	}
	if input.Transfer != "" {
		create.SetTransfer(input.Transfer)
	}
	file, err := create.Save(ctx)
	if err != nil {
		return nil, err
	}
	return file, tx.Catalog.CatalogFileLink.Create().SetFileID(file.ID).SetItemSlotID(projection.ItemSlotID).Exec(ctx)
}
