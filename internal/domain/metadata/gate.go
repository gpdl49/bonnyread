package metadata

import (
	"context"
	"time"
)

// Lane is the traffic class of an outbound metadata call (MET-082).
type Lane string

const (
	LaneInteractive Lane = "interactive"
	LaneAdd         Lane = "add"
	LaneChange      Lane = "change"
	LaneImport      Lane = "import"
	LaneRefresh     Lane = "refresh"
)

type laneKey struct{}

// WithLane marks the calls made with ctx as belonging to lane.
func WithLane(ctx context.Context, lane Lane) context.Context {
	return context.WithValue(ctx, laneKey{}, lane)
}

// LaneOf returns the lane of ctx, interactive when none was set.
func LaneOf(ctx context.Context) Lane {
	if lane, ok := ctx.Value(laneKey{}).(Lane); ok && lane != "" {
		return lane
	}
	return LaneInteractive
}

// Gate admits a source client's requests and records the source's
// cooldowns (MET-078, MET-083). Every node of a cluster observes a cooldown
// that any node records.
type Gate interface {
	// Admit returns a *ThrottledError, without contacting the source, while
	// the source cools down.
	Admit(ctx context.Context) error
	// Throttled starts or extends the source's cooldown after a 429 or 503
	// response or a Retry-After header. A zero wait uses the gate's default.
	Throttled(ctx context.Context, wait time.Duration, reason string)
}
