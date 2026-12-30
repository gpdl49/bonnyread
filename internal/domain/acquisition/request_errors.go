package acquisition

import "time"

// RequestError carries the tracker classification used by budget and health
// consumers. It contains no response text or request URL.
type RequestError struct {
	Class   string
	RetryAt time.Time
}

func (e *RequestError) Error() string { return "indexer request: " + e.Class }

type ErrBudget struct{ RetryAt time.Time }
type ErrBackoff struct{ Until time.Time }
type ErrAuthFailed struct{}
type ErrNeedsUser struct{ ChallengeID string }
type ErrDefinition struct{}
type ErrReleaseUnavailable struct{}
type ErrPayloadInvalid struct{}

func (*ErrBudget) Error() string             { return "indexer budget exhausted" }
func (*ErrBackoff) Error() string            { return "indexer request backed off" }
func (*ErrAuthFailed) Error() string         { return "indexer credentials rejected" }
func (*ErrNeedsUser) Error() string          { return "indexer requires user action" }
func (*ErrDefinition) Error() string         { return "invalid indexer definition or response" }
func (*ErrReleaseUnavailable) Error() string { return "indexer release unavailable" }
func (*ErrPayloadInvalid) Error() string     { return "invalid indexer payload" }

// As exposes the caller contract for existing drivers and budget callers
// that already return a classified RequestError.
func (e *RequestError) As(target any) bool {
	switch out := target.(type) {
	case **ErrBudget:
		if e.Class == "budget_denied" {
			*out = &ErrBudget{RetryAt: e.RetryAt}
			return true
		}
	case **ErrBackoff:
		switch e.Class {
		case "transient", "rate_limited", "spacing", "challenge":
			*out = &ErrBackoff{Until: e.RetryAt}
			return true
		}
	case **ErrAuthFailed:
		if e.Class == "auth" {
			*out = &ErrAuthFailed{}
			return true
		}
	case **ErrNeedsUser:
		if e.Class == "needs_user" {
			*out = &ErrNeedsUser{}
			return true
		}
	case **ErrDefinition:
		if e.Class == "definition" {
			*out = &ErrDefinition{}
			return true
		}
	case **ErrReleaseUnavailable:
		if e.Class == "release_unavailable" {
			*out = &ErrReleaseUnavailable{}
			return true
		}
	}
	return false
}

func (*ErrPayloadInvalid) Unwrap() error { return &RequestError{Class: "definition"} }

func (*ErrNeedsUser) Unwrap() error { return &RequestError{Class: "needs_user"} }
