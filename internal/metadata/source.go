// Package metadata defines the contracts for metadata sources and their callers.
package metadata

import (
	"context"
	"time"
)

type SourceID string

type EntityKind string

const (
	Series  EntityKind = "series"
	Season  EntityKind = "season"
	Episode EntityKind = "episode"
)

type Ref struct {
	Source SourceID
	Kind   EntityKind
	ID     string
}

type Source interface {
	ID() SourceID
	Info() SourceInfo
}

type SourceInfo struct {
	Attribution Attribution
}

type Attribution struct {
	Text string
	URL  string
}

type Searcher interface {
	Search(ctx context.Context, query Query) ([]Candidate, error)
}

type Query struct {
	RemoteID string
}

type Candidate struct {
	Ref  Ref
	Name string
}

type Fetcher interface {
	Fetch(ctx context.Context, ref Ref, opts FetchOpts) (Doc, error)
}

type FetchOpts struct{}

// Doc holds the fetched source-specific record.
type Doc any

type ChangeFeed interface {
	Changes(ctx context.Context, kind EntityKind, since time.Time) (ChangeBatch, error)
}

type ChangeBatch struct {
	Changes []Change
}

type Change struct {
	Ref        Ref
	Series     *Ref
	ChangedAt  time.Time
	Deleted    bool
	MergedInto *Ref
}
