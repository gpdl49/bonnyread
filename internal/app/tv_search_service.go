package app

import (
	"errors"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"context"

	"github.com/riverqueue/river"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

// R8d composes the search bindings alongside the runtime dispatcher.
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
		RecordSeasonOutput: func(ctx context.Context, result tv.SeasonSearchResult) error {
			return river.RecordOutput(ctx, tvSeasonRecommendations(result))
		},
		InspectRoot: func(row *ent.RootFolder) (string, *int64) {
			issue, available := inspectRoot(row)
			return string(issue), available
		},
		JobMetadata:          workflowJobMetadata,
		CaptureNZBFastTarget: app.captureNZBFastTarget,
		EnqueuePack: func(ctx context.Context, tx *store.Tx, id string) error {
			_, err := app.store.Queue.InsertTx(ctx, tx.SQL, tvPackArgs{GrabID: id}, nil)
			return err
		},
		PublishDownload: publishTVDownload,
		NotifyDownload:  notifyTVDownload,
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
