package store

import (
	"context"
	"path/filepath"
	"strconv"

	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/externalid"
	"github.com/gpdl49/bonnyread/internal/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/store/ent/movie"
	"github.com/gpdl49/bonnyread/internal/store/ent/predicate"
	"github.com/gpdl49/bonnyread/internal/store/ent/slotdefinition"
)

// Movie is a movie read from the unified catalog (RDM-005): its title, year
// and runtime come from the Item, its ids from ExternalID, and its slot,
// placement and monitoring from the ItemSlot and TitleSlot. ID is the legacy
// movies row, which movie_id columns still reference; the row is only an id
// anchor and is never read for anything else once the movie is projected.
type Movie struct {
	ID             int
	ItemID         int64
	Title          string
	Year           int
	RuntimeMinutes *int
	// MetadataID is "<provider>:<value>" of the movie's TMDb id, else its
	// IMDb id, prefixed "library:" for an adopted movie.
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
	// (DOM-043); empty when the movie has no slot yet.
	RootID      string
	Folder      string
	ItemSlotID  int64
	TitleSlotID int64
}

// MonitoredMovie returns the monitored movie, or a NotFoundError. A movie
// that has no ItemSlot yet (no movie root folder, or not projected) is
// found by its legacy anchor.
func MonitoredMovie(ctx context.Context, client *ent.Client) (*Movie, error) {
	movies, err := MoviesWhere(ctx, client, itemslot.MonitoredEQ(true))
	if err != nil {
		return nil, err
	}
	if len(movies) == 0 {
		if movies, err = Movies(ctx, client, movie.SlotPathIsNil()); err != nil {
			return nil, err
		}
	}
	for _, m := range movies {
		if m.Monitored {
			return m, nil
		}
	}
	return nil, &ent.NotFoundError{}
}

// MovieByID returns the movie with the legacy id, or a NotFoundError.
func MovieByID(ctx context.Context, client *ent.Client, id int) (*Movie, error) {
	movies, err := Movies(ctx, client, movie.IDEQ(id))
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
	slots, err := client.ItemSlot.Query().Where(append(preds, itemslot.HasItemWith(item.KindEQ(item.KindMovie)))...).
		Select(itemslot.FieldItemID).All(ctx)
	if err != nil {
		return nil, err
	}
	ids := make([]int64, 0, len(slots))
	for _, s := range slots {
		ids = append(ids, s.ItemID)
	}
	if len(ids) == 0 {
		return nil, nil
	}
	return Movies(ctx, client, movie.ItemIDIn(ids...))
}

// Movies returns the movies whose legacy anchor matches every predicate,
// ordered by id. Anchors filter by id and item id, and by slot path only to
// find a movie that has no ItemSlot.
func Movies(ctx context.Context, client *ent.Client, preds ...predicate.Movie) ([]*Movie, error) {
	anchors, err := client.Movie.Query().Where(preds...).Order(ent.Asc(movie.FieldID)).All(ctx)
	if err != nil || len(anchors) == 0 {
		return nil, err
	}
	itemIDs := make([]int64, 0, len(anchors))
	for _, a := range anchors {
		if a.ItemID != nil {
			itemIDs = append(itemIDs, *a.ItemID)
		}
	}
	items, err := client.Item.Query().Where(item.IDIn(itemIDs...)).All(ctx)
	if err != nil {
		return nil, err
	}
	byItem := make(map[int64]*ent.Item, len(items))
	for _, it := range items {
		byItem[it.ID] = it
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
	slots, err := client.ItemSlot.Query().Where(itemslot.ItemIDIn(itemIDs...),
		itemslot.HasSlotDefinitionWith(slotdefinition.MediaKindEQ(slotdefinition.MediaKindMovie))).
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
	out := make([]*Movie, 0, len(anchors))
	for _, a := range anchors {
		out = append(out, movieView(a, byItem, externals, slotOf))
	}
	return out, nil
}

func movieView(a *ent.Movie, items map[int64]*ent.Item, externals map[int64][]*ent.ExternalID, slots map[int64]*ent.ItemSlot) *Movie {
	m := &Movie{ID: a.ID}
	var it *ent.Item
	if a.ItemID != nil {
		m.ItemID = *a.ItemID
		it = items[*a.ItemID]
	}
	if it == nil {
		// Not projected yet: only possible before the first start of this
		// binary has run ProjectMovies.
		m.Title, m.Year, m.RuntimeMinutes = a.Title, a.Year, a.RuntimeMinutes
		m.MetadataID, m.ExternalIds, m.Slot = a.MetadataID, a.ExternalIds, a.Slot
		m.Monitored, m.SlotPath = a.SlotPath == "", a.SlotPath
		return m
	}
	m.Title, m.RuntimeMinutes = it.Title, it.RuntimeMin
	if it.ReleaseAt != nil {
		m.Year = it.ReleaseAt.Year()
	}
	// The metadata id is the fixture service's id, else the TMDb id, else
	// the first id.
	var primary, fixtureID string
	for _, id := range externals[it.ID] {
		value := id.Provider + ":" + id.Value
		m.ExternalIds = append(m.ExternalIds, value)
		if id.Provider == "tmdb" && primary == "" {
			primary = value
		}
		if id.Provider == "fixture" && fixtureID == "" {
			fixtureID = value
		}
	}
	if fixtureID != "" {
		primary = fixtureID
	}
	if primary == "" && len(m.ExternalIds) > 0 {
		primary = m.ExternalIds[0]
	}
	slot := slots[it.ID]
	if slot == nil {
		// No root folder yet, so no slot: keep the requested slot name.
		m.Slot, m.Monitored = a.Slot, a.SlotPath == ""
	} else {
		m.Slot, m.Monitored, m.ItemSlotID, m.TitleSlotID = slot.Edges.SlotDefinition.Name, slot.Monitored, slot.ID, slot.TitleSlotID
		if ts := slot.Edges.TitleSlot; ts != nil {
			m.RootID, m.Folder = ts.RootFolderID, ts.Path
			if !m.Monitored && ts.Edges.RootFolder != nil {
				m.SlotPath = filepath.Join(ts.Edges.RootFolder.Path, filepath.FromSlash(ts.Path))
			}
		}
	}
	if !m.Monitored && m.SlotPath == "" {
		m.SlotPath = a.SlotPath
	}
	m.MetadataID = primary
	if !m.Monitored {
		m.MetadataID = "library:" + primary
	}
	if primary == "" {
		m.MetadataID = a.MetadataID
	}
	return m
}

// MonitoredMovies returns the monitored movie as a list of zero or one.
func MonitoredMovies(ctx context.Context, client *ent.Client) ([]*Movie, error) {
	m, err := MonitoredMovie(ctx, client)
	if ent.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return []*Movie{m}, nil
}

// MovieByItemID returns the movie projected onto the item, or a
// NotFoundError. Clients and jobs address movies by item id (RDM-005).
func MovieByItemID(ctx context.Context, client *ent.Client, itemID int64) (*Movie, error) {
	movies, err := Movies(ctx, client, movie.ItemIDEQ(itemID))
	if err != nil {
		return nil, err
	}
	if len(movies) == 0 {
		return nil, &ent.NotFoundError{}
	}
	return movies[0], nil
}

// APIID is the movie's client-visible id: its item id.
func (m *Movie) APIID() string { return strconv.FormatInt(m.ItemID, 10) }

// MovieItemIDs maps legacy movie ids to their item ids. Unprojected movies
// are left out.
func MovieItemIDs(ctx context.Context, client *ent.Client, movieIDs ...int) (map[int]int64, error) {
	rows, err := client.Movie.Query().Where(movie.IDIn(movieIDs...), movie.ItemIDNotNil()).
		Select(movie.FieldID, movie.FieldItemID).All(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[int]int64, len(rows))
	for _, row := range rows {
		out[row.ID] = *row.ItemID
	}
	return out, nil
}

// MovieAPIID is the client-visible id of a legacy movie id, or "" when the
// movie is gone or not projected.
func MovieAPIID(ctx context.Context, client *ent.Client, movieID int) (string, error) {
	ids, err := MovieItemIDs(ctx, client, movieID)
	if err != nil {
		return "", err
	}
	id, ok := ids[movieID]
	if !ok {
		return "", nil
	}
	return strconv.FormatInt(id, 10), nil
}

// MovieItemID returns the item id of the legacy movie, projecting the
// movie first if it has none yet. It errors for a movie that does not exist.
func MovieItemID(ctx context.Context, tx *Tx, movieID int) (int64, error) {
	ids, err := MovieItemIDs(ctx, tx.Catalog, movieID)
	if err != nil {
		return 0, err
	}
	if id, ok := ids[movieID]; ok {
		return id, nil
	}
	projection, err := ProjectMovie(ctx, tx, movieID)
	if err != nil {
		return 0, err
	}
	if projection.ItemID == 0 {
		return 0, &ent.NotFoundError{}
	}
	return projection.ItemID, nil
}
