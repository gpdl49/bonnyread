package catalog

import (
	"context"
	"strconv"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexersearch"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pendinggrab"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/seriesinfo"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/tvsearch"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// A series type suggestion is catalog metadata (DOM-016). It is shown to the
// user and is never applied to a Title without an explicit choice (MET-021):
// a Title created without one is standard, whatever the suggestion says.
// Refresh updates the suggestion and never touches Title.series_type, so a
// user's choice survives refresh and no existing file is renamed by it.

// TVSeriesTypeSuggestion is a suggested series type and the origin of a seeded
// suggestion (MET-031). Origin is nil for the standard fallback.
type TVSeriesTypeSuggestion struct {
	Type   seriesinfo.SuggestedSeriesType
	Origin *seriesinfo.SuggestedSeriesTypeOrigin
}

const (
	dailyHeuristicMinEpisodes = 100 // A daily season has more than this many episodes.
	dailyHeuristicFirstYear   = 1900
	dailyHeuristicLastYear    = 2199
)

// SuggestTVSeriesType applies the daily heuristic of MET-031 to a series'
// canonical (default order) seasons. It suggests daily when every regular
// season is numbered by year and at least one of them has more than 100
// episodes. A season is numbered by year when its number is a plausible year
// and, if any of its episodes is dated, equals the year of its first dated
// episode. Specials are ignored. Anything else is standard.
func SuggestTVSeriesType(seasons []model.TVCatalogSeason) TVSeriesTypeSuggestion {
	standard := TVSeriesTypeSuggestion{Type: seriesinfo.SuggestedSeriesTypeStandard}
	regular, large := 0, false
	for _, season := range seasons {
		if season.Number <= 0 {
			continue
		}
		regular++
		if season.Number < dailyHeuristicFirstYear || season.Number > dailyHeuristicLastYear {
			return standard
		}
		if year, ok := firstAiredYear(season.Episodes); ok && year != season.Number {
			return standard
		}
		large = large || len(season.Episodes) > dailyHeuristicMinEpisodes
	}
	if regular == 0 || !large {
		return standard
	}
	origin := seriesinfo.SuggestedSeriesTypeOriginDailyHeuristic
	return TVSeriesTypeSuggestion{Type: seriesinfo.SuggestedSeriesTypeDaily, Origin: &origin}
}

// firstAiredYear returns the year of the earliest valid air date.
func firstAiredYear(episodes []model.TVCatalogEpisode) (int, bool) {
	first := ""
	for _, episode := range episodes {
		if episode.AirDate == nil || len(*episode.AirDate) != len("2006-01-02") {
			continue
		}
		if first == "" || *episode.AirDate < first {
			first = *episode.AirDate
		}
	}
	if first == "" {
		return 0, false
	}
	year, err := strconv.Atoi(first[:4])
	return year, err == nil
}

// refreshableTVSuggestion reports whether refresh may replace the stored suggestion: it
// is the standard fallback or was seeded by the heuristic. A suggestion from
// another origin is kept.
func refreshableTVSuggestion(info *ent.SeriesInfo) bool {
	if info.SuggestedSeriesTypeOrigin == nil {
		return info.SuggestedSeriesType == seriesinfo.SuggestedSeriesTypeStandard
	}
	return *info.SuggestedSeriesTypeOrigin == seriesinfo.SuggestedSeriesTypeOriginDailyHeuristic
}

func (suggestion TVSeriesTypeSuggestion) stored(info *ent.SeriesInfo) bool {
	return info.SuggestedSeriesType == suggestion.Type && equalPtr(info.SuggestedSeriesTypeOrigin, suggestion.Origin)
}

// SetTVSeriesType stores the user's series type choice on the series' TV
// Title, creating the Title if the series has none (DOM-016, MET-021). It
// clears acquisition state tied to the old numbering mode without moving files.
// changed reports whether the stored type differs from before.
func SetTVSeriesType(ctx context.Context, tx *store.Tx, seriesID int64, choice title.SeriesType) (changed bool, err error) {
	catalog := tx.Catalog
	if _, err := catalog.SeriesInfo.Query().Where(seriesinfo.IDEQ(seriesID),
		seriesinfo.HasEntityWith(entity.KindEQ(entity.KindSeries))).OnlyID(ctx); err != nil {
		return false, err
	}
	libraryTitle, err := catalog.Title.Query().Where(title.EntityIDEQ(seriesID), title.MediaKindEQ(title.MediaKindTv)).Only(ctx)
	if ent.IsNotFound(err) {
		// Choosing a series type adds the series by hand, without a slot yet:
		// its Intent uses the default TV request slot (DOM-052).
		created, err := catalog.Title.Create().SetKind(title.KindSeries).SetMediaKind(title.MediaKindTv).
			SetEntityID(seriesID).SetSeriesType(catalogrow.NewTVTitleSeriesType(&choice)).Save(ctx)
		if err == nil {
			_, err = catalogrow.EnsureTitleIntent(ctx, tx.Catalog, created, model.OriginManual, "", "")
		}
		return choice != title.SeriesTypeStandard, err
	}
	if err != nil {
		return false, err
	}
	if libraryTitle.SeriesType != nil && *libraryTitle.SeriesType == choice {
		return false, nil
	}
	placements, err := catalog.TitleSlot.Query().Where(titleslot.TitleIDEQ(libraryTitle.ID)).IDs(ctx)
	if err != nil {
		return false, err
	}
	slots, err := catalog.ItemSlot.Query().Where(itemslot.TitleSlotIDIn(placements...)).IDs(ctx)
	if err != nil {
		return false, err
	}
	if err := downloadrow.LockItemSlots(ctx, catalog, slots...); err != nil {
		return false, err
	}
	if err := libraryTitle.Update().SetSeriesType(choice).Exec(ctx); err != nil {
		return false, err
	}
	if _, err := catalog.PendingGrab.Delete().Where(pendinggrab.TitleSlotIDIn(placements...)).Exec(ctx); err != nil {
		return false, err
	}
	searches, err := catalog.TVSearch.Query().Where(tvsearch.ItemSlotIDIn(slots...)).IDs(ctx)
	if err != nil {
		return false, err
	}
	for _, id := range searches {
		if err := managed.SearchCompleted(ctx, tx, id, "series_type_changed"); err != nil {
			return false, err
		}
	}
	if _, err := catalog.IndexerSearch.Delete().Where(indexersearch.SearchIDIn(searches...)).Exec(ctx); err != nil {
		return false, err
	}
	_, err = catalog.TVSearch.Delete().Where(tvsearch.ItemSlotIDIn(slots...)).Exec(ctx)
	return true, err
}
