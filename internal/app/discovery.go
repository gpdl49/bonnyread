package app

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/gpdl49/bonnyread/internal/httpapi"
	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
	"github.com/gpdl49/bonnyread/internal/metadata"
	"github.com/gpdl49/bonnyread/internal/metadata/tmdb"
	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/externalid"
	"github.com/gpdl49/bonnyread/internal/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/store/ent/titleslot"
)

// discoveryCacheEntries bounds the per-node discovery LRU (MET-101).
const discoveryCacheEntries = 1024

// DiscoveryQuery is one TMDb discovery read: a list, a filtered discover
// query, or titles related to Related. Kind is movie or series.
type DiscoveryQuery struct {
	Kind     metadata.EntityKind
	List     metadata.DiscoverList
	Filter   *metadata.DiscoverFilter
	Related  string // TMDb ID
	Relation metadata.Relation
	Page     int
}

// Discover runs a discovery read for a principal with discover:read for the
// kind (MET-100) and joins the results' TMDb IDs against the catalog for
// library status (MET-102). Status is given only when the principal's
// library:read covers every library group of the kind; otherwise it is
// withheld for every result, so the answer does not depend on scope (IAM-064).
func (app *App) Discover(ctx context.Context, operation string, query DiscoveryQuery) (gen.DiscoveryPage, error) {
	kind := httpapi.KindMovie
	if query.Kind == metadata.Series {
		kind = httpapi.KindTV
	}
	p := requestPrincipal(ctx)
	if err := httpapi.AuthorizeDiscover(p, kind); err != nil {
		return gen.DiscoveryPage{}, app.recordRequestDenied(ctx, operation, err)
	}
	if query.Page == 0 {
		query.Page = 1
	}
	var page metadata.DiscoverPage
	var err error
	switch {
	case query.Filter != nil:
		filter := *query.Filter
		filter.Page = query.Page
		page, err = app.discoverer.Discover(ctx, query.Kind, filter)
	case query.Related != "":
		id, parseErr := strconv.ParseInt(query.Related, 10, 64)
		if parseErr != nil || id <= 0 {
			return gen.DiscoveryPage{}, problem(http.StatusBadRequest, "validation_failed", "Choose a valid TMDb ID.")
		}
		ref := metadata.Ref{Source: tmdb.SourceID, Kind: query.Kind, ID: query.Related}
		page, err = app.discoverer.Related(ctx, ref, query.Relation, query.Page)
	default:
		page, err = app.discoverer.List(ctx, query.Kind, query.List, query.Page)
	}
	if err != nil {
		return gen.DiscoveryPage{}, discoveryProblem(err)
	}
	out := gen.DiscoveryPage{Page: max(page.Page, 1), TotalPages: page.TotalPages, LibraryStatus: gen.Withheld,
		Results: make([]gen.DiscoveryResult, 0, len(page.Items))}
	ids := make([]string, 0, len(page.Items))
	for _, item := range page.Items {
		result := gen.DiscoveryResult{TmdbId: item.Ref.ID, Title: item.Title}
		if item.Year > 0 {
			year := item.Year
			result.Year = &year
		}
		if item.Overview != "" {
			overview := item.Overview
			result.Overview = &overview
		}
		out.Results = append(out.Results, result)
		ids = append(ids, item.Ref.ID)
	}
	if all, _ := httpapi.ScopeFilter(p, "library:read").LibraryGroups(kind); !all {
		return out, nil
	}
	statuses, err := libraryStatus(ctx, app.store.Catalog, query.Kind, ids)
	if err != nil {
		return gen.DiscoveryPage{}, err
	}
	out.LibraryStatus = gen.Included
	for i := range out.Results {
		slots := statuses[out.Results[i].TmdbId]
		if slots == nil {
			slots = []gen.DiscoverySlotStatus{}
		}
		out.Results[i].Library = &slots
	}
	return out, nil
}

func discoveryProblem(err error) error {
	if errors.Is(err, metadata.ErrNotFound) {
		return problem(http.StatusNotFound, "not_found", "TMDb could not find this title.")
	}
	if _, ok := errors.AsType[*metadata.AuthError](err); ok {
		return problem(http.StatusBadGateway, "upstream_auth_failed", "TMDb needs a valid credential.")
	}
	if errors.Is(err, context.Canceled) {
		return err
	}
	return problem(http.StatusServiceUnavailable, "provider_unavailable", "TMDb is unavailable.")
}

// libraryStatus maps TMDb IDs to the slots their catalog title is in. The
// join is ExternalID(provider tmdb) → item (movie) or entity (series) →
// Title → TitleSlot, with each slot's status counted over its ItemSlots
// (DOM-090 without the released refinement). No status is stored (MET-102).
func libraryStatus(ctx context.Context, client *ent.Client, kind metadata.EntityKind, ids []string) (map[string][]gen.DiscoverySlotStatus, error) {
	out := map[string][]gen.DiscoverySlotStatus{}
	if len(ids) == 0 {
		return out, nil
	}
	namespaces := []string{"movie"}
	if kind == metadata.Series {
		namespaces = []string{"tv", "series"}
	}
	rows, err := client.ExternalID.Query().Where(externalid.ProviderEQ(string(tmdb.SourceID)),
		externalid.NamespaceIn(namespaces...), externalid.ValueIn(ids...), externalid.StateEQ(externalid.StateActive)).All(ctx)
	if err != nil || len(rows) == 0 {
		return out, err
	}
	byOwner := map[int64]string{}
	owners := make([]int64, 0, len(rows))
	for _, row := range rows {
		owner := row.ItemID
		if kind == metadata.Series {
			owner = row.EntityID
		}
		if owner != nil {
			byOwner[*owner] = row.Value
			owners = append(owners, *owner)
		}
	}
	titles := client.Title.Query()
	if kind == metadata.Series {
		titles.Where(title.KindEQ(title.KindSeries), title.EntityIDIn(owners...))
	} else {
		titles.Where(title.KindEQ(title.KindMovie), title.ItemIDIn(owners...))
	}
	found, err := titles.All(ctx)
	if err != nil || len(found) == 0 {
		return out, err
	}
	byTitle := map[int64]string{}
	titleIDs := make([]int64, 0, len(found))
	for _, row := range found {
		owner := row.ItemID
		if kind == metadata.Series {
			owner = row.EntityID
		}
		if owner != nil {
			byTitle[row.ID] = byOwner[*owner]
			titleIDs = append(titleIDs, row.ID)
		}
	}
	slots, err := client.TitleSlot.Query().Where(titleslot.TitleIDIn(titleIDs...)).
		Order(titleslot.ByTitleID(), titleslot.BySlotDefinitionID()).All(ctx)
	if err != nil {
		return nil, err
	}
	for _, slot := range slots {
		items, err := client.ItemSlot.Query().Where(itemslot.TitleSlotIDEQ(slot.ID)).
			Select(itemslot.FieldCoverage, itemslot.FieldMonitored).All(ctx)
		if err != nil {
			return nil, err
		}
		// A series slot is monitored through its TitleSlot; a movie slot also
		// needs its one ItemSlot monitored.
		monitored := slot.Monitored && kind == metadata.Series
		covered := 0
		for _, item := range items {
			if item.Coverage == itemslot.CoverageComplete {
				covered++
			}
			if kind == metadata.Movie && slot.Monitored && item.Monitored {
				monitored = true
			}
		}
		status := gen.DiscoverySlotStatusStatusPartial
		switch {
		case covered == 0:
			status = gen.DiscoverySlotStatusStatusNone
		case covered == len(items):
			status = gen.DiscoverySlotStatusStatusComplete
		}
		tmdbID := byTitle[slot.TitleID]
		out[tmdbID] = append(out[tmdbID], gen.DiscoverySlotStatus{SlotId: slot.SlotDefinitionID, Monitored: monitored, Status: status})
	}
	return out, nil
}
