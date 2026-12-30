package request

import (
	"errors"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
)

// DeferredFulfilment is a conflict that ends without another decision: a stub
// becomes complete, or an unavailable root returns. Callers that cannot wait
// report its problem.
type DeferredFulfilment struct {
	*access.Denial
	Reason RequestFulfilmentReason
}

func (e *DeferredFulfilment) Unwrap() error { return e.Denial }

func DeferFulfilment(reason RequestFulfilmentReason, detail string) error {
	return &DeferredFulfilment{&access.Denial{Status: 409, Code: "conflict", Detail: detail}, reason}
}

// BlockedFulfilment is a conflict that lasts until someone changes the library
// or the catalog, so approval refuses it.
type BlockedFulfilment struct {
	*access.Denial
	Reason RequestFulfilmentReason
}

func (e *BlockedFulfilment) Unwrap() error { return e.Denial }

func BlockFulfilment(reason RequestFulfilmentReason, detail string) error {
	return &BlockedFulfilment{&access.Denial{Status: 409, Code: "conflict", Detail: detail}, reason}
}

// FulfilmentReason classifies an error of a fulfilment attempt. It is false for
// unexpected errors, which River retries.
func FulfilmentReason(err error) (RequestFulfilmentReason, bool) {
	var waiting *DeferredFulfilment
	var blocked *BlockedFulfilment
	switch {
	case errors.As(err, &waiting):
		return waiting.Reason, true
	case errors.As(err, &blocked):
		return blocked.Reason, true
	case errors.As(err, new(*access.Denial)):
		return RequestFulfilmentReasonUnsupportedRequest, true
	default:
		return RequestFulfilmentReasonTemporaryError, false
	}
}
