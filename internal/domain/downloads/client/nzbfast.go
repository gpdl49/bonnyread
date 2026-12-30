package client

import (
	"context"
	"errors"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/payload"
)

// NZBFastTransport is the part of the NZBFast client the adapter uses.
type NZBFastTransport interface {
	CheckVersion(ctx context.Context) error
	AddForCategory(ctx context.Context, category, marker string, nzb []byte) (nzbfast.AddReceipt, error)
	Observe(ctx context.Context, marker, knownID string) (nzbfast.Observation, error)
}

// NZBFastAdapter is the Client of NZBFast (DLD-027). The marker is the
// Download UUID sent as nzbname. NZBFast settles completion through its
// history (D21, DLD-036): List reconciles queue and history for one marker
// and carries the typed verdict in Observation.Settlement.
type NZBFastAdapter struct {
	Transport NZBFastTransport
	// Category is the default NZBFast category for adds without one.
	Category string
}

var _ Client = NZBFastAdapter{}

func (a NZBFastAdapter) Caps() Caps {
	return Caps{Protocol: Usenet, Labels: LabelCategory, Marker: MarkerNZBName, Unpacks: true, Push: PushNone}
}

func (a NZBFastAdapter) Add(ctx context.Context, req AddRequest) (ClientRef, error) {
	nzb, ok := req.Payload.(payload.NZB)
	if !ok {
		return "", ErrRejected
	}
	category := req.Category
	if category == "" {
		category = a.Category
	}
	receipt, err := a.Transport.AddForCategory(ctx, category, req.Marker, nzb.Document.Bytes())
	if errors.Is(err, nzbfast.ErrRejected) {
		return "", errors.Join(ErrRejected, err)
	}
	if err == nil && receipt.Held {
		// A held duplicate is acknowledged but not this Download's job
		// (DLD-014); the caller reconciles it through List.
		return "", ErrHeld{Ref: ClientRef(receipt.ClientID)}
	}
	return ClientRef(receipt.ClientID), err
}

// ErrHeld reports an add NZBFast acknowledged as a held duplicate.
type ErrHeld struct{ Ref ClientRef }

func (e ErrHeld) Error() string { return "download client held a duplicate" }

// List observes one marker. NZBFast cannot enumerate every item with the
// guarantees absence decisions need, so a listing without a marker is never
// complete.
func (a NZBFastAdapter) List(ctx context.Context, scope ListScope) (Snapshot, error) {
	if scope.Marker == "" {
		return Snapshot{OK: true, Complete: false, At: time.Now()}, nil
	}
	observed, err := a.Transport.Observe(ctx, scope.Marker, string(scope.Ref))
	if err != nil {
		return Snapshot{}, err
	}
	snapshot := Snapshot{OK: true, Complete: true, At: time.Now()}
	if observed.Phase == "submission_unknown" && observed.Detail == "marker_absent" {
		return snapshot, nil
	}
	item := Observation{
		Ref: ClientRef(observed.ClientID), Marker: scope.Marker, Category: a.Category, OutputPath: observed.Storage,
		Tracker:    TrackerUnknown,
		Settlement: &Settlement{Phase: observed.Phase, Detail: observed.Detail, HeldRef: ClientRef(observed.HeldID)},
	}
	switch observed.Phase {
	case "importing":
		item.State, item.Done = StateCompleted, true
	case "failed":
		item.State, item.FailReason = StateFailed, FailOther
		if observed.Detail == nzbfast.DetailEncrypted {
			item.FailReason = FailEncrypted
		}
	case "import_blocked", "submission_unknown", "duplicate_held":
		item.State = StateWarning
	default:
		item.State = StateDownloading
	}
	snapshot.Items = []Observation{item}
	return snapshot, nil
}

// Remove is not offered by this adapter: NZBFast items are found by their
// marker, which a ClientRef does not carry, so the download workflow removes
// them through nzbfast.Client.Remove (DLD-104).
func (a NZBFastAdapter) Remove(context.Context, ClientRef, bool) error { return ErrUnsupported }

func (a NZBFastAdapter) Health(ctx context.Context) error { return a.Transport.CheckVersion(ctx) }
