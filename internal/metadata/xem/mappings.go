package xem

import "slices"

// Numbering holds season, episode and absolute numbers in one scheme.
// Season zero denotes specials. Absolute zero means no absolute number.
type Numbering struct {
	Season   int
	Episode  int
	Absolute int
}

// Mapping keeps TVDB and scene numbering separate. A scene episode of zero
// denotes an absolute-only link.
type Mapping struct {
	Canonical Numbering
	Scene     Numbering
}

// Mappings holds a series' episode links in the order returned by TheXEM.
// Multiple links can share a canonical or scene episode.
type Mappings []Mapping

// ReleaseNumbers returns the numbering to use for parsing and search. It
// looks up links by canonical season and episode. Each link takes precedence
// wherever it supplies a number, with the caller's canonical numbering as
// fallback. The caller's canonical value remains suitable for file naming.
func (m Mappings) ReleaseNumbers(canonical Numbering) []Numbering {
	var numbers []Numbering
	for _, link := range m {
		if link.Canonical.Season != canonical.Season || link.Canonical.Episode != canonical.Episode {
			continue
		}
		number := link.Scene
		if number.Episode == 0 {
			number.Season, number.Episode = canonical.Season, canonical.Episode
		}
		if number.Absolute == 0 {
			number.Absolute = canonical.Absolute
		}
		if !slices.Contains(numbers, number) {
			numbers = append(numbers, number)
		}
	}
	if len(numbers) == 0 {
		return []Numbering{canonical}
	}
	return numbers
}
