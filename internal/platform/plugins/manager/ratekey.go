package manager

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/plugins"
	"github.com/gpdl49/bonnyread/internal/platform/plugins/approval"
	"github.com/gpdl49/bonnyread/internal/platform/plugins/bundle"
	"github.com/gpdl49/bonnyread/internal/platform/ratelimit"
)

// RateLimiter is the shared limiter of internal/platform/ratelimit (PLT-126 to
// PLT-132). Each plug-in configuration gets its own global rate key.
type RateLimiter interface {
	Register(ctx context.Context, config ratelimit.KeyConfig) error
	Acquire(ctx context.Context, key, lane string) (ratelimit.Reservation, error)
	Cooldown(ctx context.Context, key string, length time.Duration, reason string) error
}

// Plug-in lanes. Interactive calls keep a reserve of every quota so that
// background work cannot starve them (PLT-130).
const (
	LaneInteractive = ratelimit.LaneInteractive
	LaneBackground  = "background"
	// defaultCooldown applies to a 429 or 503 without a usable Retry-After.
	defaultCooldown = time.Minute
)

type laneKey struct{}

// PluginCallKey lets the lane reach http_do inside a guest call.
func (laneKey) PluginCallKey() {}

// WithLane marks the plug-in calls made with ctx as interactive or
// background. Calls without a lane are background work.
func WithLane(ctx context.Context, lane string) context.Context {
	return context.WithValue(ctx, laneKey{}, lane)
}

func laneOf(ctx context.Context) string {
	if lane, ok := ctx.Value(laneKey{}).(string); ok && (lane == LaneInteractive || lane == LaneBackground) {
		return lane
	}
	return LaneBackground
}

// RateKeyName is the rate key of one plug-in configuration.
func RateKeyName(cfg ConfigRef) string { return "plugin:" + cfg.OwnerType + ":" + cfg.OwnerID }

// RateKey maps the approved manifest's rate and quotas to a rate key. The
// limiter has no burst: rate.rps becomes the spacing. A per-second quota
// tightens the spacing. Week and month quotas are rolling windows of 7 and
// 30 days.
func RateKey(name string, m bundle.Manifest, settings approval.QuotaSettings) (ratelimit.KeyConfig, error) {
	config := ratelimit.KeyConfig{Key: name, Scope: ratelimit.Global}
	spacing := func(perSecond float64) {
		if perSecond <= 0 {
			return
		}
		config.Interval = max(config.Interval, time.Duration(math.Ceil(float64(time.Second)/perSecond)))
	}
	if m.Rate != nil {
		spacing(m.Rate.RPS)
	}
	for _, q := range m.Quotas {
		var limit uint64
		switch {
		case q.Limit != nil:
			limit = *q.Limit
		case q.LimitFromSetting != "":
			limit = settings[q.LimitFromSetting]
		}
		if limit == 0 {
			return ratelimit.KeyConfig{}, fmt.Errorf("quota %q has no approved limit", q.Name)
		}
		quota := ratelimit.Quota{Name: q.Name, Limit: int(min(limit, math.MaxInt32))}
		switch q.Per {
		case "second":
			spacing(float64(limit))
			continue
		case "minute":
			quota.Window = time.Minute
		case "hour":
			quota.Window = time.Hour
		case "day":
			quota.Window = ratelimit.Day
			if q.Reset != nil {
				at, err := time.Parse("15:04", q.Reset.At)
				if err != nil {
					return ratelimit.KeyConfig{}, err
				}
				location, err := time.LoadLocation(q.Reset.TZ)
				if err != nil {
					return ratelimit.KeyConfig{}, err
				}
				quota.Window = 0
				quota.Reset = &ratelimit.DailyReset{At: time.Duration(at.Hour())*time.Hour + time.Duration(at.Minute())*time.Minute, Location: location}
			}
		case "week":
			quota.Window = ratelimit.Week
		case "month":
			quota.Window = ratelimit.Month
		default:
			return ratelimit.KeyConfig{}, fmt.Errorf("quota %q has unsupported period %q", q.Name, q.Per)
		}
		config.Quotas = append(config.Quotas, quota)
	}
	if len(config.Quotas) > 0 {
		config.Lanes = []ratelimit.Lane{{Name: LaneInteractive, Reserve: 0.25}, {Name: LaneBackground}}
	}
	return config, nil
}

// limitedHTTP takes a slot on the configuration's rate key before every
// request, redirect hops included, and starts a cluster-wide cooldown on a
// 429, a 503 or a Retry-After (PLT-131, PLT-147).
type limitedHTTP struct {
	inner   plugins.HTTPDoer
	limiter RateLimiter
	key     string
	lanes   bool
}

// acquire takes one slot in the calling lane.
func (l *limitedHTTP) acquire(ctx context.Context) error {
	lane := LaneBackground
	if l.lanes {
		lane = laneOf(ctx)
	}
	_, err := l.limiter.Acquire(ctx, l.key, lane)
	return err
}

func (l *limitedHTTP) Do(req *http.Request) (*http.Response, error) {
	ctx := req.Context()
	if err := l.acquire(ctx); err != nil {
		return nil, err
	}
	resp, err := l.inner.Do(req)
	if err != nil {
		return nil, err
	}
	if wait, ok := ratelimit.ResponseCooldown(resp, defaultCooldown); ok {
		_ = l.limiter.Cooldown(context.WithoutCancel(ctx), l.key, wait, fmt.Sprintf("upstream %d", resp.StatusCode))
	}
	return resp, nil
}

// solverHTTP sends a GET through the configuration's challenge solver: on a
// challenge it claims the shared clearance, solves through the same egress,
// and replays (PLT-123). The replay takes a rate slot of its own.
type solverHTTP struct {
	solver       *httpx.Solver
	client       *httpx.Client
	beforeReplay func(context.Context) error
}

func (s *solverHTTP) Do(req *http.Request) (*http.Response, error) {
	resp, _, err := s.solver.Do(s.client, req, httpx.IsChallenge, s.beforeReplay)
	return resp, err
}
