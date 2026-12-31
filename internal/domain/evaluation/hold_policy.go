package evaluation

import (
	"context"
	"time"
)

type holdPolicyChangeKey struct{}

type holdPolicyChange struct {
	generation  int
	committedAt time.Time
}

func WithHoldPolicyChange(ctx context.Context, generation int, committedAt time.Time) context.Context {
	return context.WithValue(ctx, holdPolicyChangeKey{}, holdPolicyChange{generation, committedAt})
}

// HoldPolicySchedule gives all batches of an edit the same resolve job
// identity. Ordinary wake-ups continue to use the requested due time.
func HoldPolicySchedule(ctx context.Context, due time.Time) (int, time.Time) {
	change, ok := ctx.Value(holdPolicyChangeKey{}).(holdPolicyChange)
	if !ok {
		return 0, due
	}
	return change.generation, change.committedAt
}
