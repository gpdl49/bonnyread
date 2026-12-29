// Package api connects the first-live API contract to the workflow.
package api

import (
	"context"
	"encoding/json"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/gpdl49/bonnyread/internal/api/gen"
)

// Login steps beyond the password (F1 steps 3 and 4).
const (
	LoginStepTOTP      = "totp"
	LoginStepEnrolTOTP = "enrol-totp"
)

// LoginSession is the result of a sign-in step. Token is a session cookie
// value; with Step LoginStepTOTP there is no token and Challenge must be
// completed at LoginTOTP. With LoginStepEnrolTOTP the session is limited until
// TOTP is enrolled.
type LoginSession struct {
	Token     string
	ExpiresAt time.Time
	Step      string
	Challenge string
}

type Call struct {
	Operation      string
	Adoption       *gen.LibraryAdoptionConfirmation
	SettingsSource gen.SettingsSource
	MetadataID     string
	MetadataQuery  string
	SearchOnAdd    bool
	SeriesID       string
	EpisodeID      string
	SeasonID       string
	Monitored      bool
	SeriesType     string
	ItemID         string
	SearchID       string
	ResultID       string
	IndexerID      string
	JobID          string
	DownloadID     string
	ReservationID  string
	Version        int64
	// Blocklist, Search and DeleteData are the options of the user actions on
	// a Download (DLD-094).
	Blocklist, Search, DeleteData bool
	IdempotencyKey                string
	RequestHash                   string
	Cursor                        string
	Limit                         int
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
	// Candidates lists TVDB series for a manual selection.
	Candidates []gen.TVMetadataCandidate
	// Errors lists field-level problems, such as each template_invalid error.
	Errors []FieldError
}

func (problem *Problem) Error() string { return problem.Code }

// ExtendedProblem is an error that wraps a *Problem whose code has its own
// schema with extra fields. The wrapped Problem sets the response status.
type ExtendedProblem interface {
	error
	// ProblemBody is the whole problem document. Instance is the request ID.
	ProblemBody(instance string) any
}

type Event struct {
	ID    int64
	Type  string
	Topic string
	Data  json.RawMessage
	// Cursor is the opaque SSE event ID. Backends without an EventLog leave
	// it empty and the stream uses ID.
	Cursor string
	// Permission is the change's audience permission, when recorded
	// (PLT-067). A stream skips the change unless the principal holds it;
	// the backend's EventScope still decides finer visibility.
	Permission string
}

// EventLog is the change-log reader a backend may provide instead of
// EventsAfter and EventBounds. Its cursors are opaque decimal strings that
// are valid on every node (PLT-068).
type EventLog interface {
	// EventStart returns the cursor a stream starts after. lastEventID is
	// empty for a new stream. reset reports that the client's position is
	// no longer retained or is unknown, so it must refetch (PLT-070).
	EventStart(ctx context.Context, lastEventID string) (cursor string, reset bool, err error)
	// EventsAfterCursor returns deliverable changes after cursor in order,
	// each with Cursor set.
	EventsAfterCursor(ctx context.Context, cursor string, limit int) ([]Event, error)
	// EventsChanged returns a channel closed when new changes may be
	// available on this node. Streams still poll as a backstop.
	EventsChanged() <-chan struct{}
}

// EphemeralSource is the stream of changes a backend does not write to the
// change log, such as download progress (PLT-071). Streams send them
// without an SSE id, so they never move a client's resume position, and
// drop them while catching up: clients refetch current state on reconnect.
// A change too large to carry has Type "resync" and names its Topic.
type EphemeralSource interface {
	SubscribeEphemeral() (<-chan Event, func())
}

type Backend interface {
	Login(context.Context, string, string) (LoginSession, error)
	// LoginTOTP completes a TOTP challenge with a code or a recovery code.
	// Invalid input returns a 401 Problem.
	LoginTOTP(ctx context.Context, challenge, code, recoveryCode string) (LoginSession, error)
	// Authenticate resolves a credential of the given kind. An unknown
	// credential returns a zero Principal; a revoked or expired one may return
	// a 401 Problem with credential_revoked or credential_expired.
	Authenticate(context.Context, access.CredentialKind, string) (access.Principal, error)
	// Logout revokes only the session with this cookie value. Revoking an
	// unknown or already revoked session succeeds without changes.
	Logout(context.Context, string) error
	Execute(context.Context, Call) (Reply, error)
	EventsAfter(context.Context, int64, int) ([]Event, error)
	EventBounds(context.Context) (oldest int64, newest int64, err error)
	Ready(context.Context) error
}
