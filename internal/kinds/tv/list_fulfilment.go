package tv

import (
	librarylists "github.com/gpdl49/bonnyread/internal/domain/library/lists"
	libraryrepo "github.com/gpdl49/bonnyread/internal/domain/library/repo"

	"context"
	"fmt"

	"github.com/gpdl49/bonnyread/internal/domain/request/repo"

	request "github.com/gpdl49/bonnyread/internal/domain/request/model"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
)

func (s *Search) FulfilListSeries(ctx context.Context, tx *store.Tx, in *ent.Intent) error {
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
	plan, err := PlanRequest(ctx, tx, ri, string(intent.PresetAll), in.SearchOnFulfil)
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
		root = MonitoringRootID
	}
	searches, err := ExecuteRequestPlan(ctx, tx, ri, plan, RequestExecutionOptions{Preset: plan.Preset, SearchOnFulfil: plan.SearchOnFulfil, AuthorizedRootID: root}, s.inspectRoot)
	if err != nil {
		return librarylists.WaitFulfilment("%v", err)
	}
	for _, target := range searches {
		if err := s.QueueRequestSearch(ctx, tx, target.ItemSlotID); err != nil {
			return err
		}
	}
	owner, err := tx.Catalog.Title.Query().Where(title.EntityIDEQ(plan.SeriesID)).Only(ctx)
	if err != nil {
		return err
	}
	return libraryrepo.MarkIntentFulfilled(ctx, tx, in.ID, owner.ID, s.clock())
}
