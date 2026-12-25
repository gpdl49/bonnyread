package store

import (
	"context"
	"errors"

	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/store/ent/catalogfilelink"
	"github.com/gpdl49/bonnyread/internal/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/store/ent/movie"
	"github.com/gpdl49/bonnyread/internal/store/ent/predicate"
)

// ErrMovieHasNoSlot reports a movie that has no TitleSlot to hold files: no
// movie root folder or no movie quality profile exists.
var ErrMovieHasNoSlot = errors.New("the movie has no library slot: configure a movie root folder and quality profile")

// MovieFile is a catalog file linked to a movie's ItemSlot.
type MovieFile struct {
	*ent.CatalogFile
	MovieID    int
	ItemID     int64
	ItemSlotID int64
}

// IsMovieFile matches catalog files linked to a movie item.
func IsMovieFile() predicate.CatalogFile {
	return catalogfile.HasLinksWith(catalogfilelink.HasItemSlotWith(itemslot.HasItemWith(item.KindEQ(item.KindMovie))))
}

// MovieFiles returns the movie catalog files matching preds, ordered by
// path, with the legacy movie id each belongs to.
func MovieFiles(ctx context.Context, client *ent.Client, preds ...predicate.CatalogFile) ([]MovieFile, error) {
	rows, err := client.CatalogFile.Query().Where(append(preds, IsMovieFile())...).
		WithLinks(func(q *ent.CatalogFileLinkQuery) { q.WithItemSlot() }).
		Order(ent.Asc(catalogfile.FieldPath), ent.Asc(catalogfile.FieldID)).All(ctx)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	var items []int64
	for _, row := range rows {
		for _, link := range row.Edges.Links {
			items = append(items, link.Edges.ItemSlot.ItemID)
		}
	}
	movies, err := client.Movie.Query().Where(movie.ItemIDIn(items...)).All(ctx)
	if err != nil {
		return nil, err
	}
	byItem := make(map[int64]int, len(movies))
	for _, m := range movies {
		byItem[*m.ItemID] = m.ID
	}
	out := make([]MovieFile, 0, len(rows))
	for _, row := range rows {
		for _, link := range row.Edges.Links {
			if id, ok := byItem[link.Edges.ItemSlot.ItemID]; ok {
				out = append(out, MovieFile{CatalogFile: row, MovieID: id, ItemID: link.Edges.ItemSlot.ItemID, ItemSlotID: link.ItemSlotID})
				break
			}
		}
	}
	return out, nil
}

// MovieFilesOf returns the catalog files of one legacy movie.
func MovieFilesOf(ctx context.Context, client *ent.Client, movieID int, preds ...predicate.CatalogFile) ([]MovieFile, error) {
	m, err := client.Movie.Get(ctx, movieID)
	if err != nil || m.ItemID == nil {
		return nil, err
	}
	return MovieFiles(ctx, client, append(preds, catalogfile.HasLinksWith(catalogfilelink.HasItemSlotWith(itemslot.ItemIDEQ(*m.ItemID))))...)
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
func AddMovieFile(ctx context.Context, tx *Tx, movieID int, input MovieFileInput) (*ent.CatalogFile, error) {
	projection, err := projectMovie(ctx, tx, movieID, false, &movieFileAt{input.RootID, input.Path})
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
