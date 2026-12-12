package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

const replayCapacity = 16

type recordedEvent struct {
	id      int64
	payload SearchIndexerCompleted
}

type eventLog struct {
	mu      sync.Mutex
	lastID  int64
	events  []recordedEvent
	changed chan struct{}
	active  atomic.Int64
}

func newEventLog() *eventLog {
	return &eventLog{events: make([]recordedEvent, 0, replayCapacity), changed: make(chan struct{})}
}

func (l *eventLog) publish(indexer string) int64 {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.lastID++
	if len(l.events) == replayCapacity {
		copy(l.events, l.events[1:])
		l.events = l.events[:replayCapacity-1]
	}
	l.events = append(l.events, recordedEvent{l.lastID, SearchIndexerCompleted{
		Type: SearchIndexerCompletedTypeSearchIndexerCompleted, SearchId: strconv.FormatInt(l.lastID, 10),
		IndexerId: indexer, Outcome: Succeeded, Count: 1,
	}})
	close(l.changed)
	l.changed = make(chan struct{})
	return l.lastID
}

func (l *eventLog) tail() int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lastID
}

func (l *eventLog) after(cursor int64) (events []recordedEvent, changed <-chan struct{}, latest int64, reset bool) {
	l.mu.Lock()
	defer l.mu.Unlock()

	// A cursor at the immediately preceding ID can still replay every later event.
	if cursor < l.lastID-int64(len(l.events)) || cursor > l.lastID {
		return nil, l.changed, l.lastID, true
	}
	start := int(cursor - (l.lastID - int64(len(l.events))))
	return append([]recordedEvent(nil), l.events[start:]...), l.changed, l.lastID, false
}

// eventStream uses the generated strict response interface and writes SSE frames directly.
type eventStream struct {
	ctx       context.Context
	log       *eventLog
	cursor    *int64
	heartbeat time.Duration
}

func (s eventStream) VisitStreamEventsResponse(w http.ResponseWriter) error {
	cursor := s.log.tail()
	if s.cursor != nil {
		cursor = *s.cursor
	}
	s.log.active.Add(1)
	defer s.log.active.Add(-1)

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	controller := http.NewResponseController(w)
	send := func(frame string) bool {
		if s.ctx.Err() != nil {
			return false
		}
		if _, err := fmt.Fprint(w, frame); err != nil {
			return false
		}
		return controller.Flush() == nil
	}
	if !send("retry: 3000\n\n") {
		return nil
	}

	ticker := time.NewTicker(s.heartbeat)
	defer ticker.Stop()
	for {
		events, changed, latest, reset := s.log.after(cursor)
		if reset {
			data, err := json.Marshal(Reset{Type: ResetTypeReset})
			if err != nil {
				return err
			}
			if !send(fmt.Sprintf("id: %d\nevent: reset\ndata: %s\n\n", latest, data)) {
				return nil
			}
		}
		for _, event := range events {
			data, err := json.Marshal(event.payload)
			if err != nil {
				return err
			}
			if !send(fmt.Sprintf("id: %d\nevent: %s\ndata: %s\n\n", event.id, event.payload.Type, data)) {
				return nil
			}
		}
		cursor = latest
		select {
		case <-s.ctx.Done():
			return nil
		case <-changed:
		case <-ticker.C:
			if !send(": heartbeat\n\n") {
				return nil
			}
		}
	}
}
