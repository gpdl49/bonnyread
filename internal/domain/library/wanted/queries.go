package wanted

import (
	"context"
	"net/http"
	"strconv"

	releaseparser "github.com/gpdl49/bonnyread/internal/domain/releaseparser"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfilelink"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
)

// NewCutoffFunc evaluates a covered (item, slot) pair's present files
// against its title slot's quality profile (EVL-065), compiling each profile
// once per list. A pair whose profile is missing has no cutoff.
func NewCutoffFunc(client *ent.Client, parse func() releaseparser.Engine, fileHolder func(context.Context, releaseparser.Engine, *ent.Client, *ent.CatalogFile, string) (evaluate.Incumbent, error)) CutoffFunc {
	type key struct {
		profile int64
		domain  string
	}
	compiled := map[key]*evaluate.Compiled{}
	return func(ctx context.Context, row Row) (Cutoff, error) {
		k := key{row.QualityProfileID, row.MediaKind}
		c, ok := compiled[k]
		if !ok {
			profile, err := client.QualityProfile.Get(ctx, row.QualityProfileID)
			if err != nil && !ent.IsNotFound(err) {
				return Cutoff{}, err
			}
			if profile != nil {
				if c, err = evaluation.CompileProfileForDomain(ctx, parse(), client, profile, row.MediaKind); err != nil {
					return Cutoff{}, err
				}
			}
			compiled[k] = c
		}
		if c == nil {
			return Cutoff{}, nil
		}
		files, err := client.CatalogFile.Query().Where(catalogfile.StateEQ(catalogfile.StatePresent),
			catalogfile.HasLinksWith(catalogfilelink.ItemSlotIDEQ(row.ItemSlotID))).Order(ent.Asc(catalogfile.FieldID)).All(ctx)
		if err != nil {
			return Cutoff{}, err
		}
		var out Cutoff
		for _, f := range files {
			holder, err := fileHolder(ctx, parse(), client, f, row.MediaKind)
			if err != nil {
				return Cutoff{}, err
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

func ScopedFilter(ctx context.Context, client *ent.Client, kind, slot string, titleID *string, limit *int, cursor *string, scope ScopeHooks) (Filter, error) {
	if err := scope.Authorize(ctx, kind); err != nil {
		return Filter{}, err
	}
	f := Filter{MediaKind: kind, SlotDefinitionID: slot}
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
	f.RootFolderIDs, err = scope.Roots(ctx, client, kind)
	return f, err
}

// GetLibraryAvailability computes Availability(target, scope, slot)
// (DOM-090).
func ScopedAvailability(ctx context.Context, client *ent.Client, params AvailabilityInput, queries func(*ent.Client) *Queries, scope ScopeHooks) (Availability, error) {
	invalid := func(detail string) (Availability, error) {
		return Availability{}, problem(http.StatusUnprocessableEntity, "validation_failed", detail)
	}
	if (params.SeriesId == nil) == (params.ItemId == nil) {
		return invalid("Name exactly one of seriesId and itemId.")
	}
	if params.ItemId != nil && params.SeasonId != nil {
		return invalid("seasonId applies to a series only.")
	}
	target := Target{SlotDefinitionID: params.Slot, IncludeSpecials: params.IncludeSpecials}
	kind := string(title.MediaKindTv)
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
				return Availability{}, err
			}
			if n != len(target.Scope) {
				return invalid("Every seasonId must be a season of the series.")
			}
		}
		owner, err = client.Title.Query().Where(title.EntityIDEQ(target.EntityID), title.MediaKindEQ(title.MediaKindTv)).Only(ctx)
	} else {
		kind = string(title.MediaKindMovie)
		if target.ItemID, err = strconv.ParseInt(*params.ItemId, 10, 64); err != nil {
			return invalid("itemId must be a catalog ID.")
		}
		owner, err = client.Title.Query().Where(title.ItemIDEQ(target.ItemID), title.HasItemWith(item.KindEQ(item.KindMovie))).Only(ctx)
	}
	if ent.IsNotFound(err) {
		return Availability{}, notFound
	}
	if err != nil {
		return Availability{}, err
	}
	if err := scope.Authorize(ctx, kind); err != nil {
		return Availability{}, err
	}
	roots, err := scope.Roots(ctx, client, kind)
	if err != nil {
		return Availability{}, err
	}
	slots := client.TitleSlot.Query().Where(titleslot.TitleIDEQ(owner.ID), titleslot.SlotDefinitionIDEQ(params.Slot))
	if roots != nil {
		slots = slots.Where(titleslot.RootFolderIDIn(roots...))
	}
	if ok, err := slots.Exist(ctx); err != nil || !ok {
		if err == nil {
			err = notFound
		}
		return Availability{}, err
	}
	return queries(client).Availability(ctx, target)
}

type AvailabilityInput struct {
	SeriesId        *string
	ItemId          *string
	SeasonId        *[]string
	Slot            string
	IncludeSpecials *bool
}

type ScopeHooks struct {
	Authorize func(context.Context, string) error
	Roots     func(context.Context, *ent.Client, string) ([]string, error)
}

type Problem struct {
	Status int
	Code   string
	Detail string
}

func (err *Problem) Error() string { return err.Code }

func problem(status int, code, detail string) error {
	return &Problem{Status: status, Code: code, Detail: detail}
}
