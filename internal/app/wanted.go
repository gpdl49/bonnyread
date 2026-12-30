package app

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/importing"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/oapi-codegen/nullable"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/library/wanted"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfilelink"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
)

// wantedQueries returns the derived library queries over the catalog, with
// per-file cutoff evaluation against each title slot's profile (DOM-088).
func (app *App) wantedQueries(client *ent.Client) *wanted.Queries {
	return &wanted.Queries{Client: client, Now: app.clock, Cutoff: app.newCutoffFunc(client)}
}

// newCutoffFunc evaluates a covered (item, slot) pair's present files
// against its title slot's quality profile (EVL-065), compiling each profile
// once per list. A pair whose profile is missing has no cutoff.
func (app *App) newCutoffFunc(client *ent.Client) wanted.CutoffFunc {
	type key struct {
		profile int64
		domain  string
	}
	compiled := map[key]*evaluate.Compiled{}
	return func(ctx context.Context, row wanted.Row) (wanted.Cutoff, error) {
		k := key{row.QualityProfileID, row.MediaKind}
		c, ok := compiled[k]
		if !ok {
			profile, err := client.QualityProfile.Get(ctx, row.QualityProfileID)
			if err != nil && !ent.IsNotFound(err) {
				return wanted.Cutoff{}, err
			}
			if profile != nil {
				if c, err = evaluation.CompileProfileForDomain(ctx, app.releaseParser, client, profile, row.MediaKind); err != nil {
					return wanted.Cutoff{}, err
				}
			}
			compiled[k] = c
		}
		if c == nil {
			return wanted.Cutoff{}, nil
		}
		files, err := client.CatalogFile.Query().Where(catalogfile.StateEQ(catalogfile.StatePresent),
			catalogfile.HasLinksWith(catalogfilelink.ItemSlotIDEQ(row.ItemSlotID))).Order(ent.Asc(catalogfile.FieldID)).All(ctx)
		if err != nil {
			return wanted.Cutoff{}, err
		}
		var out wanted.Cutoff
		for _, f := range files {
			holder, err := importing.FileHolder(ctx, app.releaseParser, client, f, row.MediaKind)
			if err != nil {
				return wanted.Cutoff{}, err
			}
			quality, format, score := c.HolderCutoff(ctx, holder)
			out.Quality = out.Quality || quality
			out.Format = out.Format || format
			if out.Score == nil || score < *out.Score {
				out.Score = &score
			}
		}
		return out, nil
	}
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

func (app *App) wantedFilter(ctx context.Context, kind, slot string, titleID *string, limit *int, cursor *string) (wanted.Filter, error) {
	if err := authorizeTarget(ctx, "library:read", access.Target{Kind: kind}); err != nil {
		return wanted.Filter{}, app.recordScopeDenied(ctx, err)
	}
	f := wanted.Filter{MediaKind: kind, SlotDefinitionID: slot}
	if titleID != nil {
		id, err := strconv.ParseInt(*titleID, 10, 64)
		if err != nil || id <= 0 {
			return f, problem(http.StatusUnprocessableEntity, "validation_failed", "titleId must be a positive integer.")
		}
		f.TitleID = id
	}
	if limit != nil {
		f.Limit = *limit
	}
	if cursor != nil {
		f.Cursor = *cursor
	}
	var err error
	f.RootFolderIDs, err = wantedRoots(ctx, app.store.Catalog, kind)
	return f, err
}

func wantedPageBody(page wanted.Page, err error) (gen.WantedPage, error) {
	if errors.Is(err, wanted.ErrCursor) {
		return gen.WantedPage{}, problem(http.StatusBadRequest, "cursor_mismatch", "Cursor does not match this list.")
	}
	if err != nil {
		return gen.WantedPage{}, err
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
	f, err := app.wantedFilter(ctx, string(params.MediaKind), deref(params.Slot), params.TitleId, params.Limit, params.Cursor)
	if err != nil {
		return gen.WantedPage{}, err
	}
	return wantedPageBody(app.wantedQueries(app.store.Catalog).Missing(ctx, f))
}

// ListWantedCutoffUnmet lists covered pairs below their profile cutoff.
func (app *App) ListWantedCutoffUnmet(ctx context.Context, params gen.ListWantedCutoffUnmetParams) (gen.WantedPage, error) {
	ctx, cancel := callContext(ctx)
	defer cancel()
	f, err := app.wantedFilter(ctx, string(params.MediaKind), deref(params.Slot), params.TitleId, params.Limit, params.Cursor)
	if err != nil {
		return gen.WantedPage{}, err
	}
	return wantedPageBody(app.wantedQueries(app.store.Catalog).CutoffUnmet(ctx, f))
}

// GetLibraryAvailability computes Availability(target, scope, slot)
// (DOM-090).
func (app *App) GetLibraryAvailability(ctx context.Context, params gen.GetLibraryAvailabilityParams) (gen.Availability, error) {
	ctx, cancel := callContext(ctx)
	defer cancel()
	invalid := func(detail string) (gen.Availability, error) {
		return gen.Availability{}, problem(http.StatusUnprocessableEntity, "validation_failed", detail)
	}
	if (params.SeriesId == nil) == (params.ItemId == nil) {
		return invalid("Name exactly one of seriesId and itemId.")
	}
	if params.ItemId != nil && params.SeasonId != nil {
		return invalid("seasonId applies to a series only.")
	}
	client := app.store.Catalog
	target := wanted.Target{SlotDefinitionID: params.Slot, IncludeSpecials: params.IncludeSpecials}
	kind := access.KindTV
	notFound := problem(http.StatusNotFound, "not_found", "Target not found.")
	var owner *ent.Title
	var err error
	if params.SeriesId != nil {
		if target.EntityID, err = strconv.ParseInt(*params.SeriesId, 10, 64); err != nil {
			return invalid("seriesId must be a catalog ID.")
		}
		if params.SeasonId != nil {
			for _, raw := range *params.SeasonId {
				id, err := strconv.ParseInt(raw, 10, 64)
				if err != nil {
					return invalid("seasonId must be a catalog ID.")
				}
				target.Scope = append(target.Scope, id)
			}
			n, err := client.Entity.Query().Where(entity.IDIn(target.Scope...), entity.ParentIDEQ(target.EntityID),
				entity.KindEQ(entity.KindSeason)).Count(ctx)
			if err != nil {
				return gen.Availability{}, err
			}
			if n != len(target.Scope) {
				return invalid("Every seasonId must be a season of the series.")
			}
		}
		owner, err = client.Title.Query().Where(title.EntityIDEQ(target.EntityID), title.MediaKindEQ(title.MediaKindTv)).Only(ctx)
	} else {
		kind = access.KindMovie
		if target.ItemID, err = strconv.ParseInt(*params.ItemId, 10, 64); err != nil {
			return invalid("itemId must be a catalog ID.")
		}
		owner, err = client.Title.Query().Where(title.ItemIDEQ(target.ItemID), title.HasItemWith(item.KindEQ(item.KindMovie))).Only(ctx)
	}
	if ent.IsNotFound(err) {
		return gen.Availability{}, notFound
	}
	if err != nil {
		return gen.Availability{}, err
	}
	if err := authorizeTarget(ctx, "library:read", access.Target{Kind: kind}); err != nil {
		return gen.Availability{}, app.recordScopeDenied(ctx, err)
	}
	roots, err := wantedRoots(ctx, client, kind)
	if err != nil {
		return gen.Availability{}, err
	}
	slots := client.TitleSlot.Query().Where(titleslot.TitleIDEQ(owner.ID), titleslot.SlotDefinitionIDEQ(params.Slot))
	if roots != nil {
		slots = slots.Where(titleslot.RootFolderIDIn(roots...))
	}
	if ok, err := slots.Exist(ctx); err != nil || !ok {
		if err == nil {
			err = notFound
		}
		return gen.Availability{}, err
	}
	result, err := app.wantedQueries(client).Availability(ctx, target)
	if err != nil {
		return gen.Availability{}, err
	}
	return gen.Availability{Total: result.Total, Released: result.Released, Covered: result.Covered,
		Status: gen.AvailabilityStatus(result.Status)}, nil
}

func deref(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}
