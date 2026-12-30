package releaseparser

import "errors"

var (
	ErrSharedTVAirDate      = errors.New("more than one episode has this air date; the release needs a part or a season and episode number")
	ErrMissingTVAirDatePart = errors.New("no episode corresponds to this air date and part")
)

// TVEpisodeNumber is an episode's canonical TVDB coordinate.
type TVEpisodeNumber struct {
	Season, Episode int
}

// ResolveTVAirDatePart selects a one-based part from episodes on the same
// local date, ordered by canonical season and episode. A part can resolve
// several episodes within one season only if their numbers are distinct.
func ResolveTVAirDatePart(episodes []TVEpisodeNumber, part int) (int, error) {
	if len(episodes) == 0 || part < 0 || part > len(episodes) {
		return 0, ErrMissingTVAirDatePart
	}
	if len(episodes) == 1 {
		return 0, nil
	}
	if part != 0 {
		for i := 1; i < len(episodes); i++ {
			if episodes[i].Season != episodes[0].Season || episodes[i].Episode <= episodes[i-1].Episode {
				return 0, ErrSharedTVAirDate
			}
		}
		return part - 1, nil
	}
	return 0, ErrSharedTVAirDate
}
