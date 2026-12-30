package tvassemble

import (
	"github.com/gpdl49/bonnyread/internal/platform/store/model"

	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/gpdl49/bonnyread/internal/domain/metadata"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

// Ingest adds a TVDB snapshot to the catalog; using the caller's catalogue writer. The
// catalog has no column for FirstAired, OriginalCountry, Overviews or
// TranslationLanguages. Aliases and Names are not stored yet.
func Ingest(ctx context.Context, snapshot Snapshot, apply func(context.Context, model.TVCatalogSeries) (*ent.Entity, bool, error)) (series *ent.Entity, created bool, err error) {
	input, err := catalogSeries(snapshot)
	if err != nil {
		return nil, false, err
	}
	return apply(ctx, input)
}

func catalogSeries(snapshot Snapshot) (model.TVCatalogSeries, error) {
	fail := func(err error) (model.TVCatalogSeries, error) { return model.TVCatalogSeries{}, err }
	id, err := tvdbID(snapshot.Series.Ref, metadata.Series)
	if err != nil {
		return fail(err)
	}
	if snapshot.Series.Airing == nil {
		return fail(errors.New("TVDB snapshot has no airing schedule"))
	}
	series := model.TVCatalogSeries{
		TVDBID: id, IMDbID: snapshot.Series.IMDbID, Title: snapshot.Series.Name, Year: snapshot.Series.Year,
		OriginalLanguage: snapshot.Series.OriginalLanguage, Airing: *snapshot.Series.Airing,
	}
	for _, season := range snapshot.Seasons {
		id, err := tvdbID(season.Ref, metadata.Season)
		if err != nil {
			return fail(err)
		}
		row := model.TVCatalogSeason{TVDBID: id, Number: season.Number, Title: season.Name}
		for _, episode := range season.Episodes {
			id, err := tvdbID(episode.Ref, metadata.Episode)
			if err != nil {
				return fail(err)
			}
			if episode.SeasonNumber != season.Number {
				return fail(fmt.Errorf("TVDB episode %d is listed under the wrong season", id))
			}
			input := model.TVCatalogEpisode{
				TVDBID: id, Title: episode.Name, Number: episode.EpisodeNumber,
				AbsoluteNumber: episode.AbsoluteNumber, AirDate: episode.AirDate, RuntimeMin: episode.RuntimeMin,
			}
			if place := episode.Placement; place != nil {
				input.AiredBeforeSeason, input.AiredBeforeEpisode, input.AiredAfterSeason = place.BeforeSeason, place.BeforeEpisode, place.AfterSeason
			}
			row.Episodes = append(row.Episodes, input)
		}
		series.Seasons = append(series.Seasons, row)
	}
	return series, nil
}

// tvdbID accepts only the form that tvdbRef writes, so one ID has one spelling.
func tvdbID(ref metadata.Ref, kind metadata.EntityKind) (int64, error) {
	id, err := strconv.ParseInt(ref.ID, 10, 64)
	if err != nil || id <= 0 || ref != tvdbRef(kind, id) {
		return 0, fmt.Errorf("catalog ingestion requires a TVDB %s reference", kind)
	}
	return id, nil
}
