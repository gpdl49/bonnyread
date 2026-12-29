package app

import (
	"context"
	"encoding/json"
	"github.com/gpdl49/bonnyread/internal/platform/plugins/registry"
	"log/slog"
	"strings"
	"sync"
	"time"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/metrics"
	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

// eventLogLagLimit raises platform.event_log_lag (PLT-069, PLT-094).
const eventLogLagLimit = 30 * time.Second

// changeAudience records the ACL metadata of a change (PLT-067). It names
// the permission a principal needs in at least one scope; EventVisible still
// applies row scopes before a stream sends the change.
func changeAudience(_ string, kind string, payload json.RawMessage) *store.Audience {
	if isScanEvent(kind) {
		return &store.Audience{Permission: "library:read", Kind: httpapi.KindMovie}
	}
	if kind == registry.EventChanged {
		return &store.Audience{Permission: "system:manage"}
	}
	if strings.HasPrefix(kind, "profile.") {
		return &store.Audience{Permission: "profile:read"}
	}
	if kind != "resource.changed" && kind != downloadProgressKind {
		return nil
	}
	var change struct {
		Resource string `json:"resource"`
	}
	if json.Unmarshal(payload, &change) != nil {
		return nil
	}
	switch change.Resource {
	case "download":
		return &store.Audience{Permission: "activity:read", Kind: httpapi.KindMovie}
	case "tv_download":
		return &store.Audience{Permission: "activity:read", Kind: httpapi.KindTV}
	case "item":
		return &store.Audience{Permission: "library:read", Kind: httpapi.KindMovie}
	}
	return nil
}

// EventStart returns a stream's starting cursor (PLT-068, PLT-070).
func (app *App) EventStart(ctx context.Context, lastEventID string) (string, bool, error) {
	oldest, newest, err := store.ChangeLogBounds(ctx, app.store.State.DB)
	if err != nil {
		return "", false, err
	}
	if lastEventID == "" {
		return newest.String(), false, nil
	}
	cursor, err := store.ParseChangeCursor(lastEventID)
	if err == nil {
		cursor, err = store.ResolveChangeCursor(ctx, app.store.State.DB, cursor)
	}
	// A bare sequence that names no row on PostgreSQL resolves to a zero
	// transaction ID; one past the newest row is not from this log.
	ahead := cursor.TxID == 0 && cursor.Seq > newest.Seq
	if err != nil || ahead || cursor.Seq < oldest-1 || newest.Before(cursor) {
		return newest.String(), true, nil
	}
	return cursor.String(), false, nil
}

// EventsAfterCursor returns deliverable changes after the cursor.
func (app *App) EventsAfterCursor(ctx context.Context, after string, limit int) ([]httpapi.Event, error) {
	cursor, err := store.ParseChangeCursor(after)
	if err != nil {
		return nil, err
	}
	rows, err := store.ReadChangeLog(ctx, app.store.State.DB, cursor, limit)
	if err != nil {
		return nil, err
	}
	events := make([]httpapi.Event, 0, len(rows))
	for _, row := range rows {
		event := httpapi.Event{ID: row.Cursor.Seq, Cursor: row.Cursor.String(), Type: row.Type, Topic: row.Topic, Data: row.Data}
		if row.Audience != nil {
			event.Permission = row.Audience.Permission
		}
		events = append(events, event)
	}
	return events, nil
}

// EventsChanged is closed when this node's tailer reads new changes.
// downloadProgressKind is the ephemeral download activity change
// (PLT-071). Its payload names the resource like resource.changed.
const downloadProgressKind = "download.progress"

// SubscribeEphemeral streams this node's ephemeral changes to an SSE stream
// (PLT-071). A resync notice carries only its topic.
func (app *App) SubscribeEphemeral() (<-chan httpapi.Event, func()) {
	changes, stop := app.store.SubscribeEphemeral(64)
	out := make(chan httpapi.Event, 64)
	done := make(chan struct{})
	go func() {
		defer close(out)
		for {
			select {
			case <-done:
				return
			case change := <-changes:
				event := httpapi.Event{Type: change.Kind, Topic: change.Topic, Data: change.Payload}
				if change.Resync {
					event.Type = "resync"
					event.Data, _ = json.Marshal(map[string]string{"type": "resync", "topic": change.Topic})
					if change.Topic == "activity" {
						event.Permission = "activity:read"
					}
				} else if change.Audience != nil {
					event.Permission = change.Audience.Permission
				}
				select {
				case out <- event:
				default:
				}
			}
		}
	}()
	var once sync.Once
	return out, func() {
		once.Do(func() {
			stop()
			close(done)
		})
	}
}

func (app *App) EventsChanged() <-chan struct{} {
	if app.tailer == nil {
		return nil
	}
	return app.tailer.Changed()
}

// startChangeTailer runs the node's change-log tailer (PLT-069).
func (app *App) startChangeTailer(ctx context.Context) {
	if app.tailer == nil || app.tailerStop != nil {
		return
	}
	ctx, app.tailerStop = context.WithCancel(ctx)
	app.tailerDone = make(chan struct{})
	go func() {
		defer close(app.tailerDone)
		if err := app.tailer.Run(ctx); err != nil && ctx.Err() == nil {
			slog.Warn("Change-log tailer stopped; event streams poll", "error", err)
		}
	}()
}

func (app *App) stopChangeTailer() {
	if app.tailerStop != nil {
		app.tailerStop()
		<-app.tailerDone
		app.tailerStop, app.tailerDone = nil, nil
	}
}

func (app *App) setupChangeLog(config Config) {
	app.store.NodeID = config.NodeID
	app.store.Audience = changeAudience
	app.tailer = &store.ChangeTailer{Store: app.store, OnLag: metrics.ObserveEventLogLag, OnChanges: app.pluginChanges}
}

// eventLogLagCheck raises platform.event_log_lag while committed changes
// wait behind an open transaction for longer than 30 s (PLT-069, PLT-094).
type eventLogLagCheck struct {
	app   *App
	limit time.Duration // tests shorten eventLogLagLimit
}

func (eventLogLagCheck) ID() string              { return "event_log_lag" }
func (eventLogLagCheck) Scope() health.Scope     { return health.ScopeCluster }
func (eventLogLagCheck) Triggers() []string      { return nil }
func (eventLogLagCheck) Interval() time.Duration { return time.Minute }
func (check eventLogLagCheck) Run(ctx context.Context) ([]health.Issue, error) {
	limit := check.limit
	if limit <= 0 {
		limit = eventLogLagLimit
	}
	lag, err := store.ChangeLogLag(ctx, check.app.store.State.DB)
	if err != nil || lag <= limit {
		return nil, err
	}
	return []health.Issue{{
		Code: "platform.event_log_lag", Severity: health.SeverityWarning, Subject: "event_log",
		Args: map[string]any{"lagSeconds": int64(lag / time.Second), "limitSeconds": int64(limit / time.Second)},
	}}, nil
}
