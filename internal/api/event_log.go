package api

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"sync"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/gpdl49/bonnyread/internal/platform/plugins/registry"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

// ChangeAudience records the ACL metadata of a change (PLT-067). It names
// the permission a principal needs in at least one scope; EventVisible still
// applies row scopes before a stream sends the change.
func ChangeAudience(isScanEvent func(string) bool, kind string, payload json.RawMessage) *store.Audience {
	if isScanEvent(kind) {
		return &store.Audience{Permission: "library:read", Kind: access.KindMovie}
	}
	if kind == registry.EventChanged {
		return &store.Audience{Permission: "system:manage"}
	}
	if strings.HasPrefix(kind, "profile.") {
		return &store.Audience{Permission: "profile:read"}
	}
	if kind != "resource.changed" && kind != store.DownloadProgressKind {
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
		return &store.Audience{Permission: "activity:read", Kind: access.KindMovie}
	case "tv_download":
		return &store.Audience{Permission: "activity:read", Kind: access.KindTV}
	case "item":
		return &store.Audience{Permission: "library:read", Kind: access.KindMovie}
	}
	return nil
}

var _ EventLog = (*StoreEventLog)(nil)

// StoreEventLog adapts the store's durable and ephemeral changes for event streams.
type StoreEventLog struct {
	store   *store.Store
	changed func() <-chan struct{}
}

func NewStoreEventLog(db *store.Store, changed func() <-chan struct{}) *StoreEventLog {
	return &StoreEventLog{store: db, changed: changed}
}

func (log *StoreEventLog) EventsChanged() <-chan struct{} { return log.changed() }

// EventStart returns a stream's starting cursor (PLT-068, PLT-070).
func (log *StoreEventLog) EventStart(ctx context.Context, lastEventID string) (string, bool, error) {
	oldest, newest, err := store.ChangeLogBounds(ctx, log.store.State.DB)
	if err != nil {
		return "", false, err
	}
	if lastEventID == "" {
		return newest.String(), false, nil
	}
	cursor, err := store.ParseChangeCursor(lastEventID)
	if err == nil {
		cursor, err = store.ResolveChangeCursor(ctx, log.store.State.DB, cursor)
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
func (log *StoreEventLog) EventsAfterCursor(ctx context.Context, after string, limit int) ([]Event, error) {
	cursor, err := store.ParseChangeCursor(after)
	if err != nil {
		return nil, err
	}
	rows, err := store.ReadChangeLog(ctx, log.store.State.DB, cursor, limit)
	if err != nil {
		return nil, err
	}
	events := make([]Event, 0, len(rows))
	for _, row := range rows {
		event := Event{ID: row.Cursor.Seq, Cursor: row.Cursor.String(), Type: row.Type, Topic: row.Topic, Data: row.Data}
		if row.Audience != nil {
			event.Permission = row.Audience.Permission
		}
		events = append(events, event)
	}
	return events, nil
}

// SubscribeEphemeral streams this node's ephemeral changes to an SSE stream
// (PLT-071). A resync notice carries only its topic.
func (log *StoreEventLog) SubscribeEphemeral() (<-chan Event, func()) {
	changes, stop := log.store.SubscribeEphemeral(64)
	out := make(chan Event, 64)
	done := make(chan struct{})
	go func() {
		defer close(out)
		for {
			select {
			case <-done:
				return
			case change := <-changes:
				event := Event{Type: change.Kind, Topic: change.Topic, Data: change.Payload}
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

func (log *StoreEventLog) EventsAfter(ctx context.Context, after int64, limit int) ([]Event, error) {
	values, err := log.store.ReadEvents(ctx, after, limit)
	if err != nil {
		return nil, err
	}
	events := make([]Event, 0, len(values))
	for _, value := range values {
		events = append(events, Event{ID: int64(value.ID), Type: value.Type, Topic: value.Topic, Data: value.Data})
	}
	return events, nil
}

func (log *StoreEventLog) EventBounds(ctx context.Context) (int64, int64, error) {
	return log.store.EventBounds(ctx)
}

// EventVisible hides `resource.changed` events about movies, downloads and TV
// downloads outside the stream principal's scope (IAM-064, IAM-067). Other
// events are not about scoped rows.
func EventVisible(ctx context.Context, principal access.Principal, event Event, isScanEvent func(string) bool, scanVisible func(context.Context, access.Principal, Event) (bool, error), movieTarget func(context.Context, int64) (access.Target, bool, error)) (bool, error) {
	if isScanEvent(event.Type) {
		return scanVisible(ctx, principal, event)
	}
	if event.Type != "resource.changed" && event.Type != store.DownloadProgressKind {
		return true, nil
	}
	var change struct {
		Resource string `json:"resource"`
		ID       string `json:"id"`
	}
	if err := json.Unmarshal(event.Data, &change); err != nil {
		return false, nil
	}
	switch change.Resource {
	case "download":
		all, _ := access.ScopeFilter(principal, "activity:read").LibraryGroups(access.KindMovie)
		return all, nil
	case "tv_download":
		// The same scope as listTVDownloads.
		return access.ScopeFilter(principal, "activity:read").Contains(access.Target{Kind: access.KindTV}), nil
	case "item":
		scope := access.ScopeFilter(principal, "library:read")
		if all, _ := scope.LibraryGroups(access.KindMovie); all {
			return true, nil
		}
		id, err := strconv.ParseInt(change.ID, 10, 64)
		if err != nil {
			return false, nil
		}
		target, found, err := movieTarget(ctx, id)
		return err == nil && found && scope.Contains(target), err
	}
	return true, nil
}
