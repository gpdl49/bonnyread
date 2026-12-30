package app

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	requestapi "github.com/gpdl49/bonnyread/internal/api/requestadapter"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	"github.com/gpdl49/bonnyread/internal/domain/metadata"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tmdb"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tvresolve"
	requestpolicy "github.com/gpdl49/bonnyread/internal/domain/request"
	request "github.com/gpdl49/bonnyread/internal/domain/request/model"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
)

// SearchRequestableTV is a TMDb title search for principals with discover:read
// for TV (MET-100), who need not hold library:read. The results carry no
// library status, so they are the same for every library scope. The call uses
// the shared TMDb client, with its credential resolution and rate limit.
func (app *App) SearchRequestableTV(ctx context.Context, q string) (gen.TVDiscoveryResults, error) {
	if err := httpapi.AuthorizeDiscover(requestPrincipal(ctx), access.KindTV); err != nil {
		return gen.TVDiscoveryResults{}, requestapi.RecordDenied(ctx, app.AuditDenied, "searchRequestableTV", err)
	}
	q = strings.TrimSpace(q)
	if q == "" {
		return gen.TVDiscoveryResults{}, problem(http.StatusBadRequest, "validation_failed", "Enter a TV series title to search.")
	}
	page, err := app.tmdb.SearchTV(ctx, q, 1)
	if err != nil {
		return gen.TVDiscoveryResults{}, tvProviderProblem(err)
	}
	results := make([]gen.TVDiscoveryResult, 0, len(page.Results))
	seen := make(map[int64]bool, len(page.Results))
	for _, series := range page.Results {
		name := strings.TrimSpace(series.Name)
		if series.ID <= 0 || name == "" || seen[series.ID] {
			continue
		}
		seen[series.ID] = true
		result := gen.TVDiscoveryResult{TmdbId: strconv.FormatInt(series.ID, 10), Title: name}
		if year := series.Year(); year > 0 {
			result.Year = &year
		}
		results = append(results, result)
	}
	return gen.TVDiscoveryResults{Results: results}, nil
}

// GetTVRequestTarget resolves a discovered TMDb series to TVDB (MET-103) and
// tells the caller whether createUserRequest would accept its catalog series
// in the slot. The catalog is consulted only through the creation authorizer:
// an absent series and one outside the caller's request scope give the same
// not_in_catalog answer, and only a requestable answer carries catalog data.
//
// Nothing is stored. Adding an uncataloged series, or picking a TVDB series
// for an unresolved one, needs request semantics that do not exist yet.
func (app *App) GetTVRequestTarget(ctx context.Context, tmdbID, slotID string) (gen.TVRequestTarget, error) {
	const op = "getTVRequestTarget"
	p := requestPrincipal(ctx)
	if err := httpapi.AuthorizeDiscover(p, access.KindTV); err != nil {
		return gen.TVRequestTarget{}, requestapi.RecordDenied(ctx, app.AuditDenied, op, err)
	}
	if err := httpapi.AuthorizeRequestHandoff(p, access.KindTV); err != nil {
		return gen.TVRequestTarget{}, requestapi.RecordDenied(ctx, app.AuditDenied, op, err)
	}
	id, err := strconv.ParseInt(tmdbID, 10, 64)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != tmdbID {
		return gen.TVRequestTarget{}, problem(http.StatusBadRequest, "validation_failed", "Choose a valid TMDb series ID.")
	}
	// Slots are not scoped. Check the slot before spending a provider call.
	slot, err := app.store.Catalog.SlotDefinition.Get(ctx, slotID)
	if ent.IsNotFound(err) || (err == nil && slot.MediaKind != slotdefinition.MediaKindTv) {
		return gen.TVRequestTarget{}, problem(http.StatusNotFound, "not_found", "Not found.")
	}
	if err != nil {
		return gen.TVRequestTarget{}, err
	}
	out := gen.TVRequestTarget{TmdbId: tmdbID, SlotId: slotID}

	resolved, err := tvresolve.Resolve(ctx, app.tmdb, app.tvdb, metadata.Ref{Source: tmdb.SourceID, Kind: metadata.Series, ID: tmdbID})
	if _, ok := errors.AsType[*tvresolve.SelectionRequired](err); ok {
		out.Status = gen.TVRequestTargetStatusSelectionRequired
		return out, nil
	}
	if err != nil {
		return gen.TVRequestTarget{}, tvProviderProblem(err)
	}

	out.Status = gen.TVRequestTargetStatusNotInCatalog
	ref := resolved.Ref
	err = app.store.Transact(ctx, func(tx *store.Tx) error {
		series, err := tx.Catalog.ExternalID.Query().Where(externalid.ProviderEQ(string(ref.Source)),
			externalid.NamespaceEQ(string(metadata.Series)), externalid.ValueEQ(ref.ID), externalid.StateEQ(externalid.StateActive)).
			QueryEntity().Where(entity.KindEQ(entity.KindSeries)).Only(ctx)
		if ent.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		scope := request.Scope{SlotID: slotID, EntityID: series.ID}
		write, err := requestpolicy.CreateWrite(ctx, tx, &scope, false)
		if err != nil {
			return err
		}
		probe, err := httpapi.ProbeRequestCreate(p, write.Target, write.SlotRights)
		switch {
		case err != nil:
			return err
		case probe == httpapi.RequestSlotRefused:
			out.Status = gen.TVRequestTargetStatusSlotNotRequestable
			return nil
		case probe != httpapi.RequestCreatable:
			return nil
		}
		seasons, err := tx.Catalog.Entity.Query().Where(entity.KindEQ(entity.KindSeason), entity.ParentIDEQ(series.ID)).
			Order(entity.ByNumber(), entity.ByID()).All(ctx)
		if err != nil {
			return err
		}
		target := gen.TVRequestableSeries{EntityId: strconv.FormatInt(series.ID, 10), Title: series.Title,
			Year: series.Year, Seasons: make([]gen.TVRequestableSeason, 0, len(seasons))}
		for _, season := range seasons {
			if season.Number == nil {
				continue
			}
			target.Seasons = append(target.Seasons, gen.TVRequestableSeason{EntityId: strconv.FormatInt(season.ID, 10),
				Number: *season.Number, Title: season.Title})
		}
		out.Status, out.Target = gen.TVRequestTargetStatusRequestable, &target
		return nil
	})
	if err != nil {
		return gen.TVRequestTarget{}, err
	}
	return out, nil
}
