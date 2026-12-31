package catalogrow

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfilelink"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/predicate"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
)

// MovieSlotDefinitionID names the SlotDefinition that a first-live movie slot
// string maps to. The built-in "1080p" slot becomes "movie-1080p".
func MovieSlotDefinitionID(slot string) string {
	return "movie-" + strings.ToLower(slot)
}

// LocalMovieMetadataID is the metadata id of an adopted movie that has no
// TMDb or IMDb id: a hash of its title and year.
func LocalMovieMetadataID(title string, year int) string {
	key := sha256.Sum256(fmt.Appendf(nil, "%s\x00%d", strings.ToLower(title), year))
	return fmt.Sprintf("library:local:%x", key)
}

// MovieItemSlot matches the ItemSlots of movie items.
func MovieItemSlot() predicate.ItemSlot {
	return itemslot.And(itemslot.HasItemWith(item.KindEQ(item.KindMovie)),
		itemslot.HasSlotDefinitionWith(slotdefinition.MediaKindEQ(slotdefinition.MediaKindMovie)))
}

// MovieFolderOf is the root-relative TitleSlot folder (DOM-043) of a movie
// file at a root-relative path: its directory, or for a file directly in
// the root, its name without the extension.
func MovieFolderOf(file string) string {
	folder := path.Dir(file)
	if folder == "." {
		folder = strings.TrimSuffix(file, path.Ext(file))
	}
	return folder
}

func MovieItemIDs(ctx context.Context, client *ent.Client, preds ...predicate.ItemSlot) ([]int64, error) {
	slots, err := client.ItemSlot.Query().Where(append(preds, MovieItemSlot())...).
		Order(ent.Asc(itemslot.FieldItemID)).Select(itemslot.FieldItemID).All(ctx)
	if err != nil {
		return nil, err
	}
	ids := make([]int64, 0, len(slots))
	for _, s := range slots {
		ids = append(ids, s.ItemID)
	}
	return ids, nil
}

// MovieCount counts the movies in the library.
func MovieCount(ctx context.Context, client *ent.Client) (int, error) {
	ids, err := MovieItemIDs(ctx, client)
	return len(ids), err
}

// Movie is a movie read from the unified catalog (RDM-005): its title, year
// and runtime come from the Item, its ids from ExternalID, and its slot,
// placement and monitoring from the ItemSlot and TitleSlot. ID is the item
// id, which clients, jobs and the item_id columns use.
type Movie struct {
	ID                  int64
	Title               string
	Year                int
	RuntimeMinutes      *int
	ReleaseAt           *time.Time
	TMDbMetadata        json.RawMessage
	MinimumAvailability *titleslot.MinimumAvailability
	// MetadataID is "<provider>:<value>" of the movie's metadata fixture id,
	// else its TMDb id, else its IMDb id, prefixed "library:" for an adopted
	// movie. An adopted movie without any has LocalMovieMetadataID.
	MetadataID  string
	ExternalIds []string
	// Slot is the slot definition name, such as "1080p".
	Slot string
	// Monitored is the ItemSlot flag for automatic acquisition.
	Monitored  bool
	SearchHold bool
	// SlotPath is the absolute folder of a read-only placement.
	SlotPath string
	// RootID and Folder are the TitleSlot's root and root-relative folder
	// (DOM-043).
	RootID      string
	Folder      string
	ItemSlotID  int64
	TitleSlotID int64
	// TitleID is the library Title of the movie's TitleSlot.
	TitleID int64
}

// MonitoredMovie returns the first monitored movie, or a NotFoundError.
func MonitoredMovie(ctx context.Context, client *ent.Client) (*Movie, error) {
	movies, err := MoviesWhere(ctx, client, itemslot.MonitoredEQ(true))
	if err != nil {
		return nil, err
	}
	if len(movies) == 0 {
		return nil, &ent.NotFoundError{}
	}
	return movies[0], nil
}

// AllMovies returns every movie, ordered by id.
func AllMovies(ctx context.Context, client *ent.Client) ([]*Movie, error) {
	return Movies(ctx, client)
}

// MoviesWhere returns the movies whose ItemSlot matches every predicate.
func MoviesWhere(ctx context.Context, client *ent.Client, preds ...predicate.ItemSlot) ([]*Movie, error) {
	ids, err := MovieItemIDs(ctx, client, preds...)
	if err != nil || len(ids) == 0 {
		return nil, err
	}
	return Movies(ctx, client, item.IDIn(ids...))
}

// Movies returns the movies whose Item matches every predicate, ordered by
// id. A movie is a movie Item with a movie ItemSlot.
func Movies(ctx context.Context, client *ent.Client, preds ...predicate.Item) ([]*Movie, error) {
	items, err := client.Item.Query().Where(append(preds, item.KindEQ(item.KindMovie))...).
		Order(ent.Asc(item.FieldID)).All(ctx)
	if err != nil || len(items) == 0 {
		return nil, err
	}
	itemIDs := make([]int64, 0, len(items))
	for _, it := range items {
		itemIDs = append(itemIDs, it.ID)
	}
	ids, err := client.ExternalID.Query().Where(externalid.ItemIDIn(itemIDs...)).
		Order(ent.Asc(externalid.FieldID)).All(ctx)
	if err != nil {
		return nil, err
	}
	externals := map[int64][]*ent.ExternalID{}
	for _, id := range ids {
		externals[*id.ItemID] = append(externals[*id.ItemID], id)
	}
	slots, err := client.ItemSlot.Query().Where(itemslot.ItemIDIn(itemIDs...), MovieItemSlot()).
		WithSlotDefinition().WithTitleSlot(func(q *ent.TitleSlotQuery) { q.WithRootFolder() }).
		Order(ent.Asc(itemslot.FieldID)).All(ctx)
	if err != nil {
		return nil, err
	}
	slotOf := map[int64]*ent.ItemSlot{}
	for _, s := range slots {
		if _, ok := slotOf[s.ItemID]; !ok {
			slotOf[s.ItemID] = s
		}
	}
	// Older adoptions could live under a writable root. Preserve their
	// library identity using the recorded origin, independently of monitoring.
	var unmonitoredTitles []int64
	for _, s := range slotOf {
		if !s.Monitored {
			unmonitoredTitles = append(unmonitoredTitles, s.Edges.TitleSlot.TitleID)
		}
	}
	type placementKey struct {
		title int64
		slot  string
	}
	adopted := make(map[placementKey]bool)
	if len(unmonitoredTitles) != 0 {
		origins, err := client.Intent.Query().Where(intent.TitleIDIn(unmonitoredTitles...),
			intent.OriginEQ(intent.OriginDiskImport), intent.StatusEQ(intent.StatusApproved)).
			Select(intent.FieldTitleID, intent.FieldSlotDefinitionID).All(ctx)
		if err != nil {
			return nil, err
		}
		for _, origin := range origins {
			adopted[placementKey{*origin.TitleID, origin.SlotDefinitionID}] = true
		}
	}
	out := make([]*Movie, 0, len(items))
	for _, it := range items {
		if slot := slotOf[it.ID]; slot != nil {
			legacyAdoption := adopted[placementKey{slot.Edges.TitleSlot.TitleID, slot.SlotDefinitionID}]
			out = append(out, movieView(it, externals[it.ID], slot, legacyAdoption))
		}
	}
	return out, nil
}

func movieView(it *ent.Item, externals []*ent.ExternalID, slot *ent.ItemSlot, legacyAdoption bool) *Movie {
	m := &Movie{ID: it.ID, Title: it.Title, RuntimeMinutes: it.RuntimeMin, ReleaseAt: it.ReleaseAt, TMDbMetadata: it.TmdbMetadata}
	if it.ReleaseAt != nil {
		m.Year = it.ReleaseAt.Year()
	}
	var tmdb, imdb, fixtureID string
	for _, id := range externals {
		value := id.Provider + ":" + id.Value
		switch id.Provider {
		case "tmdb":
			if tmdb == "" && id.State == externalid.StateActive {
				tmdb = value
			}
		case "imdb":
			if imdb == "" && id.State == externalid.StateActive {
				imdb = value
			}
		case "fixture":
			if fixtureID == "" && id.State == externalid.StateActive {
				fixtureID = value
			}
		default:
			continue
		}
		m.ExternalIds = append(m.ExternalIds, value)
	}
	m.SearchHold = slot.SearchHold
	m.Slot, m.Monitored, m.ItemSlotID, m.TitleSlotID = slot.Edges.SlotDefinition.Name, slot.Monitored, slot.ID, slot.TitleSlotID
	if ts := slot.Edges.TitleSlot; ts != nil {
		m.RootID, m.Folder, m.TitleID = ts.RootFolderID, ts.Path, ts.TitleID
		m.MinimumAvailability = ts.MinimumAvailability
		if ts.Edges.RootFolder != nil && (ts.Edges.RootFolder.ReadOnly || legacyAdoption) {
			m.SlotPath = filepath.Join(ts.Edges.RootFolder.Path, filepath.FromSlash(ts.Path))
		}
	}
	// The metadata id is the metadata fixture service's id, else the TMDb
	// id, else the IMDb id.
	primary := fixtureID
	if primary == "" {
		primary = tmdb
	}
	if primary == "" {
		primary = imdb
	}
	switch {
	case m.SlotPath == "":
		m.MetadataID = primary
	case primary != "":
		m.MetadataID = "library:" + primary
	default:
		m.MetadataID = LocalMovieMetadataID(m.Title, m.Year)
	}
	return m
}

// MonitoredMovies returns the monitored movies, ordered by id.
func MonitoredMovies(ctx context.Context, client *ent.Client) ([]*Movie, error) {
	return MoviesWhere(ctx, client, itemslot.MonitoredEQ(true))
}

// MovieByID returns the movie with the item id, or a NotFoundError.
// Clients, jobs and item_id columns address movies by item id (RDM-005).
func MovieByID(ctx context.Context, client *ent.Client, itemID int64) (*Movie, error) {
	movies, err := Movies(ctx, client, item.IDEQ(itemID))
	if err != nil {
		return nil, err
	}
	if len(movies) == 0 {
		return nil, &ent.NotFoundError{}
	}
	return movies[0], nil
}

// APIID is the movie's client-visible id: its item id.
func (m *Movie) APIID() string { return strconv.FormatInt(m.ID, 10) }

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
