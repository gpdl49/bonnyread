package evaluate

import "math"

const FreeSpace Code = "FreeSpace"

// Space describes a filesystem sample taken by the caller. A nil Available
// means the provider did not supply a reading.
type Space struct {
	Location  string
	Available *int64
}

// SpaceShortfall computes the capacity required to write the payload while
// retaining the configured reserve, with saturating arithmetic.
func SpaceShortfall(space Space, size, reserve int64) (bool, int64) {
	reserve = max(reserve, 0)
	required := reserve + min(max(size, 0), math.MaxInt64-reserve)
	return space.Available != nil && *space.Available < required, required
}

func (r *run) spaceGate(spaces []Space, size, reserve int64) {
	for _, space := range spaces {
		short, required := SpaceShortfall(space, size, reserve)
		params := map[string]any{"location": space.Location, "requiredBytes": required}
		if space.Available == nil {
			r.add(StageProfile, FreeSpace, UnknownState, params)
			continue
		}
		params["availableBytes"] = *space.Available
		r.check(StageProfile, FreeSpace, short, params)
	}
}
