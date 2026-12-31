package downloads

import (
	"errors"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"context"
	"strconv"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/searchintent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/searchledger"
)

const (
	RedownloadWindow = 24 * time.Hour
	RedownloadLimit  = 3
)

var (
	ErrTargetSettled    = errors.New("download target cannot be retried")
	ErrTargetInFlight   = errors.New("a download already targets this slot")
	ErrTargetRecurrence = errors.New("the target reached the recurrence limit")
)

// TargetState is what redownload depends on for one (item, slot).
type TargetState struct {
	RecentFailures int
	InFlight       bool
}

// LoadTargetState counts the (item, slot)'s failed Downloads in the
// recurrence window since the user's last acknowledgement (DLD-093; a query
// over Download rows, not a counter) and whether another Download is
// already fetching it.
func LoadTargetState(ctx context.Context, client *ent.Client, target *ent.DownloadTarget, now time.Time) (TargetState, error) {
	since := now.Add(-RedownloadWindow)
	ledger, err := client.SearchLedger.Query().Where(searchledger.ItemIDEQ(target.ItemID),
		searchledger.SlotDefinitionIDEQ(target.SlotDefinitionID)).Only(ctx)
	if err != nil && !ent.IsNotFound(err) {
		return TargetState{}, err
	}
	if ledger != nil && ledger.RecurrenceAckAt != nil && ledger.RecurrenceAckAt.After(since) {
		since = *ledger.RecurrenceAckAt
	}
	recent, err := client.Download.Query().Where(download.PhaseEQ(download.PhaseFailed), download.FailedAtGT(since),
		download.HasTargetsWith(downloadtarget.ItemIDEQ(target.ItemID), downloadtarget.SlotDefinitionIDEQ(target.SlotDefinitionID),
			downloadtarget.OutcomeNEQ(downloadtarget.OutcomeSuperseded))).Count(ctx)
	if err != nil {
		return TargetState{}, err
	}
	InFlight, err := client.DownloadTarget.Query().Where(downloadrow.InFlightTargets(target.ItemSlotID)).Exist(ctx)
	return TargetState{RecentFailures: recent, InFlight: InFlight}, err
}

// RedownloadRefusal is why a target cannot be redownloaded now, or nil.
func RedownloadRefusal(target *ent.DownloadTarget, state TargetState) error {
	phase := target.Edges.Download.Phase
	switch {
	case phase != download.PhaseFailed && phase != download.PhaseAbandoned,
		target.Outcome == downloadtarget.OutcomeImported, target.Outcome == downloadtarget.OutcomeNotWanted,
		target.Outcome == downloadtarget.OutcomeSuperseded:
		return ErrTargetSettled
	case state.InFlight:
		return ErrTargetInFlight
	case state.RecentFailures >= RedownloadLimit:
		return ErrTargetRecurrence
	}
	return nil
}

func RedownloadTarget(ctx context.Context, tx *store.Tx, id int64) (*ent.DownloadTarget, error) {
	return tx.Catalog.DownloadTarget.Query().Where(downloadtarget.IDEQ(id)).WithDownload().
		WithItem(func(query *ent.ItemQuery) { query.Select(item.FieldKind) }).
		WithItemSlot(func(slot *ent.ItemSlotQuery) { slot.WithTitleSlot() }).Only(ctx)
}

func QueueRedownload(ctx context.Context, tx *store.Tx, target *ent.DownloadTarget, now time.Time, user string,
	dispatch func(context.Context, *store.Tx) error) (bool, error) {
	state, err := LoadTargetState(ctx, tx.Catalog, target, now)
	if err != nil {
		return false, err
	}
	if refusal := RedownloadRefusal(target, state); refusal != nil {
		return false, refusal
	}
	var createdBy *string
	if user != "" {
		createdBy = &user
	}
	queued, err := managed.EnqueueSearchIntent(ctx, tx, managed.SearchIntentInput{ItemID: target.ItemID, Slot: target.SlotDefinitionID,
		Lane: searchintent.LaneRedownload, Reason: "user_redownload", CreatedBy: createdBy})
	if err != nil || !queued {
		return false, err
	}
	return true, dispatch(ctx, tx)
}

const TargetUpgradedEvent = "episode_upgraded"

func WithTargetHistory(query *ent.DownloadQuery) {
	query.WithEvents(func(events *ent.DownloadEventQuery) {
		events.Where(downloadevent.TypeEQ(TargetUpgradedEvent)).Select(downloadevent.FieldDownloadID, downloadevent.FieldDetail)
	})
}

// TargetDetail gives the per-slot replacement priority over the Download's
// phase detail, which can still describe work for its other slots.
func TargetDetail(row *ent.DownloadTarget) string {
	if row.Outcome == downloadtarget.OutcomeSuperseded && row.ReplacementTitle != nil {
		return "Replaced by " + *row.ReplacementTitle
	}
	if row.Outcome == downloadtarget.OutcomeImported {
		id := strconv.FormatInt(row.ID, 10)
		for _, event := range row.Edges.Download.Edges.Events {
			if event.Detail != nil && *event.Detail == id {
				return "library_file_upgraded"
			}
		}
	}
	return row.Edges.Download.Detail
}
