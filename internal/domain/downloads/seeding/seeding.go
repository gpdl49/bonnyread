// Package seeding holds the pure rules of the torrent seeding lifecycle:
// seed obligations (DLD-011, DLD-098, DLD-099) and the no-progress clock
// (DLD-051, DLD-052). It performs no I/O.
package seeding

import (
	"math"
	"strconv"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// MinProgressBytes is the smallest growth that resets the no-progress clock
// (DLD-059 default).
const MinProgressBytes = 50 << 20

// Defaults are the client's obligation used when the indexer advertises
// none.
type Defaults struct {
	Mode       string
	MinRatio   float64
	MinSeconds int64
}

// PolicyFromAttributes reads Torznab or Cardigann minimumratio and
// minimumseedtime (seconds). Invalid or negative values are ignored.
func PolicyFromAttributes(attributes map[string]string) *model.SeedPolicy {
	var policy model.SeedPolicy
	if ratio, err := strconv.ParseFloat(attributes["minimumratio"], 64); err == nil && ratio >= 0 && !math.IsInf(ratio, 0) && !math.IsNaN(ratio) {
		policy.MinRatio = &ratio
	}
	if seconds, err := strconv.ParseInt(attributes["minimumseedtime"], 10, 64); err == nil && seconds >= 0 {
		policy.MinSeconds = &seconds
	}
	if seconds, err := strconv.ParseInt(attributes["minimumseedtimepack"], 10, 64); err == nil && seconds >= 0 {
		policy.PackMinSeconds = &seconds
	}
	if private, err := strconv.ParseBool(attributes["private"]); err == nil {
		policy.Private = &private
	}
	if policy.MinRatio == nil && policy.MinSeconds == nil && policy.PackMinSeconds == nil && policy.Private == nil {
		return nil
	}
	return &policy
}

// Capture builds the obligation stored on a Download at grab (DLD-011).
// Each advertised indexer value replaces the matching default.
func Capture(policy *model.SeedPolicy, defaults Defaults) model.SeedObligation {
	mode := defaults.Mode
	if !ValidMode(mode) {
		mode = model.SeedRatioOrTime
	}
	obligation := model.SeedObligation{Mode: mode, MinRatio: max(defaults.MinRatio, 0), MinSeconds: max(defaults.MinSeconds, 0), Source: "default"}
	if policy != nil {
		if policy.MinRatio != nil {
			obligation.MinRatio, obligation.Source = *policy.MinRatio, "indexer"
		}
		if policy.MinSeconds != nil {
			obligation.MinSeconds, obligation.Source = *policy.MinSeconds, "indexer"
		}
		if policy.PackMinSeconds != nil {
			obligation.PackMinSeconds, obligation.Source = *policy.PackMinSeconds, "indexer"
		}
	}
	return obligation
}

func ValidMode(mode string) bool {
	return mode == model.SeedRatioOrTime || mode == model.SeedRatioAndTime || mode == model.SeedTimeOnly
}

// Met reports whether the obligation is satisfied (DLD-099). A zero
// component does not apply. With no applicable component the obligation is
// met at once.
func Met(o model.SeedObligation, ratio float64, seconds int64) bool {
	ratioSet, timeSet := o.MinRatio > 0, o.MinSeconds > 0
	ratioMet, timeMet := ratio >= o.MinRatio, seconds >= o.MinSeconds
	switch o.Mode {
	case model.SeedTimeOnly:
		return !timeSet || timeMet
	case model.SeedRatioAndTime:
		return (!ratioSet || ratioMet) && (!timeSet || timeMet)
	default:
		if !ratioSet && !timeSet {
			return true
		}
		return (ratioSet && ratioMet) || (timeSet && timeMet)
	}
}

// Remaining is what is left of an obligation, for display.
type Remaining struct {
	Ratio   float64
	Seconds int64
}

func Remain(o model.SeedObligation, ratio float64, seconds int64) Remaining {
	if Met(o, ratio, seconds) {
		return Remaining{}
	}
	left := Remaining{Seconds: max(o.MinSeconds-seconds, 0)}
	if o.Mode != model.SeedTimeOnly {
		left.Ratio = math.Max(o.MinRatio-ratio, 0)
	}
	return left
}

// Clock is the persisted no-progress clock of one download.
type Clock struct {
	NoProgressSeconds int64
	MarkBytes         int64
}

// Advance applies one observation to the clock (DLD-051). elapsed is the
// time since the previous observation, capped at twice the poll interval
// so that outages never count. Inactive (paused, queued, checking)
// torrents freeze the clock.
func Advance(clock Clock, active bool, downloaded int64, elapsed, poll time.Duration) Clock {
	if elapsed < 0 {
		elapsed = 0
	}
	elapsed = min(elapsed, 2*poll)
	if downloaded < clock.MarkBytes {
		// A recheck or re-add lowered the counter. Re-base without credit.
		clock.MarkBytes = downloaded
	}
	if !active {
		return clock
	}
	if downloaded-clock.MarkBytes >= MinProgressBytes {
		return Clock{MarkBytes: downloaded}
	}
	clock.NoProgressSeconds += int64(elapsed / time.Second)
	if rest := elapsed % time.Second; rest >= time.Second/2 {
		clock.NoProgressSeconds++
	}
	return clock
}
