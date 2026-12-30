package request

import (
	"context"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	"github.com/gpdl49/bonnyread/internal/domain/request/model"
	"github.com/gpdl49/bonnyread/internal/domain/request/repo"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

func (app *Service) lookupExternal(ctx context.Context, principal access.Principal, target model.ExternalTarget) (model.ConfirmTarget, error) {
	if err := AuthorizeRequestHandoff(principal, target.MediaKind); err != nil {
		return nil, err
	}
	return app.kinds.LookupExternal(ctx, target, app.refuseExcludedRef)
}

func (app *Service) refuseExcludedRef(ctx context.Context, provider, namespace, value string) error {
	var excluded bool
	err := app.store.Transact(ctx, func(tx *store.Tx) (err error) {
		excluded, err = repo.RequestExcludedRef(ctx, tx, provider, namespace, value)
		return err
	})
	if err == nil && excluded {
		err = requestExcludedProblem()
	}
	return err
}

func requestExcludedProblem() error {
	return problem(http.StatusConflict, "request_excluded", "This title is excluded from requests.")
}

// apply sets the catalog target of scope inside the creation transaction.
