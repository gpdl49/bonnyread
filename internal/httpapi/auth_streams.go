package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"time"
)

type streamCloserKey struct{}

// withStreamCloser lets the backend close this process's event streams of
// sessions it revoked or invalidated while serving the request
// (CloseSessionStreams).
func (s *server) withStreamCloser(ctx context.Context) context.Context {
	return context.WithValue(ctx, streamCloserKey{}, s)
}

// CloseSessionStreams closes this process's open event streams of the given
// sessions. Session ids are the hex SHA-256 of the cookie value, which is
// also how streams are keyed. The close waits two poll intervals, so a
// stream first delivers the `principal.changed` event committed with the
// change (API-062). Streams on other processes, and streams authenticated by
// an API key, end at their next heartbeat, which re-resolves the credential.
// Outside a request served by this package it does nothing.
func CloseSessionStreams(ctx context.Context, sessionIDs []string) {
	s, _ := ctx.Value(streamCloserKey{}).(*server)
	if s == nil || len(sessionIDs) == 0 {
		return
	}
	keys := make([][sha256.Size]byte, 0, len(sessionIDs))
	for _, id := range sessionIDs {
		var key [sha256.Size]byte
		if decoded, err := hex.DecodeString(id); err == nil && len(decoded) == sha256.Size {
			copy(key[:], decoded)
			keys = append(keys, key)
		}
	}
	time.AfterFunc(2*s.poll+100*time.Millisecond, func() { s.streams.revokeKeys(keys) })
}

// revokeKeys closes the streams of the given session keys on this process.
func (l *streamLimiter) revokeKeys(keys [][sha256.Size]byte) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, key := range keys {
		if entry := l.bySession[key]; entry != nil {
			close(entry.revoked)
			delete(l.bySession, key)
		}
	}
}
