package app

import (
	"context"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"slices"

	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

var _ httpapi.EventScope = (*App)(nil)

func (app *App) EventStart(ctx context.Context, lastEventID string) (string, bool, error) {
	return app.events.EventStart(ctx, lastEventID)
}

func (app *App) EventsAfterCursor(ctx context.Context, after string, limit int) ([]httpapi.Event, error) {
	return app.events.EventsAfterCursor(ctx, after, limit)
}

func (app *App) SubscribeEphemeral() (<-chan httpapi.Event, func()) {
	return app.events.SubscribeEphemeral()
}

func (app *App) EventsChanged() <-chan struct{} {
	if app.events == nil {
		return nil
	}
	return app.events.EventsChanged()
}

func (app *App) EventsAfter(ctx context.Context, after int64, limit int) ([]httpapi.Event, error) {
	return app.events.EventsAfter(ctx, after, limit)
}

func (app *App) EventBounds(ctx context.Context) (int64, int64, error) {
	return app.events.EventBounds(ctx)
}

func (app *App) EventVisible(ctx context.Context, principal access.Principal, event httpapi.Event) (bool, error) {
	if event.Topic == "jobs" && event.Type == "job" {
		return app.jobEventVisible(ctx, principal, event)
	}
	return httpapi.EventVisible(ctx, principal, event, isScanEvent, app.scanEventVisible, app.eventMovieTarget)
}

func (app *App) eventMovieTarget(ctx context.Context, id int64) (access.Target, bool, error) {
	client := app.store.Catalog
	movie, err := catalogrow.MovieByID(ctx, client, id)
	if ent.IsNotFound(err) {
		return access.Target{}, false, nil
	}
	if err != nil {
		return access.Target{}, false, err
	}
	target, err := moviecatalog.Target(ctx, client, movie)
	return target, true, err
}

// scanEventTypes are the events filtered by root scope (EventVisible).
var scanEventTypes = []string{
	string(gen.ScanCompletedEvent), string(gen.UnmappedFoundEvent), string(gen.FileMovedEvent), string(gen.FileDeletedEvent),
	string(gen.SlotMovedEvent), string(gen.RecyclePurgedEvent),
}

func isScanEvent(kind string) bool { return slices.Contains(scanEventTypes, kind) }
