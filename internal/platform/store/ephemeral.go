package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"sync"
)

// DownloadProgressKind is the ephemeral download activity change (PLT-071).
// Its payload names the resource like resource.changed.
const DownloadProgressKind = "download.progress"

// EphemeralLimit bounds a NOTIFY payload (PostgreSQL allows 8,000 bytes).
// Larger changes go out as a resync notice for their topic (PLT-071).
const EphemeralLimit = 7500

// EphemeralChange is a change that is not written to event_log: job
// progress, download activity progress (PLT-071). Delivery is best effort;
// clients refetch current state on reconnect.
type EphemeralChange struct {
	Topic   string
	Kind    string
	Payload json.RawMessage
	// Resync replaces a change too large for a NOTIFY payload. Subscribers
	// refetch the topic.
	Resync   bool
	Audience *Audience
}

type ephemeralHub struct {
	mu   sync.Mutex
	subs map[chan EphemeralChange]struct{}
	once sync.Once
	// origin identifies this process in notices, so it skips its own
	// changes even when peers share a node ID.
	origin string
}

func (hub *ephemeralHub) originID() string {
	hub.once.Do(func() {
		var b [8]byte
		_, _ = rand.Read(b[:])
		hub.origin = hex.EncodeToString(b[:])
	})
	return hub.origin
}

// ephemeralNotice is the bonnyread_events payload that carries an
// ephemeral change between nodes. Doorbells carry the bare schema name.
type ephemeralNotice struct {
	Schema  string          `json:"schema"`
	Origin  string          `json:"origin"`
	Topic   string          `json:"topic"`
	Kind    string          `json:"kind"`
	Payload json.RawMessage `json:"payload,omitempty"`
	Resync  bool            `json:"resync,omitempty"`
}

// SubscribeEphemeral returns a channel of ephemeral changes on this node,
// local or from peers, and a function that ends the subscription. A slow
// subscriber loses changes rather than blocking publishers. On PostgreSQL
// changes from peers arrive while the doorbell session is listening (the
// change tailer keeps it open).
func (store *Store) SubscribeEphemeral(buffer int) (<-chan EphemeralChange, func()) {
	if buffer <= 0 {
		buffer = 64
	}
	ch := make(chan EphemeralChange, buffer)
	hub := &store.ephemeral
	hub.mu.Lock()
	if hub.subs == nil {
		hub.subs = map[chan EphemeralChange]struct{}{}
	}
	hub.subs[ch] = struct{}{}
	hub.mu.Unlock()
	var once sync.Once
	return ch, func() {
		once.Do(func() {
			hub.mu.Lock()
			delete(hub.subs, ch)
			hub.mu.Unlock()
		})
	}
}

func (store *Store) deliverEphemeral(change EphemeralChange) {
	if change.Audience == nil && store.Audience != nil {
		change.Audience = store.Audience(change.Topic, change.Kind, change.Payload)
	}
	hub := &store.ephemeral
	hub.mu.Lock()
	defer hub.mu.Unlock()
	for ch := range hub.subs {
		select {
		case ch <- change:
		default:
		}
	}
}

// PublishEphemeral delivers a change to this node's subscribers and, on
// PostgreSQL, to peers as the bonnyread_events payload. It never writes
// event_log (PLT-071).
func (store *Store) PublishEphemeral(ctx context.Context, topic, kind string, payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	change := EphemeralChange{Topic: topic, Kind: kind, Payload: raw}
	notice := ephemeralNotice{Origin: store.ephemeral.originID(), Topic: topic, Kind: kind, Payload: raw}
	if len(raw)+len(topic)+len(kind)+256 > EphemeralLimit {
		change.Payload, change.Resync = nil, true
		notice.Payload, notice.Resync = nil, true
	}
	store.deliverEphemeral(change)
	if !store.IsPostgres() {
		return nil
	}
	encoded, err := json.Marshal(notice)
	if err != nil {
		return err
	}
	// The listener matches the schema so tenants sharing a server stay apart.
	_, err = store.State.DB.ExecContext(ctx,
		"SELECT pg_notify($1, jsonb_set($2::jsonb, '{schema}', to_jsonb(current_schema()))::text)",
		EventsChannel, string(encoded))
	return err
}

// receiveEphemeral handles a bonnyread_events payload that is not a bare
// doorbell. It reports whether the payload was an ephemeral notice.
func (store *Store) receiveEphemeral(schema, payload string) bool {
	if len(payload) == 0 || payload[0] != '{' {
		return false
	}
	var notice ephemeralNotice
	if json.Unmarshal([]byte(payload), &notice) != nil {
		return true
	}
	if notice.Schema != schema || notice.Origin == store.ephemeral.originID() {
		// Another tenant's change, or our own, already delivered locally.
		return true
	}
	store.deliverEphemeral(EphemeralChange{Topic: notice.Topic, Kind: notice.Kind, Payload: notice.Payload, Resync: notice.Resync})
	return true
}
