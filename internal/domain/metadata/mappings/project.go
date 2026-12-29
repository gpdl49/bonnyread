package mappings

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"

	"github.com/gpdl49/bonnyread/internal/domain/metadata"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tvdb"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/alttitle"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/animeidmap"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/mappingdataset"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/scenemapping"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/seriesinfo"
)

// Layer precedence (MET-032): user mappings above the dataset, the dataset
// above seeds.
func layer(origin scenemapping.Origin) int {
	switch origin {
	case scenemapping.OriginUser:
		return 0
	case scenemapping.OriginDataset:
		return 1
	}
	return 2
}

type projectedKey struct {
	entity, mapping int64
	title           string
	usage           alttitle.Usage
	season          int
}

// Usage is the AltTitle usage of a mapping (MET-030). A mapping whose
// search_mode is "title" only identifies releases: searches keep the series
// title. Any other mapping is searched and parsed.
func Usage(mode *scenemapping.SearchMode) alttitle.Usage {
	if mode != nil && *mode == scenemapping.SearchModeTitle {
		return alttitle.UsageParse
	}
	return alttitle.UsageAll
}

// Project reconciles the AltTitle(source=scene_mapping) rows projected from
// scene mappings, and the daily-list series type suggestion, with the
// mappings of enabled scene datasets and the local mappings (MET-030,
// MET-032). tvdbIDs limits the work to those series; none means every series.
// It only writes differences, so running it again is cheap.
func Project(ctx context.Context, catalog *ent.Client, tvdbIDs ...int64) error {
	query := catalog.ExternalID.Query().Where(externalid.ProviderEQ(string(tvdb.SourceID)), externalid.NamespaceEQ(string(metadata.Series)),
		externalid.StateEQ(externalid.StateActive), externalid.EntityIDNotNil(), externalid.HasEntityWith(entity.KindEQ(entity.KindSeries)))
	if len(tvdbIDs) > 0 {
		values := make([]string, len(tvdbIDs))
		for i, id := range tvdbIDs {
			values[i] = strconv.FormatInt(id, 10)
		}
		query.Where(externalid.ValueIn(values...))
	}
	ids, err := query.All(ctx)
	if err != nil {
		return err
	}
	series := map[int64][]int64{} // tvdb id to series entity ids
	var entities []int64
	for _, row := range ids {
		tvdb, err := strconv.ParseInt(row.Value, 10, 64)
		if err != nil || tvdb <= 0 {
			continue
		}
		series[tvdb] = append(series[tvdb], *row.EntityID)
		entities = append(entities, *row.EntityID)
	}
	datasets, err := catalog.MappingDataset.Query().Where(mappingdataset.FormatEQ(mappingdataset.FormatSceneMappings),
		mappingdataset.EnabledEQ(true)).All(ctx)
	if err != nil {
		return err
	}
	enabled := make([]string, 0, len(datasets))
	daily := map[int64]bool{}
	for _, d := range datasets {
		enabled = append(enabled, d.ID)
		for _, id := range d.Daily {
			daily[id] = true
		}
	}
	tvdbs := make([]int64, 0, len(series))
	for id := range series {
		tvdbs = append(tvdbs, id)
	}
	var mappings []*ent.SceneMapping
	if len(tvdbs) > 0 {
		mappings, err = catalog.SceneMapping.Query().Where(scenemapping.TvdbIDIn(tvdbs...),
			scenemapping.Or(scenemapping.DatasetIDIsNil(), scenemapping.DatasetIDIn(enabled...))).
			Order(ent.Asc(scenemapping.FieldID)).All(ctx)
		if err != nil {
			return err
		}
	}
	desired := map[projectedKey]*ent.SceneMapping{}
	for _, m := range layered(mappings) {
		season := -1
		if m.Season != nil {
			season = *m.Season
		}
		usage := Usage(m.SearchMode)
		for _, e := range series[m.TvdbID] {
			desired[projectedKey{e, m.ID, m.Title, usage, season}] = m
			if usage == alttitle.UsageAll && m.SearchTerm != "" && ParseTerm(m.SearchTerm) != ParseTerm(m.Title) {
				desired[projectedKey{e, m.ID, m.SearchTerm, alttitle.UsageSearch, season}] = m
			}
		}
	}
	existingQuery := catalog.AltTitle.Query().Where(alttitle.SceneMappingIDNotNil())
	if len(tvdbIDs) > 0 {
		existingQuery.Where(alttitle.EntityIDIn(entities...))
	}
	existing, err := existingQuery.All(ctx)
	if err != nil {
		return err
	}
	var stale []int64
	for _, row := range existing {
		season := -1
		if row.SeasonScope != nil {
			season = *row.SeasonScope
		}
		key := projectedKey{valueOr(row.EntityID), *row.SceneMappingID, row.Title, row.Usage, season}
		if _, ok := desired[key]; ok && row.Source == alttitle.SourceSceneMapping && row.EntityID != nil {
			delete(desired, key)
			continue
		}
		stale = append(stale, row.ID)
	}
	for start := 0; start < len(stale); start += insertBatch {
		if _, err := catalog.AltTitle.Delete().Where(alttitle.IDIn(stale[start:min(start+insertBatch, len(stale))]...)).Exec(ctx); err != nil {
			return err
		}
	}
	keys := make([]projectedKey, 0, len(desired))
	for key := range desired {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b projectedKey) int {
		if a.mapping != b.mapping {
			return int(a.mapping - b.mapping)
		}
		if a.entity != b.entity {
			return int(a.entity - b.entity)
		}
		return strings.Compare(a.title+string(a.usage), b.title+string(b.usage))
	})
	for start := 0; start < len(keys); start += insertBatch {
		batch := keys[start:min(start+insertBatch, len(keys))]
		creates := make([]*ent.AltTitleCreate, len(batch))
		for i, key := range batch {
			c := catalog.AltTitle.Create().SetEntityID(key.entity).SetTitle(key.title).SetCleanTitle(cleanTitle(key.title)).
				SetSource(alttitle.SourceSceneMapping).SetUsage(key.usage).SetSceneMappingID(key.mapping)
			if key.season >= 0 {
				c.SetSeasonScope(key.season)
			}
			creates[i] = c
		}
		if err := catalog.AltTitle.CreateBulk(creates...).Exec(ctx); err != nil {
			return err
		}
	}
	return projectDaily(ctx, catalog, series, daily)
}

// layered drops dataset and seed mappings that a higher layer redefines for
// the same series, parse term and season (MET-032).
func layered(mappings []*ent.SceneMapping) []*ent.SceneMapping {
	type key struct {
		tvdb   int64
		term   string
		season int
	}
	keyOf := func(m *ent.SceneMapping) key {
		season := -1
		if m.Season != nil {
			season = *m.Season
		}
		return key{m.TvdbID, m.ParseTerm, season}
	}
	best := map[key]int{}
	for _, m := range mappings {
		k := keyOf(m)
		if l, ok := best[k]; !ok || layer(m.Origin) < l {
			best[k] = layer(m.Origin)
		}
	}
	out := mappings[:0:0]
	for _, m := range mappings {
		if layer(m.Origin) == best[keyOf(m)] {
			out = append(out, m)
		}
	}
	return out
}

// projectDaily suggests series_type=daily for series on a daily list and
// withdraws a daily-list suggestion when the series leaves the list
// (MET-030). A suggestion is never applied to a Title (MET-021), and an
// anime suggestion is kept.
func projectDaily(ctx context.Context, catalog *ent.Client, series map[int64][]int64, daily map[int64]bool) error {
	listed := seriesinfo.SuggestedSeriesTypeOriginDailyList
	for tvdb, entities := range series {
		infos, err := catalog.SeriesInfo.Query().Where(seriesinfo.IDIn(entities...)).All(ctx)
		if err != nil {
			return err
		}
		for _, info := range infos {
			fromList := info.SuggestedSeriesTypeOrigin != nil && *info.SuggestedSeriesTypeOrigin == listed
			switch {
			case daily[tvdb] && !fromList && info.SuggestedSeriesType != seriesinfo.SuggestedSeriesTypeAnime:
				err = info.Update().SetSuggestedSeriesType(seriesinfo.SuggestedSeriesTypeDaily).SetSuggestedSeriesTypeOrigin(listed).Exec(ctx)
			case !daily[tvdb] && fromList:
				// The next metadata refresh re-applies the daily heuristic.
				err = info.Update().SetSuggestedSeriesType(seriesinfo.SuggestedSeriesTypeStandard).ClearSuggestedSeriesTypeOrigin().Exec(ctx)
			}
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// cleanTitle matches store.cleanTVTitle: case-folded, NFKC, single spaces.
func cleanTitle(value string) string {
	return strings.Join(strings.Fields(norm.NFKC.String(cases.Fold().String(value))), " ")
}

func valueOr(v *int64) int64 {
	if v == nil {
		return 0
	}
	return *v
}

// ErrNotLocal reports an attempt to change a dataset mapping through the
// local mapping API.
var ErrNotLocal = errors.New("only local mappings can be changed")

// ErrInvalid reports a local mapping that fails validation.
var ErrInvalid = errors.New("invalid scene mapping")

// CreateLocal stores a local mapping above the dataset and projects it
// (MET-032).
func CreateLocal(ctx context.Context, catalog *ent.Client, r SceneRecord) (*ent.SceneMapping, error) {
	r, ok := NormalizeScene(r)
	if !ok {
		return nil, ErrInvalid
	}
	row, err := sceneCreate(catalog, r).SetOrigin(scenemapping.OriginUser).Save(ctx)
	if err != nil {
		return nil, err
	}
	return row, Project(ctx, catalog, r.TVDBID)
}

// DeleteLocal removes a local mapping and its projected titles.
func DeleteLocal(ctx context.Context, catalog *ent.Client, id int64) error {
	row, err := catalog.SceneMapping.Get(ctx, id)
	if err != nil {
		return err
	}
	if row.Origin != scenemapping.OriginUser {
		return ErrNotLocal
	}
	if err := catalog.SceneMapping.DeleteOneID(id).Exec(ctx); err != nil {
		return err
	}
	return Project(ctx, catalog, row.TvdbID)
}

// Record is the dataset form of a stored mapping, for an upstream
// contribution (MET-032).
func Record(row *ent.SceneMapping) SceneRecord {
	r := SceneRecord{TVDBID: row.TvdbID, Title: row.Title, ParseTerm: row.ParseTerm, SearchTerm: row.SearchTerm,
		Season: row.Season, SceneSeason: row.SceneSeason, FilterRegex: row.FilterRegex}
	if row.SearchMode != nil {
		r.SearchMode = string(*row.SearchMode)
	}
	return r
}

// AnimeIDs returns the anime id mappings of a TVDB series from enabled
// datasets (MET-027), ordered by dataset and season.
func AnimeIDs(ctx context.Context, catalog *ent.Client, tvdbID int64) ([]*ent.AnimeIDMap, error) {
	if tvdbID <= 0 {
		return nil, fmt.Errorf("invalid TVDB id %d", tvdbID)
	}
	return catalog.AnimeIDMap.Query().Where(animeidmap.TvdbIDEQ(tvdbID),
		animeidmap.HasDatasetWith(mappingdataset.EnabledEQ(true))).
		Order(ent.Asc(animeidmap.FieldDatasetID), ent.Asc(animeidmap.FieldTvdbSeason), ent.Asc(animeidmap.FieldID)).All(ctx)
}
