package app

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	httpapi "github.com/gpdl49/bonnyread/internal/api"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"

	"github.com/gpdl49/bonnyread/internal/domain/importing"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/oapi-codegen/nullable"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/library/wanted"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

// wantedQueries returns the derived library queries over the catalog, with
// per-file cutoff evaluation against each title slot's profile (DOM-088).
func (app *App) wantedQueries(client *ent.Client) *wanted.Queries {
	return &wanted.Queries{Client: client, Now: app.clock, Cutoff: app.newCutoffBatch(client)}
}

func (app *App) newCutoffFunc(client *ent.Client) wanted.CutoffFunc {
	return app.newCutoffBatch(client).One
}

func (app *App) newCutoffBatch(client *ent.Client) wanted.CutoffBatch {
	return wanted.NewCutoffBatch(client, func(ctx context.Context, profile *ent.QualityProfile, kind string) (*evaluate.Compiled, error) {
		return evaluation.CompileProfileForDomain(ctx, app.releaseParser, client, profile, kind)
	}, func(ctx context.Context, files []*ent.CatalogFile, kind string, scores bool) (map[int64]evaluate.Incumbent, error) {
		return importing.CutoffFileHolders(ctx, app.releaseParser, client, files, kind, scores)
	})
}

// wantedRoots resolves the caller's library-group scope for kind to root
// folders: nil when every root is visible (IAM-060).
func wantedRoots(ctx context.Context, client *ent.Client, kind string) ([]string, error) {
	all, groups := access.ScopeFilter(requestPrincipal(ctx), "library:read").LibraryGroups(kind)
	if all {
		return nil, nil
	}
	roots, err := identity.GroupRootFolders(ctx, client, groups)
	if roots == nil {
		roots = []string{}
	}
	return roots, err
}

func wantedPageBody(page wanted.Page, err error) (gen.WantedPage, error) {
	if errors.Is(err, wanted.ErrCursor) {
		return gen.WantedPage{}, problem(http.StatusBadRequest, "cursor_mismatch", "Cursor does not match this list.")
	}
	if err != nil {
		return gen.WantedPage{}, httpapi.WantedProblem(err)
	}
	body := gen.WantedPage{Items: make([]gen.WantedItem, 0, len(page.Items)), NextCursor: nullable.NewNullNullable[string]()}
	if page.NextCursor != "" {
		body.NextCursor = nullable.NewNullableWithValue(page.NextCursor)
	}
	for _, row := range page.Items {
		body.Items = append(body.Items, wantedItemBody(row))
	}
	return body, nil
}

func wantedItemBody(row wanted.Row) gen.WantedItem {
	out := gen.WantedItem{ItemSlotId: strconv.FormatInt(row.ItemSlotID, 10), ItemId: strconv.FormatInt(row.ItemID, 10),
		TitleId: strconv.FormatInt(row.TitleID, 10), Slot: row.SlotDefinitionID, MediaKind: gen.WantedItemMediaKind(row.MediaKind),
		ItemKind: gen.WantedItemItemKind(row.ItemKind), Title: row.ItemTitle, ReleaseAt: row.ReleaseAt, ReleasedAt: row.ReleasedAt,
		Coverage: gen.WantedItemCoverage(row.Coverage), Reasons: make([]gen.WantedItemReasons, 0, len(row.Reasons)),
		SeasonNumber: row.SeasonNumber, EpisodeNumber: row.EpisodeNumber}
	if status := row.MovieAvailability; status != nil {
		minimum, pending := gen.MovieMinimumAvailability(status.Minimum), !status.Available
		out.MinimumAvailability, out.AvailableOn, out.AvailabilityPending = &minimum, status.On, &pending
	}
	for _, reason := range row.Reasons {
		out.Reasons = append(out.Reasons, gen.WantedItemReasons(reason))
	}
	if row.SeriesID != 0 {
		id, name := strconv.FormatInt(row.SeriesID, 10), row.SeriesTitle
		out.SeriesId, out.SeriesTitle = &id, &name
	}
	if row.AirDate != nil {
		if day, err := time.Parse(time.DateOnly, *row.AirDate); err == nil {
			out.AirDate = &openapi_types.Date{Time: day}
		}
	}
	return out
}

// ListWantedMissing lists missing (item, slot) pairs (DOM-088).
func (app *App) ListWantedMissing(ctx context.Context, params gen.ListWantedMissingParams) (gen.WantedPage, error) {
	ctx, cancel := callContext(ctx)
	defer cancel()
	kind := string(params.MediaKind)
	waiting := params.AwaitingAvailability != nil && *params.AwaitingAvailability
	if waiting {
		if kind != "" && kind != "movie" {
			return gen.WantedPage{}, problem(http.StatusUnprocessableEntity, "validation_failed", "awaitingAvailability applies only to movies.")
		}
		kind = "movie"
	}
	f, err := wanted.ScopedFilter(ctx, app.wantedCatalog, kind, deref(params.Slot), params.TitleId, params.Limit, params.Cursor, app.wantedScope())
	if err != nil {
		return gen.WantedPage{}, httpapi.WantedProblem(err)
	}
	queries := app.wantedQueries(app.store.Catalog)
	if waiting {
		return wantedPageBody(queries.WaitingMovies(ctx, f))
	}
	return wantedPageBody(queries.Missing(ctx, f))
}

// ListWantedCutoffUnmet lists covered pairs below their profile cutoff.
func (app *App) ListWantedCutoffUnmet(ctx context.Context, params gen.ListWantedCutoffUnmetParams) (gen.WantedPage, error) {
	ctx, cancel := callContext(ctx)
	defer cancel()
	f, err := wanted.ScopedFilter(ctx, app.wantedCatalog, string(params.MediaKind), deref(params.Slot), params.TitleId, params.Limit, params.Cursor, app.wantedScope())
	if err != nil {
		return gen.WantedPage{}, httpapi.WantedProblem(err)
	}
	return wantedPageBody(app.wantedQueries(app.store.Catalog).CutoffUnmet(ctx, f))
}

func deref(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func (app *App) wantedScope() wanted.ScopeHooks {
	return wanted.ScopeHooks{Roots: wantedRoots, Authorize: func(ctx context.Context, kind string) error {
		if err := authorizeTarget(ctx, "library:read", access.Target{Kind: kind}); err != nil {
			return app.recordScopeDenied(ctx, err)
		}
		return nil
	}}
}

func (app *App) GetLibraryAvailability(ctx context.Context, params gen.GetLibraryAvailabilityParams) (gen.Availability, error) {
	ctx, cancel := callContext(ctx)
	defer cancel()
	result, err := wanted.ScopedAvailability(ctx, app.wantedCatalog, wanted.AvailabilityInput{
		SeriesId: params.SeriesId, ItemId: params.ItemId, SeasonId: params.SeasonId,
		Slot: params.Slot, IncludeSpecials: params.IncludeSpecials,
	}, app.wantedQueries, app.wantedScope())
	if err != nil {
		return gen.Availability{}, httpapi.WantedProblem(err)
	}
	return gen.Availability{Total: result.Total, Released: result.Released, Covered: result.Covered,
		Status: gen.AvailabilityStatus(result.Status)}, nil
}

func (app *App) wantedCatalog() *ent.Client { return app.store.Catalog }
