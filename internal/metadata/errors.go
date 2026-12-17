package metadata

import (
	"errors"
	"time"
)

var ErrNotFound = errors.New("not found upstream")

type RedirectedError struct{ To Ref }

func (*RedirectedError) Error() string { return "upstream record was merged" }

type ThrottledError struct{ RetryAfter time.Duration }

func (*ThrottledError) Error() string { return "upstream rate limited the request" }

type QuotaError struct{ ResetAt time.Time }

func (*QuotaError) Error() string { return "upstream quota exhausted" }

// CredentialRef is a non-secret reference to the source's active credential.
type CredentialRef struct{ Source SourceID }

type AuthError struct{ Credential CredentialRef }

func (*AuthError) Error() string { return "upstream authentication failed" }
