package evaluate

import "github.com/gpdl49/bonnyread/internal/domain/evaluation/quality"

const (
	SizeOutOfRange Code = "SizeOutOfRange"
	UnknownRuntime Code = "UnknownRuntime"

	sizeUnit = 1_000_000 // bytes per MB
)

// SizeDefinition is the video allowance for one quality in MB per minute.
// A nil maximum means unlimited. A preferred value of zero disables preference.
type SizeDefinition struct {
	Min, Preferred float64
	Max            *float64
}

// DefaultSizeDefinition returns local defaults by quality and resolution.
func DefaultSizeDefinition(q quality.Quality) SizeDefinition {
	var maxRate float64
	switch {
	case q.Modifier == "brdisk", q.Modifier == "remux", q.Modifier == "rawhd":
		maxRate = 1400
	case q.Resolution >= 2160:
		maxRate = 800
	case q.Resolution >= 1080:
		maxRate = 400
	case q.Resolution >= 720:
		maxRate = 250
	default:
		maxRate = 150
	}
	return SizeDefinition{Max: &maxRate}
}

// sizeGate checks size against runtimeMinutes, the runtime of every
// episode or movie the release covers.
func (c *Compiled) sizeGate(r *run, size int64, definitions map[string]SizeDefinition, runtimeMinutes int, id string) float64 {
	if size <= 0 {
		r.add(StageProfile, SizeUnknown, UnknownState, nil)
		return 0
	}
	def, ok := definitions[id]
	if !ok {
		return 0
	}
	if runtimeMinutes <= 0 {
		r.add(StageProfile, UnknownRuntime, Fail, map[string]any{"quality": id})
		return 0
	}
	scale := float64(runtimeMinutes) * sizeUnit
	rate := float64(size) / scale
	params := map[string]any{"quality": id, "sizeBytes": size, "runtimeMinutes": runtimeMinutes,
		"mbPerMinute": rate, "minMbPerMinute": def.Min}
	if def.Max != nil {
		params["maxMbPerMinute"] = *def.Max
	}
	outside := rate < def.Min || def.Max != nil && rate > *def.Max
	r.check(StageProfile, SizeOutOfRange, outside, params)
	return def.Preferred * scale
}
