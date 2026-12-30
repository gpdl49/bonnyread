package movie

import (
	"context"
	"os"

	request "github.com/gpdl49/bonnyread/internal/domain/request/model"
	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

type Requests struct {
	search         func() *Search
	catalogue      func() *Catalogue
	availableBytes func(*os.Root) (*int64, error)
	lookupProblem  func(error) error
}

func NewRequests(search func() *Search, catalogue func() *Catalogue, availableBytes func(*os.Root) (*int64, error),
	lookupProblem func(error) error,
) *Requests {
	return &Requests{search: search, catalogue: catalogue, availableBytes: availableBytes, lookupProblem: lookupProblem}
}

func (s *Requests) LookupExternal(ctx context.Context, target request.ExternalTarget, _ request.CheckExternalReference) (request.ConfirmTarget, error) {
	input, err := s.catalogue().ResolveRequestTarget(ctx, target)
	if err != nil {
		return nil, s.lookupProblem(err)
	}
	return func(ctx context.Context, tx *store.Tx, scope *request.Scope) error {
		id, err := moviecatalog.EnsureRequestedMovieItem(ctx, tx, *input)
		scope.ItemID = id
		return err
	}, nil
}

func (*Requests) ResolveApproval(ctx context.Context, tx *store.Tx, row *ent.Intent) (request.FulfilmentScope, error) {
	root, err := ApprovedRequestRoot(ctx, tx, row)
	return request.FulfilmentScope{Intent: row, Root: root}, err
}

func (*Requests) CheckSupport(ctx context.Context, tx *store.Tx, _ string, scope request.Scope, body request.AdmissionChoices) error {
	return CheckRequestSupport(ctx, tx, scope, body)
}

func (s *Requests) CheckRetry(ctx context.Context, tx *store.Tx, scope request.FulfilmentScope) (request.RequestFulfilmentReason, error) {
	return CheckRequestRetry(ctx, tx, scope, s.availableBytes)
}

func (s *Requests) ApplyPending(ctx context.Context, tx *store.Tx, scope request.FulfilmentScope) error {
	return s.ApplyApproved(ctx, tx, scope)
}

func (s *Requests) ApplyApproved(ctx context.Context, tx *store.Tx, scope request.FulfilmentScope) error {
	return s.search().FulfilRequestedMovie(ctx, tx, scope.Intent, scope.Root)
}
