package tv

import (
	"context"
	"errors"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/episodeinfo"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
)

// Daily series are searched, matched and imported by EpisodeInfo.air_date: the
// local calendar date of first broadcast as the structure authority publishes
// it (DOM-014, IMP-098). Item.release_at is a UTC instant, and its date can be
// a day later than the date in scene names, so it is never used here.
//
// This slice supports only titles already classified as daily. One daily
// episode is one air date: an episode is refused if another episode of the
// series, special or not, shares its air date, because a release name alone
// cannot tell them apart (EVL-022). Parts and multi-episode releases are not
// supported.

var ErrDailyAmbiguous = errors.New("another episode of this series has the same air date")

// dailyAirDate returns the episode's valid local air date.
func dailyAirDate(info *ent.EpisodeInfo) (string, bool) {
	if info == nil || info.AirDate == nil {
		return "", false
	}
	if _, err := time.Parse(time.DateOnly, *info.AirDate); err != nil {
		return "", false
	}
	return *info.AirDate, true
}

func slotDaily(slot *ent.ItemSlot) bool {
	return valueOf(slot.Edges.TitleSlot.Edges.Title.SeriesType) == title.SeriesTypeDaily
}

// episodeCriteria describes the slot's episode for search and evaluation.
func episodeCriteria(slot *ent.ItemSlot, seriesTitle string, tvdbID int64) acquisition.TVEpisode {
	info := slot.Edges.Item.Edges.EpisodeInfo
	criteria := acquisition.TVEpisode{Title: seriesTitle, TVDBID: tvdbID, Season: info.SeasonNumber, Episode: info.EpisodeNumber}
	if slotDaily(slot) {
		criteria.Daily = true
		criteria.AirDate, _ = dailyAirDate(info)
	}
	return criteria
}

// checkDailyIdentity refuses a daily episode whose air date does not
// identify it uniquely within its series. Standard episodes always pass.
func checkDailyIdentity(ctx context.Context, catalog *ent.Client, slot *ent.ItemSlot) error {
	if !slotDaily(slot) {
		return nil
	}
	return CheckAirDateUnique(ctx, catalog, valueOf(slot.Edges.TitleSlot.Edges.Title.EntityID), slot.Edges.Item.Edges.EpisodeInfo)
}

func CheckAirDateUnique(ctx context.Context, catalog *ent.Client, seriesID int64, info *ent.EpisodeInfo) error {
	airDate, ok := dailyAirDate(info)
	if !ok {
		return ErrDailyAmbiguous
	}
	others, err := catalog.EpisodeInfo.Query().Where(episodeinfo.AirDateEQ(airDate), episodeinfo.IDNEQ(info.ID),
		episodeinfo.HasSeasonWith(entity.ParentIDEQ(seriesID))).Exist(ctx)
	if err != nil {
		return err
	}
	if others {
		return ErrDailyAmbiguous
	}
	return nil
}
