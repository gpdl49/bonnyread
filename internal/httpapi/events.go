package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

const eventBatch = 100

type streamLimiter struct {
	mu        sync.Mutex
	total     int
	bySession map[[sha256.Size]byte]int
}

func (l *streamLimiter) acquire(token string) (func(), bool) {
	key := sha256.Sum256([]byte(token))
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.total >= 64 || l.bySession[key] >= 4 {
		return nil, false
	}
	if l.bySession == nil {
		l.bySession = make(map[[sha256.Size]byte]int)
	}
	l.bySession[key]++
	l.total++
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.total--
		l.bySession[key]--
		if l.bySession[key] == 0 {
			delete(l.bySession, key)
		}
	}, true
}

func (s *server) StreamEvents(ctx context.Context, req gen.StreamEventsRequestObject) (gen.StreamEventsResponseObject, error) {
	stream := eventStream{server: s, ctx: ctx}
	if req.Params.LastEventID != nil {
		id, err := strconv.ParseInt(*req.Params.LastEventID, 10, 64)
		if err != nil || id < 0 {
			return nil, &Problem{Status: 400, Code: "validation_failed", Detail: "Last-Event-ID must be a nonnegative 64-bit integer."}
		}
		stream.resume = &id
	}
	if req.Params.Topics != nil {
		stream.topics = make(map[string]bool)
		for _, topic := range strings.Split(*req.Params.Topics, ",") {
			if topic = strings.TrimSpace(topic); topic != "" {
				stream.topics[topic] = true
			}
		}
	}
	return stream, nil
}

type eventStream struct {
	*server
	ctx    context.Context
	resume *int64
	topics map[string]bool
}

func (s eventStream) VisitStreamEventsResponse(w http.ResponseWriter) error {
	info, _ := s.ctx.Value(requestInfoKey).(requestInfo)
	release, ok := s.streams.acquire(info.token)
	if !ok {
		w.Header().Set("Retry-After", "3")
		return &Problem{Status: 429, Code: "rate_limited", Detail: "Too many open event streams."}
	}
	defer release()
	oldest, newest, err := s.backend.EventBounds(s.ctx)
	if err != nil {
		return err
	}
	if oldest < 0 || newest < oldest {
		return errors.New("backend returned invalid event bounds")
	}
	cursor := newest
	reset := false
	if s.resume != nil {
		if *s.resume < oldest-1 || *s.resume > newest {
			reset = true
		} else {
			cursor = *s.resume
		}
	}

	controller := http.NewResponseController(w)
	// A wrapper may forward optional response capabilities through Unwrap.
	for current := w; ; {
		if _, ok := current.(http.Flusher); ok {
			break
		}
		if _, ok := current.(interface{ FlushError() error }); ok {
			break
		}
		wrapper, ok := current.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return errors.New("stream response writer cannot flush")
		}
		current = wrapper.Unwrap()
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	send := func(format string, args ...any) bool {
		if s.ctx.Err() != nil {
			return false
		}
		_ = controller.SetWriteDeadline(time.Now().Add(5 * time.Second))
		if _, err := fmt.Fprintf(w, format, args...); err != nil {
			return false
		}
		if err := controller.Flush(); err != nil {
			return false
		}
		_ = controller.SetWriteDeadline(time.Time{})
		return true
	}
	if !send("retry: 3000\n\n") || (reset && !send("id: %d\nevent: reset\ndata: {\"type\":\"reset\"}\n\n", cursor)) {
		return nil
	}
	poll := time.NewTicker(s.poll)
	defer poll.Stop()
	heartbeat := time.NewTicker(s.heartbeat)
	defer heartbeat.Stop()
	for s.ctx.Err() == nil {
		events, err := s.backend.EventsAfter(s.ctx, cursor, eventBatch)
		if err != nil {
			return nil
		}
		for _, event := range events {
			if s.ctx.Err() != nil || event.ID <= cursor {
				return nil
			}
			cursor = event.ID
			if s.topics != nil && !s.topics[event.Topic] {
				continue
			}
			switch event.Type {
			case "resource.changed", "job", "search.indexer_completed":
			default:
				continue
			}
			var payload bytes.Buffer
			if err := json.Compact(&payload, event.Data); err != nil {
				return nil
			}
			if !send("id: %d\nevent: %s\ndata: %s\n\n", event.ID, event.Type, payload.Bytes()) {
				return nil
			}
		}
		// Catch up immediately on full pages, while giving heartbeats and cancellation a chance.
		if len(events) >= eventBatch {
			select {
			case <-s.ctx.Done():
				return nil
			case <-heartbeat.C:
				if !s.heartbeatFrame(info.token, send) {
					return nil
				}
			default:
			}
			continue
		}
		for waiting := true; waiting; {
			select {
			case <-s.ctx.Done():
				return nil
			case <-poll.C:
				waiting = false
			case <-heartbeat.C:
				if !s.heartbeatFrame(info.token, send) {
					return nil
				}
			}
		}
	}
	return nil
}

func (s eventStream) heartbeatFrame(token string, send func(string, ...any) bool) bool {
	ok, err := s.backend.Authenticate(s.ctx, token)
	return err == nil && ok && send(": heartbeat\n\n")
}
