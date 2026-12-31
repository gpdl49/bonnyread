package library

import (
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/seriesinfo"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
)

type TVSeries struct {
	Entity  *ent.Entity
	TVDBID  string
	TitleID int64
}

type TVSeriesDetails struct {
	Series               TVSeries
	MonitoringConfigured bool
	Seasons              []TVSeason
	SeriesType           TVSeriesTypeState
}

type TVSeriesTypeState struct {
	Selected         title.SeriesType
	Suggested        seriesinfo.SuggestedSeriesType
	SuggestionOrigin *seriesinfo.SuggestedSeriesTypeOrigin
}

type TVSeason struct {
	ID       string
	Number   int
	Title    string
	Episodes []TVEpisode
}

type TVEpisode struct {
	ID             string
	Title          string
	Number         int
	AbsoluteNumber *int
	AirDate        *string
	ReleaseAt      *time.Time
	Monitored      bool
	SearchHold     bool
	ItemSlotID     *int64
	FileIDs        []int64
	Coverage       *itemslot.Coverage
	Wanted         bool
}
