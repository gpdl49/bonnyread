package model

import (
	"errors"
	"net/http"

	storemodel "github.com/gpdl49/bonnyread/internal/platform/store/model"

	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	"github.com/gpdl49/bonnyread/internal/platform/store"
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

type RequestPreset string

const (
	RequestPresetAll RequestPreset = "all"
)

type RequestFulfilmentReason string

const (
	RequestFulfilmentReasonCatalogRemoved     RequestFulfilmentReason = "catalog_removed"
	RequestFulfilmentReasonJobDiscarded       RequestFulfilmentReason = "job_discarded"
	RequestFulfilmentReasonJobMissing         RequestFulfilmentReason = "job_missing"
	RequestFulfilmentReasonMetadataIncomplete RequestFulfilmentReason = "metadata_incomplete"
	RequestFulfilmentReasonMonitoringConflict RequestFulfilmentReason = "monitoring_conflict"
	RequestFulfilmentReasonPlacementChanged   RequestFulfilmentReason = "placement_changed"
	RequestFulfilmentReasonPlacementInvalid   RequestFulfilmentReason = "placement_invalid"
	RequestFulfilmentReasonPlacementPaused    RequestFulfilmentReason = "placement_paused"
	RequestFulfilmentReasonQueued             RequestFulfilmentReason = "queued"
	RequestFulfilmentReasonStorageUnavailable RequestFulfilmentReason = "storage_unavailable"
	RequestFulfilmentReasonTemporaryError     RequestFulfilmentReason = "temporary_error"
	RequestFulfilmentReasonUnsupportedRequest RequestFulfilmentReason = "unsupported_request"
	RequestFulfilmentReasonUnsupportedSeries  RequestFulfilmentReason = "unsupported_series"
)

func (v RequestFulfilmentReason) Valid() bool {
	switch v {
	case RequestFulfilmentReasonCatalogRemoved, RequestFulfilmentReasonJobDiscarded, RequestFulfilmentReasonJobMissing, RequestFulfilmentReasonMetadataIncomplete, RequestFulfilmentReasonMonitoringConflict, RequestFulfilmentReasonPlacementChanged, RequestFulfilmentReasonPlacementInvalid, RequestFulfilmentReasonPlacementPaused, RequestFulfilmentReasonQueued, RequestFulfilmentReasonStorageUnavailable, RequestFulfilmentReasonTemporaryError, RequestFulfilmentReasonUnsupportedRequest, RequestFulfilmentReasonUnsupportedSeries:
		return true
	default:
		return false
	}
}

// FulfilmentProblem reports a request that cannot be fulfilled now as a
// conflict. The transaction rolls back, so a stored request stays pending and
// an auto-approved one is not created.
func FulfilmentProblem(err error) error {
	var p *access.Denial
	switch {
	case errors.As(err, &p) && p.Status == http.StatusUnprocessableEntity:
		return Problem(409, "conflict", p.Detail)
	case errors.Is(err, catalogrow.ErrTVFollowConflict):
		return BlockFulfilment(RequestFulfilmentReasonMonitoringConflict, "An existing follow of this series or season has a different policy.")
	case errors.Is(err, storemodel.ErrTVMonitoringRootUnavailable), errors.Is(err, storemodel.ErrTVMonitoringSlotUnavailable),
		errors.Is(err, storemodel.ErrTVMonitoringProfileUnavailable), errors.Is(err, storemodel.ErrTVMonitoringPathInvalid),
		errors.Is(err, store.ErrTVRootKindMismatch), errors.Is(err, store.ErrTVRootSlotMismatch):
		return BlockFulfilment(RequestFulfilmentReasonPlacementInvalid, "The series placement needs a valid root, slot, quality profile and path.")
	default:
		return err
	}
}

func Problem(status int, code, detail string) *access.Denial {
	return &access.Denial{Status: status, Code: code, Detail: detail}
}
