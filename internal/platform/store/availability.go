package store

import "context"

// AvailabilityImpact names members about to change. Slot is empty for a
// catalog change, which can affect requests in any slot.
type AvailabilityImpact struct {
	Slot    string
	ItemIDs []int64
	Seasons []AvailabilitySeason
}

// AvailabilitySeason identifies a catalog membership before or after a write.
// A new season has no ID yet and can only affect whole-series requests.
type AvailabilitySeason struct {
	ID       int64
	SeriesID int64
	Specials bool
}

// BeforeAvailabilityChange lets the request service capture the state before a
// coverage or membership write. A transaction can contain several such writes.
func (tx *Tx) BeforeAvailabilityChange(ctx context.Context, impact AvailabilityImpact) error {
	if tx.availabilityObserver == nil {
		return nil
	}
	return tx.availabilityObserver(ctx, tx, impact)
}

// ObserveRequestAvailability captures each request once, before its first
// affected write. The returned work runs against the final state before commit.
func (tx *Tx) ObserveRequestAvailability(id int64, capture func() (func() error, error)) error {
	if _, exists := tx.availabilityObserved[id]; exists {
		return nil
	}
	finish, err := capture()
	if err != nil {
		return err
	}
	if tx.availabilityObserved == nil {
		tx.availabilityObserved = make(map[int64]struct{})
	}
	tx.availabilityObserved[id] = struct{}{}
	tx.availabilityChecks = append(tx.availabilityChecks, finish)
	return nil
}
