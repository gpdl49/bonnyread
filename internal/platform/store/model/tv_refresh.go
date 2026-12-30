package model

import "errors"

// ErrTVRefreshConflict means that a valid snapshot cannot be applied without
// guessing what happened to a stored row that the snapshot does not list, or
// that a TVDB ID already belongs to something else. Nothing is written.
var ErrTVRefreshConflict = errors.New("tv_refresh_conflict")

// ErrTVRefreshStale means that the catalog already holds the result of a fetch
// that started later. Nothing is written, and the caller can drop the snapshot.
var ErrTVRefreshStale = errors.New("tv_refresh_stale")
