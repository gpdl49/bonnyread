package app

import (
	librarylists "github.com/gpdl49/bonnyread/internal/domain/library/lists"
	libraryrepo "github.com/gpdl49/bonnyread/internal/domain/library/repo"
	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	"context"
	"errors"
	"fmt"

	"github.com/gpdl49/bonnyread/internal/domain/request/repo"

	"github.com/gpdl49/bonnyread/internal/domain/library"
	request "github.com/gpdl49/bonnyread/internal/domain/request/model"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
)

// importListHTTP replaces the outbound client in tests.
var importListHTTP library.HTTPDoer

// importListClient goes through the shared egress. List URLs are configured
// by an admin, so private addresses are allowed.
func (app *App) importListClient(ctx context.Context) (library.HTTPDoer, error) {
	if importListHTTP != nil {
		return importListHTTP, nil
	}
	return librarylists.HTTPClient(ctx, app.store.Catalog)
}

func (app *App) fulfilListMovie(ctx context.Context, tx *store.Tx, in *ent.Intent) error {
	slot := in.Edges.SlotDefinition
	if slot.MediaKind != slotdefinition.MediaKindMovie || catalogrow.MovieSlotDefinitionID(slot.Name) != slot.ID {
		return librarylists.WaitFulfilment("slot %s is not a movie slot the movie model can place", slot.ID)
	}
	row, err := tx.Catalog.Item.Get(ctx, *in.ItemID)
	if err != nil {
		return err
	}
	if row.ReleaseAt == nil {
		return librarylists.WaitFulfilment("movie %d has no release year yet", row.ID)
	}
	ids, err := tx.Catalog.ExternalID.Query().Where(externalid.ItemIDEQ(row.ID), externalid.StateEQ(externalid.StateActive)).All(ctx)
	if err != nil {
		return err
	}
	var external []string
	for _, id := range ids {
		external = append(external, id.Provider+":"+id.Value)
	}
	movie, err := moviecatalog.CreateMovie(ctx, tx, moviecatalog.MovieInput{Title: row.Title, Year: row.ReleaseAt.Year(), Slot: slot.Name,
		ExternalIDs: external, IntentRecorded: true})
	if errors.Is(err, moviecatalog.ErrMovieExists) || errors.Is(err, moviecatalog.ErrMovieHasNoSlot) {
		return librarylists.WaitFulfilment("%v", err)
	}
	if err != nil {
		return err
	}
	owner, err := tx.Catalog.Title.Query().Where(title.ItemIDEQ(movie.ID)).Only(ctx)
	if err != nil {
		return err
	}
	return libraryrepo.MarkIntentFulfilled(ctx, tx, in.ID, owner.ID, app.clock())
}

func (app *App) fulfilListSeries(ctx context.Context, tx *store.Tx, in *ent.Intent) error {
	if in.Edges.SlotDefinition.MediaKind != slotdefinition.MediaKindTv {
		return librarylists.WaitFulfilment("slot %s is not a TV slot", in.SlotDefinitionID)
	}
	if in.Preset == nil || *in.Preset != intent.PresetAll {
		return librarylists.WaitFulfilment("only the all preset can be fulfilled")
	}
	scope := request.Scope{Kind: slotdefinition.MediaKindTv, SlotID: in.SlotDefinitionID, EntityID: *in.EntityID, IncludeSpecials: in.IncludeSpecials}
	ri, err := request.New(fmt.Sprintf("import_list:%d", in.ID), scope)
	if err != nil {
		return err
	}
	plan, err := planTVRequest(ctx, tx, ri, string(intent.PresetAll), in.SearchOnFulfil)
	if err != nil {
		return librarylists.WaitFulfilment("%v", err)
	}
	if len(plan.Seasons) == 0 {
		return librarylists.WaitFulfilment("the series has no known seasons")
	}
	root, err := repo.SeriesRoot(ctx, tx, plan.SeriesID, in.SlotDefinitionID)
	if err != nil {
		return err
	}
	if root == "" {
		root = tvMonitoringRootID
	}
	searches, err := executeTVRequestPlan(ctx, tx, ri, plan, tvRequestExecutionOptions{Preset: plan.Preset, SearchOnFulfil: plan.SearchOnFulfil, AuthorizedRootID: root})
	if err != nil {
		return librarylists.WaitFulfilment("%v", err)
	}
	for _, target := range searches {
		if err := app.queueRequestTVSearch(ctx, tx, target.ItemSlotID); err != nil {
			return err
		}
	}
	owner, err := tx.Catalog.Title.Query().Where(title.EntityIDEQ(plan.SeriesID)).Only(ctx)
	if err != nil {
		return err
	}
	return libraryrepo.MarkIntentFulfilled(ctx, tx, in.ID, owner.ID, app.clock())
}

// R8b and R8c supply movie and TV fulfilment in the caller's transaction.
func (app *App) importListService() *librarylists.Service {
	return librarylists.New(app.store, app.clock, app.importListClient, app.fulfilListMovie, app.fulfilListSeries)
}

func (app *App) SyncImportLists(ctx context.Context, force bool) (librarylists.ImportListSyncReport, error) {
	return app.importListService().SyncImportLists(ctx, force)
}
