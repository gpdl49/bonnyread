package managed

import (
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

type Error struct {
	Status       int
	Code, Detail string
}

func (e *Error) Error() string { return e.Code }

func problem(status int, code, detail string) error {
	return &Error{Status: status, Code: code, Detail: detail}
}

func notFound(err error, detail string) error {
	if ent.IsNotFound(err) {
		return problem(404, "not_found", detail)
	}
	return err
}

type IndexerPrecondition struct{ ETag string }

func (*IndexerPrecondition) Error() string { return "precondition_failed" }

type IndexerTestLimited struct{ RetryAt time.Time }

func (*IndexerTestLimited) Error() string { return "rate_limited" }
