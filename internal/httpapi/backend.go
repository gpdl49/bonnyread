// Package httpapi connects the first-live API contract to the workflow.
package httpapi

import (
	"context"
	"encoding/json"
	"time"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

type LoginSession struct {
	Token     string
	ExpiresAt time.Time
}

type Call struct {
	Operation      string
	Adoption       *gen.LibraryAdoptionConfirmation
	SettingsSource gen.SettingsSource
	MetadataID     string
	ItemID         string
	SearchID       string
	ResultID       string
	IndexerID      string
	JobID          string
	IdempotencyKey string
	RequestHash    string
	Cursor         string
	Limit          int
}

type Reply struct {
	Status   int
	Body     json.RawMessage
	Location string
	Replayed bool
}

type Problem struct {
	Status int
	Code   string
	Detail string
	// Issues and Fields carry the naming extensions of the problem schema.
	Issues []gen.NamingIssue
	Fields []gen.NamingFieldOutcome
}

func (problem *Problem) Error() string { return problem.Code }

type Event struct {
	ID    int64
	Type  string
	Topic string
	Data  json.RawMessage
}

type Backend interface {
	Login(context.Context, string, string) (LoginSession, error)
	Authenticate(context.Context, string) (bool, error)
	// Logout revokes only the session with this cookie value. Revoking an
	// unknown or already revoked session succeeds without changes.
	Logout(context.Context, string) error
	Execute(context.Context, Call) (Reply, error)
	EventsAfter(context.Context, int64, int) ([]Event, error)
	EventBounds(context.Context) (oldest int64, newest int64, err error)
	Ready(context.Context) error
}
