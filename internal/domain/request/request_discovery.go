package request

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	request "github.com/gpdl49/bonnyread/internal/domain/request/model"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
)

// SearchDiscovery is a provider title search for principals with discover:read
// for TV (MET-100), who need not hold library:read. The results carry no
// library status, so they are the same for every library scope. The provider adapter retains credential resolution and rate limits.
func (app *Service) SearchDiscovery(ctx context.Context, p access.Principal, kind, q string) ([]DiscoveryCandidate, error) {
	if err := AuthorizeDiscover(p, kind); err != nil {
		return nil, err
	}
	q = strings.TrimSpace(q)
	if q == "" {
		return nil, problem(http.StatusBadRequest, "validation_failed", "Enter a TV series title to search.")
	}
	candidates, err := app.discovery.Search(ctx, kind, q)
	if err != nil {
		return nil, err
	}
	results := make([]DiscoveryCandidate, 0, len(candidates))
	seen := make(map[int64]bool, len(candidates))
	for _, series := range candidates {
		name := strings.TrimSpace(series.Title)
		if series.ID <= 0 || name == "" || seen[series.ID] {
			continue
		}
		seen[series.ID] = true
		series.Title = name
		results = append(results, series)
	}
	return results, nil
}

// ResolveDiscovery resolves a discovered TMDb series to TVDB (MET-103) and
// tells the caller whether createUserRequest would accept its catalog series
// in the slot. The catalog is consulted only through the creation authorizer:
// an absent series and one outside the caller's request scope give the same
// not_in_catalog answer, and only a requestable answer carries catalog data.
//
// Nothing is stored. Adding an uncataloged series, or picking a TVDB series
// for an unresolved one, needs request semantics that do not exist yet.
func (app *Service) ResolveDiscovery(ctx context.Context, p access.Principal, kind, tmdbID, slotID string) (DiscoveryTarget, error) {
	if err := AuthorizeDiscover(p, kind); err != nil {
		return DiscoveryTarget{}, err
	}
	if err := AuthorizeRequestHandoff(p, kind); err != nil {
		return DiscoveryTarget{}, err
	}
	id, err := strconv.ParseInt(tmdbID, 10, 64)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != tmdbID {
		return DiscoveryTarget{}, problem(http.StatusBadRequest, "validation_failed", "Choose a valid TMDb series ID.")
	}
	// Slots are not scoped. Check the slot before spending a provider call.
	slot, err := app.store.Catalog.SlotDefinition.Get(ctx, slotID)
	if ent.IsNotFound(err) || (err == nil && string(slot.MediaKind) != kind) {
		return DiscoveryTarget{}, problem(http.StatusNotFound, "not_found", "Not found.")
	}
	if err != nil {
		return DiscoveryTarget{}, err
	}
	out := DiscoveryTarget{ProviderID: tmdbID, SlotID: slotID}

	ref := DiscoveryReference{Provider: "tmdb", Namespace: "tv", ID: tmdbID}
	known, err := app.store.Catalog.ExternalID.Query().Where(catalogrow.ExternalIdentity(ref.Provider, ref.Namespace, ref.ID)).Exist(ctx)
	if err != nil {
		return DiscoveryTarget{}, err
	}
	if !known {
		var selectionRequired bool
		ref, selectionRequired, err = app.discovery.Resolve(ctx, kind, tmdbID)
		if selectionRequired {
			out.Status = DiscoveryTargetStatusSelectionRequired
			return out, nil
		}
		if err != nil {
			return DiscoveryTarget{}, err
		}
	}

	out.Status = DiscoveryTargetStatusNotInCatalog
	err = app.store.Transact(ctx, func(tx *store.Tx) error {
		series, err := tx.Catalog.ExternalID.Query().Where(catalogrow.ExternalIdentity(ref.Provider, ref.Namespace, ref.ID)).
			QueryEntity().Where(entity.KindEQ(entity.KindSeries)).Only(ctx)
		if ent.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		scope := request.Scope{SlotID: slotID, EntityID: series.ID}
		write, err := CreateWrite(ctx, tx, &scope, false)
		if err != nil {
			return err
		}
		probe, err := ProbeRequestCreate(p, write.Target, write.SlotRights)
		switch {
		case err != nil:
			return err
		case probe == RequestSlotRefused:
			out.Status = DiscoveryTargetStatusSlotNotRequestable
			return nil
		case probe != RequestCreatable:
			return nil
		}
		seasons, err := tx.Catalog.Entity.Query().Where(entity.KindEQ(entity.KindSeason), entity.ParentIDEQ(series.ID)).
			Order(entity.ByNumber(), entity.ByID()).All(ctx)
		if err != nil {
			return err
		}
		target := DiscoveryEntity{ID: series.ID, Title: series.Title,
			Year: series.Year, Children: make([]DiscoveryChild, 0, len(seasons))}
		for _, season := range seasons {
			if season.Number == nil {
				continue
			}
			target.Children = append(target.Children, DiscoveryChild{ID: season.ID,
				Number: *season.Number, Title: season.Title})
		}
		out.Status, out.Target = DiscoveryTargetStatusRequestable, &target
		return nil
	})
	if err != nil {
		return DiscoveryTarget{}, err
	}
	return out, nil
}

type DiscoveryCandidate struct {
	ID    int64
	Title string
	Year  int
}

type DiscoveryReference struct{ Provider, Namespace, ID string }

type DiscoverySources struct {
	Search  func(context.Context, string, string) ([]DiscoveryCandidate, error)
	Resolve func(context.Context, string, string) (DiscoveryReference, bool, error)
}

type DiscoveryTargetStatus string

const (
	DiscoveryTargetStatusSelectionRequired  DiscoveryTargetStatus = "selection_required"
	DiscoveryTargetStatusNotInCatalog       DiscoveryTargetStatus = "not_in_catalog"
	DiscoveryTargetStatusSlotNotRequestable DiscoveryTargetStatus = "slot_not_requestable"
	DiscoveryTargetStatusRequestable        DiscoveryTargetStatus = "requestable"
)

type DiscoveryTarget struct {
	ProviderID string
	SlotID     string
	Status     DiscoveryTargetStatus
	Target     *DiscoveryEntity
}

type DiscoveryEntity struct {
	ID       int64
	Title    string
	Year     *int
	Children []DiscoveryChild
}

type DiscoveryChild struct {
	ID     int64
	Number int
	Title  string
}
