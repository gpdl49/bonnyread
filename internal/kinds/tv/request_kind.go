package tv

import (
	"context"

	request "github.com/gpdl49/bonnyread/internal/domain/request/model"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

type Requests struct {
	search      func() *Search
	catalogue   func() *Catalogue
	inspectRoot RootInspection
	problem     func(error) error
}

func NewRequests(search func() *Search, catalogue func() *Catalogue, inspectRoot RootInspection, problem func(error) error) *Requests {
	return &Requests{search: search, catalogue: catalogue, inspectRoot: inspectRoot, problem: problem}
}

func (s *Requests) LookupExternal(ctx context.Context, target request.ExternalTarget, checkReference request.CheckExternalReference) (request.ConfirmTarget, error) {
	series, err := s.catalogue().ResolveRequestTarget(ctx, target, checkReference)
	if err != nil {
		return nil, s.problem(err)
	}
	return func(ctx context.Context, tx *store.Tx, scope *request.Scope) error {
		return s.problem(series.Apply(ctx, tx, scope))
	}, nil
}

func (*Requests) ResolveApproval(ctx context.Context, tx *store.Tx, row *ent.Intent) (request.FulfilmentScope, error) {
	seriesID, root, err := ApprovedRequestRoot(ctx, tx, row)
	return request.FulfilmentScope{Intent: row, SeriesID: seriesID, Root: root}, err
}

func (s *Requests) CheckSupport(ctx context.Context, tx *store.Tx, requester string, scope request.Scope, body request.AdmissionChoices) error {
	return s.problem(CheckRequestSupport(ctx, tx, requester, scope, body))
}

func (s *Requests) CheckRetry(ctx context.Context, tx *store.Tx, scope request.FulfilmentScope) (request.RequestFulfilmentReason, error) {
	reason, err := CheckRequestRetry(ctx, tx, scope, s.inspectRoot)
	return reason, s.problem(err)
}

func (s *Requests) ApplyPending(ctx context.Context, tx *store.Tx, scope request.FulfilmentScope) error {
	return s.problem(s.search().ApplyPendingRequest(ctx, tx, scope))
}

func (s *Requests) ApplyApproved(ctx context.Context, tx *store.Tx, scope request.FulfilmentScope) error {
	return s.problem(s.search().FulfilRequestedScope(ctx, tx, scope.Intent, scope.Root))
}
