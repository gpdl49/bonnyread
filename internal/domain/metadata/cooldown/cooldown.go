// Package cooldown implements metadata.Gate on the shared rate limiter, so
// that a 429, a 503 or a Retry-After from a metadata source pauses that
// source on every node (MET-083, PLT-131).
package cooldown

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/metadata"
	"github.com/gpdl49/bonnyread/internal/platform/ratelimit"
)

// DefaultWait is the cooldown after a 429 or 503 without a usable
// Retry-After.
const DefaultWait = 30 * time.Second

// Key is the shared rate key of a source.
func Key(source metadata.SourceID) string { return "metadata:" + string(source) }

// Gate is the cooldown gate of one source. Its rate key is global, with no
// spacing and no quotas: per-IP spacing stays in the client (MET-080), and
// only the cooldown is shared. On PostgreSQL the cooldown is in the database
// and timed by its clock; SQLite has one node and keeps it in memory.
type Gate struct {
	// Limiter returns the current shared limiter; the app replaces it when
	// the database handle changes (restore).
	Limiter func() *ratelimit.Limiter
	Source  metadata.SourceID
	// Now is the node clock; tests replace it.
	Now func() time.Time
	// OnCooldown, when set, is called after each recorded cooldown.
	OnCooldown func(source metadata.SourceID, wait time.Duration)

	mu         sync.Mutex
	registered *ratelimit.Limiter
}

var _ metadata.Gate = (*Gate)(nil)

func (g *Gate) now() time.Time {
	if g.Now != nil {
		return g.Now()
	}
	return time.Now()
}

// register adds the key to the current limiter on first use. Registration
// keeps a running cooldown.
func (g *Gate) register(ctx context.Context) (*ratelimit.Limiter, error) {
	limiter := g.Limiter()
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.registered == limiter {
		return limiter, nil
	}
	if err := limiter.Register(ctx, ratelimit.KeyConfig{Key: Key(g.Source), Scope: ratelimit.Global}); err != nil {
		return nil, err
	}
	g.registered = limiter
	return limiter, nil
}

// Register adds the key ahead of the first request. Call it at startup, so
// that a request made inside a SQLite write transaction never needs a write
// of its own.
func (g *Gate) Register(ctx context.Context) error {
	_, err := g.register(ctx)
	return err
}

// Admit reports a running cooldown as a *metadata.ThrottledError. A failure
// to read the shared state is returned as is.
func (g *Gate) Admit(ctx context.Context) error {
	limiter, err := g.register(ctx)
	if err != nil {
		return err
	}
	_, err = limiter.Acquire(ctx, Key(g.Source), string(metadata.LaneOf(ctx)))
	if cooling, ok := errors.AsType[*ratelimit.ErrCooldown](err); ok {
		return &metadata.ThrottledError{RetryAfter: max(cooling.Until.Sub(g.now()), time.Second)}
	}
	return err
}

// Throttled records a cooldown. It never shortens a running one. A failure
// is logged: the request that saw the 429 fails either way.
func (g *Gate) Throttled(ctx context.Context, wait time.Duration, reason string) {
	if wait <= 0 {
		wait = DefaultWait
	}
	limiter, err := g.register(ctx)
	if err == nil {
		err = limiter.Cooldown(context.WithoutCancel(ctx), Key(g.Source), wait, reason)
	}
	if err != nil {
		slog.WarnContext(ctx, "could not record a metadata source cooldown", "source", g.Source, "error", err)
		return
	}
	if g.OnCooldown != nil {
		g.OnCooldown(g.Source, wait)
	}
}

// CoolingDown returns how long the source still cools down and why, or zero
// when it does not. The check spends nothing: the key has no spacing and no
// quotas.
func (g *Gate) CoolingDown(ctx context.Context) (time.Duration, string, error) {
	limiter, err := g.register(ctx)
	if err != nil {
		return 0, "", err
	}
	_, err = limiter.Acquire(ctx, Key(g.Source), string(metadata.LaneInteractive))
	if cooling, ok := errors.AsType[*ratelimit.ErrCooldown](err); ok {
		return max(cooling.Until.Sub(g.now()), 0), cooling.Reason, nil
	}
	return 0, "", err
}
