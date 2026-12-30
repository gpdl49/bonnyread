package catalog

import (
	"context"
	"errors"
	"time"

	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
)

// ErrRequestedMovieNotComplete means a movie request targets an item that is
// not a complete movie, so it cannot be placed.
var ErrRequestedMovieNotComplete = errors.New("requested item is not a complete movie")

// EnsureRequestedMovieItem returns the catalog item of a requested movie: the
// movie item that has one of the input's external ids, or a new complete item
// with them (DOM-027: a request may create the item before any Title). It
// writes no Title, slot or Intent; fulfilment places the movie.
func EnsureRequestedMovieItem(ctx context.Context, tx *store.Tx, in MovieInput) (int64, error) {
	ids := movieExternalIDs(in.ExternalIDs)
	if len(ids) == 0 {
		return 0, errors.New("a requested movie needs a TMDb, IMDb or fixture id")
	}
	for _, id := range ids {
		found, err := tx.Catalog.ExternalID.Query().Where(catalogrow.ExternalIdentity(id[0], id[1], id[2]), externalid.ItemIDNotNil()).
			QueryItem().Where(item.KindEQ(item.KindMovie)).First(ctx)
		if err == nil {
			if found.CatalogState == item.CatalogStateStub && in.Year > 0 {
				release := time.Date(in.Year, time.January, 1, 0, 0, 0, 0, time.UTC)
				if err := found.Update().SetTitle(in.Title).SetCleanTitle(catalogrow.CleanTitle(in.Title)).
					SetReleaseAt(release).SetReleasePrecision(item.ReleasePrecisionYear).SetNillableRuntimeMin(in.RuntimeMinutes).
					SetCatalogState(item.CatalogStateComplete).Exec(ctx); err != nil {
					return 0, err
				}
			}
			return found.ID, addMovieExternalIDs(ctx, tx, found.ID, ids)
		}
		if !ent.IsNotFound(err) {
			return 0, err
		}
	}
	release := time.Date(in.Year, time.January, 1, 0, 0, 0, 0, time.UTC)
	row, err := tx.Catalog.Item.Create().SetKind(item.KindMovie).SetTitle(in.Title).SetCleanTitle(catalogrow.CleanTitle(in.Title)).
		SetReleaseAt(release).SetReleasePrecision(item.ReleasePrecisionYear).SetNillableRuntimeMin(in.RuntimeMinutes).
		SetSortKey(0).SetCatalogState(item.CatalogStateComplete).Save(ctx)
	if err != nil {
		return 0, err
	}
	return row.ID, addMovieExternalIDs(ctx, tx, row.ID, ids)
}

// RequestedMoviePlacement is where fulfilment of a movie request puts the
// movie: its existing TitleSlot in the slot, else the slot's defaults in the
// default movie root. Nothing is written.
type RequestedMoviePlacement struct {
	TitleID          int64 // zero when the Title does not exist yet
	TitleSlotID      int64 // zero when the TitleSlot does not exist yet
	RootFolderID     string
	Path             string
	QualityProfileID int64
	Monitored        bool // the ItemSlot is already monitored
	Paused           bool // the TitleSlot is paused (DOM-086)
}

// PlanRequestedMovie resolves the placement of a requested movie in a slot.
// ErrRequestedMovieNotComplete and ErrMovieHasNoSlot report a movie that
// cannot be placed.
func PlanRequestedMovie(ctx context.Context, tx *store.Tx, itemID int64, slotDefinitionID string) (RequestedMoviePlacement, error) {
	var out RequestedMoviePlacement
	row, err := tx.Catalog.Item.Query().Where(item.IDEQ(itemID), item.KindEQ(item.KindMovie)).Only(ctx)
	if ent.IsNotFound(err) {
		return out, ErrRequestedMovieNotComplete
	}
	if err != nil {
		return out, err
	}
	if row.CatalogState != item.CatalogStateComplete {
		return out, ErrRequestedMovieNotComplete
	}
	slot, err := tx.Catalog.SlotDefinition.Query().Where(slotdefinition.IDEQ(slotDefinitionID),
		slotdefinition.MediaKindEQ(slotdefinition.MediaKindMovie)).Only(ctx)
	if err != nil {
		return out, err
	}
	owner, err := tx.Catalog.Title.Query().Where(title.ItemIDEQ(itemID)).Only(ctx)
	switch {
	case err == nil:
		out.TitleID = owner.ID
		ts, err := tx.Catalog.TitleSlot.Query().Where(titleslot.TitleIDEQ(owner.ID), titleslot.SlotDefinitionIDEQ(slot.ID)).Only(ctx)
		if err == nil {
			out.TitleSlotID, out.RootFolderID, out.Path, out.QualityProfileID, out.Paused = ts.ID, ts.RootFolderID, ts.Path, ts.QualityProfileID, !ts.Monitored
			out.Monitored, err = tx.Catalog.ItemSlot.Query().Where(itemslot.ItemIDEQ(itemID), itemslot.TitleSlotIDEQ(ts.ID), itemslot.MonitoredEQ(true)).Exist(ctx)
			return out, err
		}
		if !ent.IsNotFound(err) {
			return out, err
		}
	case !ent.IsNotFound(err):
		return out, err
	}
	year := 0
	if row.ReleaseAt != nil {
		year = row.ReleaseAt.Year()
	}
	placement, err := defaultMoviePlacement(ctx, tx, row.Title, year)
	if err != nil {
		return out, err
	}
	profile, err := movieSlotProfile(ctx, tx, slot.Name)
	if err != nil {
		return out, err
	}
	if placement == nil || profile == 0 {
		return out, ErrMovieHasNoSlot
	}
	out.RootFolderID, out.Path, out.QualityProfileID = placement.RootID, placement.Folder, profile
	return out, nil
}

// EnsureRequestedMovie applies a movie request's placement: it ensures the
// Title, the TitleSlot and a monitored ItemSlot (DOM-068). The request is the
// Title's Intent, so none is written here. It returns the ItemSlot and whether
// its monitored flag changed.
func EnsureRequestedMovie(ctx context.Context, tx *store.Tx, itemID int64, slotDefinitionID string, plan RequestedMoviePlacement, now time.Time) (*ent.ItemSlot, bool, error) {
	titleID := plan.TitleID
	if titleID == 0 {
		owner, err := tx.Catalog.Title.Create().SetKind(title.KindMovie).SetMediaKind(title.MediaKindMovie).SetItemID(itemID).Save(ctx)
		if err != nil {
			return nil, false, err
		}
		titleID = owner.ID
	}
	titleSlotID := plan.TitleSlotID
	if titleSlotID == 0 {
		create := tx.Catalog.TitleSlot.Create().SetTitleID(titleID).SetSlotDefinitionID(slotDefinitionID).
			SetRootFolderID(plan.RootFolderID).SetPath(plan.Path).SetQualityProfileID(plan.QualityProfileID)
		native, err := tx.Catalog.ExternalID.Query().Where(externalid.ItemIDEQ(itemID), externalid.ProviderEQ("tmdb"),
			externalid.NamespaceEQ("movie"), externalid.StateEQ(externalid.StateActive)).Exist(ctx)
		if err != nil {
			return nil, false, err
		}
		if native {
			create.SetMinimumAvailability(titleslot.MinimumAvailabilityReleased)
		}
		ts, err := create.Save(ctx)
		if err != nil {
			return nil, false, err
		}
		titleSlotID = ts.ID
	}
	if err := metadatarepo.TrackMovieRefresh(ctx, tx, itemID, now); err != nil {
		return nil, false, err
	}
	slot, err := tx.Catalog.ItemSlot.Query().Where(itemslot.ItemIDEQ(itemID), itemslot.TitleSlotIDEQ(titleSlotID)).Only(ctx)
	if ent.IsNotFound(err) {
		slot, err = tx.Catalog.ItemSlot.Create().SetItemID(itemID).SetTitleSlotID(titleSlotID).SetSlotDefinitionID(slotDefinitionID).
			SetMonitored(true).Save(ctx)
		return slot, err == nil, err
	}
	if err != nil || slot.Monitored {
		return slot, false, err
	}
	slot, err = slot.Update().SetMonitored(true).AddVersion(1).Save(ctx)
	return slot, err == nil, err
}

// EnsureMovieRequestSlot makes sure the built-in movie slot exists, and marks
// it the default for requests if no movie slot is (DOM-041), so that movies
// can be requested before any is added. It returns the slot's id.
func EnsureMovieRequestSlot(ctx context.Context, tx *store.Tx, slot string) (string, error) {
	id, err := ensureMovieSlotDefinition(ctx, tx, slot)
	if err != nil {
		return "", err
	}
	movie := slotdefinition.MediaKindEQ(slotdefinition.MediaKindMovie)
	exists, err := tx.Catalog.SlotDefinition.Query().Where(movie, slotdefinition.DefaultForRequests(true)).Exist(ctx)
	if err != nil || exists {
		return id, err
	}
	return id, tx.Catalog.SlotDefinition.Update().Where(slotdefinition.IDEQ(id), movie).SetDefaultForRequests(true).Exec(ctx)
}
