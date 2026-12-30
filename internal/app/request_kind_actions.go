package app

import (
	"github.com/gpdl49/bonnyread/internal/kinds/tv"

	"context"

	moviework "github.com/gpdl49/bonnyread/internal/kinds/movie"

	request "github.com/gpdl49/bonnyread/internal/domain/request/model"
	"github.com/gpdl49/bonnyread/internal/domain/request/repo"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
)

// R8d composes the request scope and kind hooks.
// These movie and TV adapters keep their existing catalog and search actions
// together until R8 moves them to the kind packages.
func resolveRequestApproval(ctx context.Context, tx *store.Tx, row *ent.Intent) (request.FulfilmentScope, error) {
	scope := request.FulfilmentScope{Intent: row}
	var err error
	switch {
	case repo.IsMovie(row):
		scope.Root, err = moviework.ApprovedRequestRoot(ctx, tx, row)
	case row.EntityID != nil:
		scope.SeriesID, scope.Root, err = tv.ApprovedRequestRoot(ctx, tx, row)
	}
	return scope, err
}

func (app *App) applyPendingRequest(ctx context.Context, tx *store.Tx, scope request.FulfilmentScope) error {
	row := scope.Intent
	if repo.IsMovie(row) {
		return app.movieSearch().FulfilRequestedMovie(ctx, tx, row, scope.Root)
	}
	return tvProblem(app.tvSearch().ApplyPendingRequest(ctx, tx, scope))
}

func checkRequestRetry(ctx context.Context, tx *store.Tx, scope request.FulfilmentScope) (request.RequestFulfilmentReason, error) {
	if repo.IsMovie(scope.Intent) {
		return moviework.CheckRequestRetry(ctx, tx, scope, availableDirectoryBytes)
	}
	reason, err := tv.CheckRequestRetry(ctx, tx, scope, inspectTVRoot)
	return reason, tvProblem(err)
}

func checkRequestSupport(ctx context.Context, tx *store.Tx, requester string, scope request.Scope, body request.AdmissionChoices) error {
	if scope.Kind == slotdefinition.MediaKindMovie && scope.ItemID != 0 {
		return moviework.CheckRequestSupport(ctx, tx, scope, body)
	}
	return tvProblem(tv.CheckRequestSupport(ctx, tx, requester, scope, body))
}
