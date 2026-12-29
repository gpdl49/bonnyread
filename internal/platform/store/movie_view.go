package store

import (
	"context"
	"path/filepath"
	"strconv"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/predicate"
)

// Movie is a movie read from the unified catalog (RDM-005): its title, year
// and runtime come from the Item, its ids from ExternalID, and its slot,
// placement and monitoring from the ItemSlot and TitleSlot. ID is the item
// id, which clients, jobs and the item_id columns use.
type Movie struct {
	ID             int64
	Title          string
	Year           int
	RuntimeMinutes *int
	// MetadataID is "<provider>:<value>" of the movie's metadata fixture id,
	// else its TMDb id, else its IMDb id, prefixed "library:" for an adopted
	// movie. An adopted movie without any has LocalMovieMetadataID.
	MetadataID  string
	ExternalIds []string
	// Slot is the slot definition name, such as "1080p".
	Slot string
	// Monitored is the ItemSlot's flag: the one monitored movie, as opposed
	// to read-only adopted placements.
	Monitored bool
	// SlotPath is the absolute folder of an adopted movie's TitleSlot, and
	// empty for the monitored movie.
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
	ids, err := movieItemIDs(ctx, client, preds...)
	if err != nil || len(ids) == 0 {
		return nil, err
	}
	return Movies(ctx, client, item.IDIn(ids...))
}

// Movies returns the movies whose Item matches every predicate, ordered by
// id. A movie is a movie Item with a movie ItemSlot.
func Movies(ctx context.Context, client *ent.Client, preds ...predicate.Item) ([]*Movie, error) {
	movieIDs, err := movieItemIDs(ctx, client)
	if err != nil || len(movieIDs) == 0 {
		return nil, err
	}
	items, err := client.Item.Query().Where(append(preds, item.KindEQ(item.KindMovie), item.IDIn(movieIDs...))...).
		Order(ent.Asc(item.FieldID)).All(ctx)
	if err != nil || len(items) == 0 {
		return nil, err
	}
	itemIDs := make([]int64, 0, len(items))
	for _, it := range items {
		itemIDs = append(itemIDs, it.ID)
	}
	ids, err := client.ExternalID.Query().Where(externalid.ItemIDIn(itemIDs...), externalid.StateEQ(externalid.StateActive)).
		Order(ent.Asc(externalid.FieldID)).All(ctx)
	if err != nil {
		return nil, err
	}
	externals := map[int64][]*ent.ExternalID{}
	for _, id := range ids {
		externals[*id.ItemID] = append(externals[*id.ItemID], id)
	}
	slots, err := client.ItemSlot.Query().Where(itemslot.ItemIDIn(itemIDs...), movieItemSlot()).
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
	out := make([]*Movie, 0, len(items))
	for _, it := range items {
		out = append(out, movieView(it, externals[it.ID], slotOf[it.ID]))
	}
	return out, nil
}

func movieView(it *ent.Item, externals []*ent.ExternalID, slot *ent.ItemSlot) *Movie {
	m := &Movie{ID: it.ID, Title: it.Title, RuntimeMinutes: it.RuntimeMin}
	if it.ReleaseAt != nil {
		m.Year = it.ReleaseAt.Year()
	}
	var tmdb, imdb, fixtureID string
	for _, id := range externals {
		value := id.Provider + ":" + id.Value
		switch id.Provider {
		case "tmdb":
			if tmdb == "" {
				tmdb = value
			}
		case "imdb":
			if imdb == "" {
				imdb = value
			}
		case "fixture":
			if fixtureID == "" {
				fixtureID = value
			}
		default:
			continue
		}
		m.ExternalIds = append(m.ExternalIds, value)
	}
	m.Slot, m.Monitored, m.ItemSlotID, m.TitleSlotID = slot.Edges.SlotDefinition.Name, slot.Monitored, slot.ID, slot.TitleSlotID
	if ts := slot.Edges.TitleSlot; ts != nil {
		m.RootID, m.Folder, m.TitleID = ts.RootFolderID, ts.Path, ts.TitleID
		if !m.Monitored && ts.Edges.RootFolder != nil {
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
	case m.Monitored:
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
