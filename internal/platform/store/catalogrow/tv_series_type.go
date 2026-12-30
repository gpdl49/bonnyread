package catalogrow

import "github.com/gpdl49/bonnyread/internal/platform/store/ent/title"

// NewTVTitleSeriesType is the series type of a new Title: the user's explicit
// choice, else standard. A suggestion alone never selects daily or anime.
func NewTVTitleSeriesType(choice *title.SeriesType) title.SeriesType {
	if choice != nil {
		return *choice
	}
	return title.SeriesTypeStandard
}
