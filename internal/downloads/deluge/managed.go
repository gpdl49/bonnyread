package deluge

import (
	"context"
	"path"
	"strings"

	"github.com/google/uuid"
)

// ManagedMovieDir derives the remote POSIX path from a configured, shared
// download root and the canonical UUIDv7 allocated by the movie grab. The
// caller reserves this directory exclusively and persists it before dispatch.
func ManagedMovieDir(root, attemptID string) (string, error) {
	if !path.IsAbs(root) || root == "/" || path.Clean(root) != root || strings.ContainsAny(root, "\x00\r\n\\") {
		return "", ErrConfig
	}
	id, err := uuid.Parse(attemptID)
	if err != nil || id.Version() != 7 || id.Variant() != uuid.RFC4122 || id.String() != attemptID {
		return "", ErrConfig
	}
	return path.Join(root, "bonnyread-movies", attemptID), nil
}

// AddManagedFilePaused requires verified v1 metainfo. root and attemptID must
// come from the durable intent. A duplicate never yields an ownership receipt.
func (s *Session) AddManagedFilePaused(ctx context.Context, payload []byte, expectedHash, root, attemptID string) (string, error) {
	dir, err := ManagedMovieDir(root, attemptID)
	if err != nil || expectedHash == "" {
		return "", ErrConfig
	}
	return s.addFile(ctx, payload, expectedHash, map[string]any{
		"download_location": dir,
		"add_paused":        true,
		"auto_managed":      false,
		"move_completed":    false,
		"remove_at_ratio":   false,
		"shared":            false,
	})
}
