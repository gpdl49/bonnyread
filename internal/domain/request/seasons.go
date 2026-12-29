package request

import (
	"errors"
	"fmt"
	"slices"
)

// ErrNoSeasons means that the catalog holds no season to charge for, so a
// whole-series request cannot be accounted.
var ErrNoSeasons = errors.New("request covers no known seasons")

// Season is a catalog season. Number 0 holds the specials.
type Season struct {
	ID         int64
	Number     int
	Tombstoned bool
}

// SeasonSet is what one TV request covers in its series.
type SeasonSet struct {
	whole           bool
	includeSpecials bool
	seasons         []Season
}

// NewSeasonSet resolves a scope against all catalog seasons of its series. No
// requested IDs means the whole series: every season the catalog still lists,
// with season 0 only if includeSpecials is set. Seasons named explicitly are
// taken as they are, including season 0.
func NewSeasonSet(catalog []Season, requested []int64, includeSpecials bool) (SeasonSet, error) {
	set := SeasonSet{whole: len(requested) == 0, includeSpecials: includeSpecials}
	if set.whole {
		for _, season := range catalog {
			if !season.Tombstoned && set.covers(season) {
				set.seasons = append(set.seasons, season)
			}
		}
		return set, nil
	}
	for _, id := range requested {
		at := slices.IndexFunc(catalog, func(s Season) bool { return s.ID == id })
		if at < 0 {
			return SeasonSet{}, fmt.Errorf("season %d is outside the requested series", id)
		}
		if !slices.Contains(set.seasons, catalog[at]) {
			set.seasons = append(set.seasons, catalog[at])
		}
	}
	return set, nil
}

func (s SeasonSet) covers(season Season) bool {
	if s.whole {
		return season.Number != 0 || s.includeSpecials
	}
	return slices.ContainsFunc(s.seasons, func(own Season) bool { return own.ID == season.ID })
}

// Units is the number of requested seasons (DOM-070).
func (s SeasonSet) Units() (int64, error) {
	if len(s.seasons) == 0 {
		return 0, ErrNoSeasons
	}
	return int64(len(s.seasons)), nil
}

// Overlaps reports whether both sets cover a common season. A whole-series set
// also covers seasons the catalog added after it was requested.
func (s SeasonSet) Overlaps(other SeasonSet) bool {
	if s.whole && other.whole {
		return true
	}
	if s.whole {
		s, other = other, s
	}
	return slices.ContainsFunc(s.seasons, other.covers)
}

// OverlapError lists, in ascending order, the requester's pending or approved
// requests that already cover part of a refused TV request.
type OverlapError struct{ RequestIDs []int64 }

func (e *OverlapError) Error() string {
	return fmt.Sprintf("overlaps existing requests %v", e.RequestIDs)
}
