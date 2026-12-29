package egress

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/platform/httpx/settings"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// AssignOutbound updates the indexer and invalidates capabilities before enqueueing their refresh in the caller's transaction.
func AssignOutbound(ctx context.Context, tx *store.Tx, row *ent.Indexer, enqueue func(context.Context, *store.Tx, *ent.Indexer) error) (*ent.Indexer, error) {
	if err := settings.CheckRefs(ctx, tx.Catalog, row.ProxyID, row.SolverID); err != nil {
		return nil, err
	}
	update := row.Update().AddVersion(1)
	if row.ProxyID == nil {
		update.ClearProxyID()
	}
	if row.SolverID == nil {
		update.ClearSolverID()
	}
	saved, err := update.SetNillableProxyID(row.ProxyID).SetNillableSolverID(row.SolverID).Save(ctx)
	if err != nil {
		return nil, err
	}
	if err := row.Edges.State.Update().ClearCaps().ClearCapsFetchedAt().
		SetFacets(map[string]model.FacetState{}).Exec(ctx); err != nil {
		return nil, err
	}
	if err := enqueue(ctx, tx, saved); err != nil {
		return nil, err
	}
	return saved, nil
}
