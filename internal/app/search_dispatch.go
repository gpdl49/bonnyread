package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/domain/profiles"

	"context"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/backlog"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/searchintent"
)

// R8d composes the kind search queue routes.
func (app *App) setupSearchQueue() {
	automatic := managed.DispatchRoute{ID: "movie:automatic", BudgetClass: "automatic", Start: app.movieSearch().Dispatch(false)}
	backlogRoute := managed.DispatchRoute{ID: "movie:backlog", BudgetClass: "backlog", Start: app.movieSearch().Dispatch(true)}
	interactive := managed.DispatchRoute{ID: "tv:interactive", BudgetClass: "interactive", Interactive: true, Start: app.tvSearch().StartQueuedSearch}
	app.managed.ConfigureSearchQueue(
		func(ctx context.Context, catalog *ent.Client, rule backlog.Rule, now time.Time) (backlog.Set, error) {
			return backlog.Candidates(ctx, app.releaseParser, catalog, app.wantedQueries(catalog), rule, now)
		},
		func(ctx context.Context, tx *store.Tx, audit *identity.AuditSink, id int64, name, action string) error {
			return profiles.ProfileChanged(ctx, tx, audit, "backlog_rule", id, name, action)
		},
		func(it *ent.Item, lane searchintent.Lane) managed.DispatchRoute {
			if it.Kind == item.KindEpisode {
				return interactive
			}
			if lane == searchintent.LaneBacklog {
				return backlogRoute
			}
			return automatic
		},
		automatic, backlogRoute, interactive,
	)
}
