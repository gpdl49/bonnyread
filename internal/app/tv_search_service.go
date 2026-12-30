package app

import (
	"errors"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"context"

	"github.com/riverqueue/river"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

func (app *App) tvSearch() *tv.Search {
	return tv.NewSearch(app.store, app.releaseParser, app.managed, tv.SearchRuntime{
		Owner:         func() string { return app.server.OwnerName },
		Clock:         app.clock,
		Authorize:     authorizeTVSearch,
		WithPrincipal: httpapi.WithPrincipal,
		BindRequester: func(ctx context.Context, requester *ent.User) (context.Context, error) {
			principal, err := app.credentials.PrincipalFor(ctx, requester, "", "")
			if err != nil {
				return ctx, err
			}
			return httpapi.WithPrincipal(ctx, principal), nil
		},
		RecordSeasonOutput: func(ctx context.Context, result evaluation.SeasonSearchResult) error {
			return river.RecordOutput(ctx, httpapi.TVSeasonRecommendations(result))
		},
		InspectRoot:          inspectTVRoot,
		JobMetadata:          workflowJobMetadata,
		CaptureNZBFastTarget: app.captureNZBFastTarget,
		UsenetTarget:         func() string { return app.nzbfastTarget },
	}, tv.SearchRefusals{
		TorrentNotConfigured: errTorrentNotConfigured,
		ReleaseBlocked:       errReleaseBlocked,
	})
}

func authorizeTVSearch(ctx context.Context, permission string, target access.Target) error {
	err := authorizeTarget(ctx, permission, target)
	if problem, ok := errors.AsType[*httpapi.Problem](err); ok {
		return &tv.Problem{Status: problem.Status, Code: problem.Code, Detail: problem.Detail}
	}
	return err
}

func inspectTVRoot(row *ent.RootFolder) (string, *int64) {
	issue, available := inspectRoot(row)
	return string(issue), available
}
