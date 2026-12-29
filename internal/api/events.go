package api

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

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/metrics/series"
)

const eventBatch = 100

type streamLimiter struct {
	mu        sync.Mutex
	total     int
	bySession map[[sha256.Size]byte]*sessionStreams
}

type sessionStreams struct {
	count   int
	revoked chan struct{}
}

// acquire admits a stream for the session. The returned channel closes when
// the session is revoked on this process.
func (l *streamLimiter) acquire(token string) (func(), <-chan struct{}, bool) {
	key := sha256.Sum256([]byte(token))
	l.mu.Lock()
	defer l.mu.Unlock()
	entry := l.bySession[key]
	if l.total >= 64 || (entry != nil && entry.count >= 4) {
		return nil, nil, false
	}
	if l.bySession == nil {
		l.bySession = make(map[[sha256.Size]byte]*sessionStreams)
	}
	if entry == nil {
		entry = &sessionStreams{revoked: make(chan struct{})}
		l.bySession[key] = entry
	}
	entry.count++
	l.total++
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.total--
		entry.count--
		if entry.count == 0 && l.bySession[key] == entry {
			delete(l.bySession, key)
		}
	}, entry.revoked, true
}

// revoke closes the session's open streams on this process. Streams on other
// processes end at their next heartbeat session check.
func (l *streamLimiter) revoke(token string) {
	key := sha256.Sum256([]byte(token))
	l.mu.Lock()
	defer l.mu.Unlock()
	if entry := l.bySession[key]; entry != nil {
		close(entry.revoked)
		delete(l.bySession, key)
	}
}

func (s *server) StreamEvents(ctx context.Context, req gen.StreamEventsRequestObject) (gen.StreamEventsResponseObject, error) {
	stream := eventStream{server: s, ctx: ctx}
	if req.Params.LastEventID != nil {
		id := *req.Params.LastEventID
		if !validEventID(id) {
			return nil, &Problem{Status: 400, Code: "validation_failed", Detail: "Last-Event-ID must be an event ID from this stream."}
		}
		stream.resume = id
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
	resume string
	topics map[string]bool
}

func (s eventStream) log() EventLog {
	if log, ok := s.backend.(EventLog); ok {
		return log
	}
	return legacyEventLog{s.backend}
}

func (s eventStream) VisitStreamEventsResponse(w http.ResponseWriter) error {
	info, _ := s.ctx.Value(requestInfoKey).(requestInfo)
	release, revoked, ok := s.streams.acquire(info.token)
	if !ok {
		w.Header().Set("Retry-After", "3")
		return &Problem{Status: 429, Code: "rate_limited", Detail: "Too many open event streams."}
	}
	defer release()
	defer series.SSEOpened()()
	log := s.log()
	cursor, reset, err := log.EventStart(s.ctx, s.resume)
	if err != nil {
		return err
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
	if !send("retry: 3000\n\n") || (reset && !send("id: %s\nevent: reset\ndata: {\"type\":\"reset\"}\n\n", cursor)) {
		return nil
	}
	var ephemeral <-chan Event
	if source, ok := s.backend.(EphemeralSource); ok {
		var stop func()
		ephemeral, stop = source.SubscribeEphemeral()
		defer stop()
	}
	poll := time.NewTicker(s.poll)
	defer poll.Stop()
	heartbeat := time.NewTicker(s.heartbeat)
	defer heartbeat.Stop()
	for s.ctx.Err() == nil {
		changed := log.EventsChanged()
		events, err := log.EventsAfterCursor(s.ctx, cursor, eventBatch)
		if err != nil {
			return nil
		}
		for _, event := range events {
			if s.ctx.Err() != nil || event.Cursor == "" || event.Cursor == cursor {
				return nil
			}
			cursor = event.Cursor
			if s.topics != nil && !s.topics[event.Topic] {
				continue
			}
			if event.Permission != "" && !info.principal.Can(event.Permission) {
				continue
			}
			switch event.Type {
			case "resource.changed", "job", "search.indexer_completed",
				"scheme.created", "scheme.updated", "scheme.deleted", "assignment.updated", "root_folder",
				"health.failed", "health.restored", "principal.changed",
				"library.scan_completed", "library.unmapped_found", "file.moved", "file.deleted", "slot.moved", "recycle.purged",
				"plugin.changed":
			default:
				continue
			}
			// principal.changed goes only to the affected user's streams, which
			// then end so the client re-authenticates (API-062).
			principalChanged := event.Type == "principal.changed"
			if principalChanged {
				var target struct {
					UserID string `json:"userId"`
				}
				if json.Unmarshal(event.Data, &target) != nil || target.UserID != info.principal.UserID {
					continue
				}
			} else if scoped, ok := s.backend.(EventScope); ok {
				// Events about rows outside the principal's scope are not
				// delivered (IAM-064).
				visible, err := scoped.EventVisible(s.ctx, info.principal, event)
				if err != nil {
					return nil
				}
				if !visible {
					continue
				}
			}
			if event.Type == "search.indexer_completed" {
				var body map[string]json.RawMessage
				var userID string
				if json.Unmarshal(event.Data, &body) != nil {
					return nil
				}
				if target, ok := body["_userId"]; ok {
					if json.Unmarshal(target, &userID) != nil || (userID != "" && userID != info.principal.UserID) {
						continue
					}
					delete(body, "_userId")
					event.Data, _ = json.Marshal(body)
				}
			}
			var payload bytes.Buffer
			if err := json.Compact(&payload, event.Data); err != nil {
				return nil
			}
			if !send("id: %s\nevent: %s\ndata: %s\n\n", event.Cursor, event.Type, payload.Bytes()) || principalChanged {
				return nil
			}
		}
		// Catch up immediately on full pages, while giving heartbeats and cancellation a chance.
		if len(events) >= eventBatch {
			select {
			case <-s.ctx.Done():
				return nil
			case <-revoked:
				return nil
			case <-heartbeat.C:
				if !s.heartbeatFrame(info, send) {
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
			case <-revoked:
				return nil
			case <-poll.C:
				waiting = false
			case <-changed:
				waiting = false
			case event := <-ephemeral:
				if !s.sendEphemeral(info, event, send) {
					return nil
				}
			case <-heartbeat.C:
				if !s.heartbeatFrame(info, send) {
					return nil
				}
			}
		}
	}
	return nil
}

// sendEphemeral writes an ephemeral change the principal may see, with no
// SSE id (PLT-071). It reports false when the stream should end.
func (s eventStream) sendEphemeral(info requestInfo, event Event, send func(string, ...any) bool) bool {
	if s.topics != nil && !s.topics[event.Topic] {
		return true
	}
	if event.Permission != "" && !info.principal.Can(event.Permission) {
		return true
	}
	switch event.Type {
	case "download.progress", "job.progress", "resync":
	default:
		return true
	}
	if scoped, ok := s.backend.(EventScope); ok {
		visible, err := scoped.EventVisible(s.ctx, info.principal, event)
		if err != nil {
			return false
		}
		if !visible {
			return true
		}
	}
	var payload bytes.Buffer
	if err := json.Compact(&payload, event.Data); err != nil {
		return true
	}
	return send("event: %s\ndata: %s\n\n", event.Type, payload.Bytes())
}

// heartbeatFrame re-resolves the stream's credential, so a revoked session or
// key, or a principal_version bump, ends the stream at the next heartbeat.
func (s eventStream) heartbeatFrame(info requestInfo, send func(string, ...any) bool) bool {
	principal, err := s.backend.Authenticate(s.ctx, info.principal.CredentialKind, info.token)
	return err == nil && principal.Authenticated() && principal.UserID == info.principal.UserID &&
		!principal.TOTPEnrolmentRequired && send(": heartbeat\n\n")
}

// legacyEventLog adapts a backend's integer event IDs to EventLog.
type legacyEventLog struct{ backend Backend }

func (l legacyEventLog) EventStart(ctx context.Context, lastEventID string) (string, bool, error) {
	oldest, newest, err := l.backend.EventBounds(ctx)
	if err != nil {
		return "", false, err
	}
	if oldest < 0 || newest < oldest {
		return "", false, errors.New("backend returned invalid event bounds")
	}
	if lastEventID == "" {
		return strconv.FormatInt(newest, 10), false, nil
	}
	id, err := strconv.ParseInt(lastEventID, 10, 64)
	if err != nil || id < oldest-1 || id > newest {
		return strconv.FormatInt(newest, 10), true, nil
	}
	return lastEventID, false, nil
}

func (l legacyEventLog) EventsAfterCursor(ctx context.Context, cursor string, limit int) ([]Event, error) {
	after, err := strconv.ParseInt(cursor, 10, 64)
	if err != nil {
		return nil, err
	}
	events, err := l.backend.EventsAfter(ctx, after, limit)
	for i := range events {
		if events[i].ID <= after {
			return events[:i], errors.New("backend returned an event out of order")
		}
		after = events[i].ID
		events[i].Cursor = strconv.FormatInt(events[i].ID, 10)
	}
	return events, err
}

func (legacyEventLog) EventsChanged() <-chan struct{} { return nil }

// validEventID accepts the decimal cursor shapes a stream sends: a
// nonnegative 64-bit sequence, or a positive 64-bit transaction ID followed
// by a 19-digit sequence (PLT-068).
func validEventID(id string) bool {
	if id == "" || strings.Trim(id, "0123456789") != "" {
		return false
	}
	const seqDigits = 19
	if len(id) <= seqDigits {
		_, err := strconv.ParseInt(id, 10, 64)
		return err == nil
	}
	txid, err := strconv.ParseInt(id[:len(id)-seqDigits], 10, 64)
	if err != nil || txid <= 0 {
		return false
	}
	_, err = strconv.ParseInt(id[len(id)-seqDigits:], 10, 64)
	return err == nil
}
