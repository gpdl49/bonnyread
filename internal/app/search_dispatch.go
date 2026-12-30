package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/profiles"

	"context"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/backlog"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

func (app *App) setupSearchQueue() {
	app.managed.ConfigureSearchQueue(
		func(ctx context.Context, catalog *ent.Client, rule backlog.Rule, now time.Time) (backlog.Set, error) {
			return backlog.Candidates(ctx, app.releaseParser, catalog, app.wantedQueries(catalog), rule, now)
		},
		func(ctx context.Context, tx *store.Tx, audit *identity.AuditSink, id int64, name, action string) error {
			return profiles.ProfileChanged(ctx, tx, audit, "backlog_rule", id, name, action)
		},
		app.movieSearch(), app.tvSearch(),
	)
}
