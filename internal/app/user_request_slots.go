package app

import (
	"context"
	requestpolicy "github.com/gpdl49/bonnyread/internal/domain/request"
	"github.com/gpdl49/bonnyread/internal/domain/request/repo"
	"slices"

	requestapi "github.com/gpdl49/bonnyread/internal/api/requestadapter"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
)

// ListMyRequestSlots lists the slots of kind in which the caller may request:
// those whose resolved requestableBy holds a role in which the caller has
// request:create for the kind (IAM-068, IAM-069), the default slot first.
// Library-group scope is left to creation, which checks the target.
func (app *App) ListMyRequestSlots(ctx context.Context, kind string) (gen.RequestSlotList, error) {
	p := httpapi.RequestMetaFrom(ctx).Principal
	if err := httpapi.AuthorizeRequestHandoff(p, kind); err != nil {
		return gen.RequestSlotList{}, requestapi.RecordDenied(ctx, app.AuditDenied, "listMyRequestSlots", err)
	}
	roles := httpapi.RequestCreateRoles(p, kind)
	holds := func(allowed []string) bool {
		return slices.ContainsFunc(roles, func(role string) bool { return slices.Contains(allowed, role) })
	}
	out := gen.RequestSlotList{Items: []gen.RequestSlot{}}
	err := app.store.Transact(ctx, func(tx *store.Tx) error {
		mediaKind := slotdefinition.MediaKind(kind)
		slots, err := tx.Catalog.SlotDefinition.Query().Where(slotdefinition.MediaKindEQ(mediaKind)).
			Order(ent.Desc(slotdefinition.FieldDefaultForRequests), ent.Asc(slotdefinition.FieldPosition), ent.Asc(slotdefinition.FieldID)).All(ctx)
		if err != nil {
			return err
		}
		for _, slot := range slots {
			policy, err := repo.LoadRequestSlotPolicy(ctx, tx, slot.ID, mediaKind)
			if err != nil {
				return err
			}
			rights := requestpolicy.ResolveRequestSlotRights(policy.DefaultForRequests, httpapi.RequestSlotRights{RequestableBy: policy.RequestableBy, AutoApproveFor: policy.AutoApproveFor})
			if holds(rights.RequestableBy) {
				out.Items = append(out.Items, gen.RequestSlot{Id: slot.ID, Name: slot.Name, Default: policy.DefaultForRequests, AutoApprove: holds(rights.AutoApproveFor)})
			}
		}
		return nil
	})
	return out, err
}
