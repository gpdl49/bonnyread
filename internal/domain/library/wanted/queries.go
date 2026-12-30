package wanted

import (
	"context"
	"net/http"
	"strconv"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfilelink"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
)

// NewCutoffBatch evaluates each pair's present files against its slot's
// profile (EVL-065), compiling each profile once per list.
func NewCutoffBatch(client *ent.Client,
	compile func(context.Context, *ent.QualityProfile, string) (*evaluate.Compiled, error),
	fileHolders func(context.Context, []*ent.CatalogFile, string, bool) (map[int64]evaluate.Incumbent, error),
) CutoffBatch {
	type key struct {
		profile int64
		domain  string
	}
	compiled := map[key]*evaluate.Compiled{}
	compileFor := func(ctx context.Context, k key) (*evaluate.Compiled, error) {
		if c, ok := compiled[k]; ok {
			return c, nil
		}
		profile, err := client.QualityProfile.Get(ctx, k.profile)
		if ent.IsNotFound(err) {
			compiled[k] = nil
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		c, err := compile(ctx, profile, k.domain)
		if err == nil {
			compiled[k] = c
		}
		return c, err
	}
	return func(ctx context.Context, rows []Row) (map[int64]Cutoff, error) {
		out := make(map[int64]Cutoff)
		if len(rows) == 0 {
			return out, nil
		}
		ids := make([]int64, 0, len(rows))
		bySlot := make(map[int64]Row, len(rows))
		profiles := make(map[int64]*evaluate.Compiled, len(rows))
		withScores := make(map[string]bool)
		for _, row := range rows {
			c, err := compileFor(ctx, key{row.QualityProfileID, row.MediaKind})
			if err != nil {
				return nil, err
			}
			if c != nil {
				ids = append(ids, row.ItemSlotID)
				bySlot[row.ItemSlotID] = row
				profiles[row.ItemSlotID] = c
				withScores[row.MediaKind] = withScores[row.MediaKind] || len(c.Scores) != 0
			}
		}
		links, err := client.CatalogFileLink.Query().Where(catalogfilelink.ItemSlotIDIn(ids...),
			catalogfilelink.HasFileWith(catalogfile.StateEQ(catalogfile.StatePresent))).WithFile().All(ctx)
		if err != nil {
			return nil, err
		}
		fileKinds := make(map[string]map[int64]*ent.CatalogFile)
		for _, link := range links {
			kind := bySlot[link.ItemSlotID].MediaKind
			if fileKinds[kind] == nil {
				fileKinds[kind] = make(map[int64]*ent.CatalogFile)
			}
			fileKinds[kind][link.FileID] = link.Edges.File
		}
		holders := make(map[string]map[int64]evaluate.Incumbent)
		for kind, files := range fileKinds {
			batch := make([]*ent.CatalogFile, 0, len(files))
			for _, f := range files {
				batch = append(batch, f)
			}
			holders[kind], err = fileHolders(ctx, batch, kind, withScores[kind])
			if err != nil {
				return nil, err
			}
		}
		for _, link := range links {
			row := bySlot[link.ItemSlotID]
			c := profiles[row.ItemSlotID]
			quality, format, score := c.HolderCutoff(ctx, holders[row.MediaKind][link.FileID])
			state := out[row.ItemSlotID]
			state.Quality = state.Quality || quality
			state.Format = state.Format || format
			if state.Score == nil || score < *state.Score {
				state.Score = &score
			}
			out[row.ItemSlotID] = state
		}
		return out, nil
	}
}

// One adapts a cutoff batch for callers evaluating one slot at a time.
func (batch CutoffBatch) One(ctx context.Context, row Row) (Cutoff, error) {
	states, err := batch(ctx, []Row{row})
	return states[row.ItemSlotID], err
}

func ScopedFilter(ctx context.Context, catalog func() *ent.Client, kind, slot string, titleID *string, limit *int, cursor *string, scope ScopeHooks) (Filter, error) {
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
	f.RootFolderIDs, err = scope.Roots(ctx, catalog(), kind)
	return f, err
}

// GetLibraryAvailability computes Availability(target, scope, slot)
// (DOM-090).
func ScopedAvailability(ctx context.Context, catalog func() *ent.Client, params AvailabilityInput, queries func(*ent.Client) *Queries, scope ScopeHooks) (Availability, error) {
	invalid := func(detail string) (Availability, error) {
		return Availability{}, problem(http.StatusUnprocessableEntity, "validation_failed", detail)
	}
	if (params.SeriesId == nil) == (params.ItemId == nil) {
		return invalid("Name exactly one of seriesId and itemId.")
	}
	if params.ItemId != nil && params.SeasonId != nil {
		return invalid("seasonId applies to a series only.")
	}
	client := catalog()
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
