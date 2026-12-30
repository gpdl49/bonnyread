package policy

import (
	"time"

	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
)

// Clocks are a download's condition clocks in seconds accumulated while
// bonnyread could observe the condition (05-downloads Concepts).
type Clocks struct {
	NoProgress   int64 `json:"noProgress"`
	ProgressMark int64 `json:"progressMark"`
	Metadata     int64 `json:"metadata"`
	Slow         int64 `json:"slow"`
	SlowETA      int64 `json:"slowEta"`
	Unregistered int64 `json:"unregistered"`
	NoSeeders    int64 `json:"noSeeders"`
	// Speed is the download-rate window behind slow_speed.
	Speed SpeedWindow `json:"speed"`
}

// Value returns the clock that drives a condition, or -1 for conditions
// timed from wall-clock instants (max_age, import_blocked, extract_failed).
func (c Clocks) Value(condition Condition) int64 {
	switch condition {
	case NoProgress:
		return c.NoProgress
	case Metadata:
		return c.Metadata
	case SlowSpeed:
		return c.Slow
	case SlowETA:
		return c.SlowETA
	case Unregistered:
		return c.Unregistered
	case NoSeeders:
		return c.NoSeeders
	default:
		return -1
	}
}

// Health is the DLD-053 gate: either flag sets Δ = 0.
type Health struct {
	NetworkDegraded bool
	ClientDegraded  bool
	ResumeAt        time.Time
}

// Degraded reports whether clocks must not advance.
func (h Health) Degraded() bool { return h.NetworkDegraded || h.ClientDegraded }

// Step is one observation applied to the clocks.
type Step struct {
	Obs  dlclient.Observation
	Caps dlclient.Caps
	// Elapsed is now − observed_at; it is capped at twice Poll so that
	// outage gaps never count (DLD-051).
	Elapsed time.Duration
	Poll    time.Duration
	Health  Health
}

// Delta is Δ of DLD-051.
func (s Step) Delta() int64 {
	if s.Health.Degraded() || s.Elapsed <= 0 {
		return 0
	}
	elapsed := min(s.Elapsed, 2*s.Poll)
	seconds := int64(elapsed / time.Second)
	if elapsed%time.Second >= time.Second/2 {
		seconds++
	}
	return seconds
}

// frozen reports a paused, client-queued or checking item: its clocks
// neither increment nor reset (DLD-051).
func frozen(state dlclient.State) bool {
	switch state {
	case dlclient.StatePaused, dlclient.StateQueued, dlclient.StateChecking, dlclient.StateStopped:
		return true
	default:
		return false
	}
}

// Advance applies one observation of a downloading item to the clocks
// (DLD-051, DLD-052). "Stalled" is the no_progress condition over observed
// bytes, identically for every client; the client state only decides
// whether a clock runs.
func Advance(c Clocks, step Step, sel Selection) Clocks {
	obs := step.Obs
	if step.Health.Degraded() {
		return c
	}
	if obs.Downloaded < c.ProgressMark {
		// A recheck or re-add lowered the counter. Re-base without credit.
		c.ProgressMark = obs.Downloaded
	}
	if frozen(obs.State) {
		return c
	}
	delta := step.Delta()
	if obs.Active() {
		if obs.Downloaded-c.ProgressMark >= sel.MinProgress() {
			c.NoProgress, c.ProgressMark = 0, obs.Downloaded
		} else {
			c.NoProgress += delta
		}
		if obs.State == dlclient.StateMetadata {
			c.Metadata += delta
		} else {
			c.Metadata = 0
		}
		slow := sel[SlowSpeed]
		window := slow.Params.WindowSeconds
		if window <= 0 {
			window = DefaultSpeedWindow
		}
		c.Speed = c.Speed.Add(delta, obs.DownRate, window)
		ignore := slow.Params.IgnoreWhenAltSpeed && obs.AltSpeedActive
		if slow.Params.MinSpeed > 0 && !ignore && c.Speed.Full(window) && c.Speed.Mean() < slow.Params.MinSpeed {
			c.Slow += delta
		} else {
			c.Slow = 0
		}
		if maxETA := sel[SlowETA].Params.MaxETA; maxETA > 0 && int64(obs.ETA/time.Second) > maxETA {
			c.SlowETA += delta
		} else {
			c.SlowETA = 0
		}
	}
	if step.Caps.TrackerStatus && obs.Tracker == dlclient.TrackerUnregistered {
		c.Unregistered += delta
	} else {
		c.Unregistered = 0
	}
	if step.Caps.SwarmCounts && obs.Seeders == 0 {
		c.NoSeeders += delta
	} else {
		c.NoSeeders = 0
	}
	return c
}

// DefaultSpeedWindow is the slow_speed averaging window when a policy names
// none (seconds).
const DefaultSpeedWindow int64 = 600

// speedBuckets bounds the stored window: samples merge into this many
// buckets so the persisted row stays small at a 2 s poll.
const speedBuckets = 16

// SpeedWindow is a bounded history of (seconds, bytes) buckets, newest
// last, from which the mean download rate over the window is computed.
type SpeedWindow struct {
	Buckets []SpeedBucket `json:"buckets,omitempty"`
}

// SpeedBucket is seconds of observation and the bytes transferred in them.
type SpeedBucket struct {
	Seconds int64 `json:"s"`
	Bytes   int64 `json:"b"`
}

// Add records delta seconds at rate bytes/s and drops history older than
// window seconds.
func (w SpeedWindow) Add(delta, rate, window int64) SpeedWindow {
	if delta <= 0 {
		return w
	}
	if rate < 0 {
		rate = 0
	}
	width := max(window/speedBuckets, 1)
	buckets := append([]SpeedBucket(nil), w.Buckets...)
	if n := len(buckets); n > 0 && buckets[n-1].Seconds < width {
		buckets[n-1].Seconds += delta
		buckets[n-1].Bytes += rate * delta
	} else {
		buckets = append(buckets, SpeedBucket{Seconds: delta, Bytes: rate * delta})
	}
	var total int64
	for i := len(buckets) - 1; i >= 0; i-- {
		total += buckets[i].Seconds
		if total-buckets[i].Seconds >= window {
			buckets = buckets[i+1:]
			break
		}
	}
	return SpeedWindow{Buckets: buckets}
}

// Seconds is the observed time in the window.
func (w SpeedWindow) Seconds() int64 {
	var total int64
	for _, b := range w.Buckets {
		total += b.Seconds
	}
	return total
}

// Full reports whether the window covers at least window seconds, so a
// fresh download is not slow before it had time to ramp up.
func (w SpeedWindow) Full(window int64) bool { return w.Seconds() >= window }

// Mean is the mean rate over the window in bytes per second.
func (w SpeedWindow) Mean() int64 {
	var seconds, bytes int64
	for _, b := range w.Buckets {
		seconds += b.Seconds
		bytes += b.Bytes
	}
	if seconds == 0 {
		return 0
	}
	return bytes / seconds
}

// ObservationElapsed starts no earlier than recovery. A gap longer than two
// polls cannot be attributed to a continuous observation, even on the first
// observation after waking up or moving to another worker.
func (h Health) ObservationElapsed(now time.Time, observed *time.Time, poll time.Duration) time.Duration {
	if h.Degraded() || observed == nil {
		return 0
	}
	if now.Sub(*observed) > 2*poll {
		return 0
	}
	start := *observed
	if h.ResumeAt.After(start) {
		start = h.ResumeAt
	}
	return max(now.Sub(start), 0)
}
