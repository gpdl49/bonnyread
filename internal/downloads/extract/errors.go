package extract

import (
	"errors"
	"io/fs"
	"strings"
	"syscall"
	"time"

	"github.com/nwaples/rardecode/v2"
	"golift.io/xtractr"
)

// Reason is a DLD-073 extraction failure reason.
type Reason string

const (
	ReasonIO               Reason = "extract_io"
	ReasonCorrupt          Reason = "extract_corrupt"
	ReasonPasswordRequired Reason = "extract_password_required"
	ReasonLimitExceeded    Reason = "extract_limit_exceeded"
	ReasonUnsupported      Reason = "extract_unsupported"
	ReasonDiskFull         Reason = "disk_full"
)

// Class is how a reason is handled (DLD-073).
type Class string

const (
	ClassTransient Class = "transient"
	ClassPermanent Class = "permanent"
	ClassNeedsUser Class = "needs_user"
)

// Class returns the DLD-073 class of a reason.
func (r Reason) Class() Class {
	switch r {
	case ReasonIO, ReasonDiskFull:
		return ClassTransient
	case ReasonCorrupt, ReasonLimitExceeded:
		return ClassPermanent
	default:
		return ClassNeedsUser
	}
}

// Blocklists reports whether failing with the reason blocklists the release
// (DLD-073: corrupt and limit failures do; an I/O failure that ran out of
// retries does not).
func (r Reason) Blocklists() bool {
	return r == ReasonCorrupt || r == ReasonLimitExceeded
}

// Searches reports whether failing with the reason starts a new search.
func (r Reason) Searches() bool { return r == ReasonCorrupt }

// RetryDelays are the extract_io backoffs; after the last the download
// fails (DLD-073).
var RetryDelays = []time.Duration{5 * time.Minute, 20 * time.Minute, time.Hour}

// Error is a typed extraction failure.
type Error struct {
	Reason Reason
	Err    error
}

func (e *Error) Error() string { return string(e.Reason) + ": " + e.Err.Error() }
func (e *Error) Unwrap() error { return e.Err }

// ReasonOf returns the reason of an extraction error, or extract_io for an
// untyped one.
func ReasonOf(err error) Reason {
	var typed *Error
	if errors.As(err, &typed) {
		return typed.Reason
	}
	return ReasonIO
}

func wrap(reason Reason, err error) *Error { return &Error{Reason: reason, Err: err} }

// classify maps an xtractr error onto a DLD-073 reason.
func classify(err error) error {
	var typed *Error
	if errors.As(err, &typed) {
		return err
	}
	text := strings.ToLower(err.Error())
	switch {
	case xtractr.IsLimitError(err):
		return wrap(ReasonLimitExceeded, err)
	case errors.Is(err, syscall.ENOSPC):
		return wrap(ReasonDiskFull, err)
	case errors.Is(err, rardecode.ErrArchiveEncrypted), errors.Is(err, rardecode.ErrArchivedFileEncrypted),
		errors.Is(err, rardecode.ErrBadPassword), strings.Contains(text, "password"):
		return wrap(ReasonPasswordRequired, err)
	case errors.Is(err, xtractr.ErrMissingVolume), errors.Is(err, xtractr.ErrChecksum),
		errors.Is(err, xtractr.ErrInvalidHead), strings.Contains(text, "checksum"),
		strings.Contains(text, "crc"), strings.Contains(text, "unexpected eof"),
		strings.Contains(text, "corrupt"), strings.Contains(text, "not a valid"):
		return wrap(ReasonCorrupt, err)
	case errors.Is(err, xtractr.ErrUnknownArchiveType), errors.Is(err, xtractr.ErrInvalidPath),
		strings.Contains(text, "unsupported"), strings.Contains(text, "unknown"):
		return wrap(ReasonUnsupported, err)
	case errors.Is(err, fs.ErrPermission), errors.Is(err, syscall.EIO):
		return wrap(ReasonIO, err)
	}
	return wrap(ReasonIO, err)
}

// Classify maps an extraction library error onto a typed *Error.
func Classify(err error) error { return classify(err) }
