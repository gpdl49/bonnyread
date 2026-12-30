package catalog

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
)

// ErrTVRefreshConflict means that a valid snapshot cannot be applied without
// guessing what happened to a stored row that the snapshot does not list, or
// that a TVDB ID already belongs to something else. Nothing is written.
var ErrTVRefreshConflict = errors.New("tv_refresh_conflict")

// ErrTVRefreshStale means that the catalog already holds the result of a fetch
// that started later. Nothing is written, and the caller can drop the snapshot.
var ErrTVRefreshStale = errors.New("tv_refresh_stale")

// TVRefreshedEvent is published on the "tv" topic, in the refresh transaction,
// when a refresh changes metadata. The data is a TVRefreshDelta.
const TVRefreshedEvent = "catalog.series_refreshed"

// TVRefreshDelta lists catalog row IDs. SeriesUpdated covers only the series' own
// fields.
type TVRefreshDelta struct {
	Type          string        `json:"type"`
	SeriesID      int64         `json:"seriesId,string"`
	SeriesUpdated bool          `json:"seriesUpdated"`
	Seasons       TVRefreshRows `json:"seasons"`
	Episodes      TVRefreshRows `json:"episodes"`
}

// TVRefreshRows can list one row as both updated and renumbered. An episode is
// renumbered when its season, season number or episode number changes, which
// includes an omitted episode whose season is renumbered.
type TVRefreshRows struct {
	Added      []string `json:"added"`
	Updated    []string `json:"updated"`
	Renumbered []string `json:"renumbered"`
}

func (rows TVRefreshRows) empty() bool {
	return len(rows.Added)+len(rows.Updated)+len(rows.Renumbered) == 0
}

func addTVRow(rows *[]string, id int64) { *rows = append(*rows, strconv.FormatInt(id, 10)) }

func tvRefreshConflict(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrTVRefreshConflict, fmt.Sprintf(format, args...))
}

// RefreshTVSeries applies a complete TVDB snapshot to a series that is already
// in the catalog, in one transaction. Rows are matched only by TVDB ID, so
// seasons and episodes keep their row IDs when they are renumbered, swapped or
// moved between seasons. Unknown seasons and episodes are added.
//
// It writes only what the snapshot carries. Episodes without a known runtime
// keep their stored runtime. Scene numbering, status, finale, aliases, custom
// sort titles and library rows are left alone.
//
// Rows that the snapshot omits are kept and are not marked as removed. If such a
// row holds a number that the snapshot gives to another row, the error is
// ErrTVRefreshConflict. An unknown series returns an ent not-found error.
//
// input.FetchStartedAt is stored as the series' refreshed_at. A snapshot whose
// fetch started before the stored time, or before the series was added if it has
// never been refreshed, returns ErrTVRefreshStale. If the time equals the stored
// time, the stored series is returned and nothing is written: it is a replay, or
// another node's fetch, and the first one applied wins.
func (store *Store) RefreshTVSeries(ctx context.Context, input TVCatalogSeries) (*ent.Entity, error) {
	if err := input.validateRefresh(); err != nil {
		return nil, err
	}
	fetchedAt := tvFetchTime(input.FetchStartedAt)
	seasons, err := input.resolve()
	if err != nil {
		return nil, err
	}
	var series *ent.Entity
	err = store.Transact(ctx, func(tx *Tx) error {
		known, err := tx.Catalog.ExternalID.Query().Where(tvdbIdentity(entity.KindSeries.String(), input.TVDBID)).WithEntity().Only(ctx)
		if err != nil {
			return fmt.Errorf("TVDB series %d: %w", input.TVDBID, err)
		}
		row := known.Edges.Entity
		if known.State != externalid.StateActive || row == nil || row.Kind != entity.KindSeries {
			return tvRefreshConflict("TVDB series %d is not an active series ID", input.TVDBID)
		}
		// Transact serializes writers, so no newer snapshot can commit between
		// this check and the writes below.
		applied := row.CreatedAt
		if row.RefreshedAt != nil {
			applied = *row.RefreshedAt
			if fetchedAt.Equal(tvFetchTime(applied)) {
				series = row
				return nil
			}
		}
		if fetchedAt.Before(tvFetchTime(applied)) {
			return fmt.Errorf("%w: TVDB series %d", ErrTVRefreshStale, input.TVDBID)
		}
		refresh, err := loadTVRefresh(ctx, tx, row)
		if err != nil {
			return err
		}
		if err := refresh.checkIdentities(ctx, seasons); err != nil {
			return err
		}
		if err := refresh.checkNumbers(seasons); err != nil {
			return err
		}
		if err := tx.BeforeAvailabilityChange(ctx, refresh.availabilityImpact(seasons)); err != nil {
			return err
		}
		rows, err := refresh.applySeasons(ctx, seasons)
		if err != nil {
			return err
		}
		if err := refresh.applyEpisodes(ctx, seasons, rows); err != nil {
			return err
		}
		if series, err = refresh.applySeries(ctx, input, fetchedAt); err != nil {
			return err
		}
		if delta := refresh.delta; delta.SeriesUpdated || !delta.Seasons.empty() || !delta.Episodes.empty() {
			return tx.Publish(ctx, "tv", TVRefreshedEvent, delta)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return series, nil
}

// tvFetchTime has the precision of a PostgreSQL timestamp on both engines.
func tvFetchTime(value time.Time) time.Time { return value.UTC().Truncate(time.Microsecond) }

// validateRefresh rejects a snapshot that contradicts itself. Dates are checked
// by resolve.
func (input TVCatalogSeries) validateRefresh() error {
	if input.TVDBID <= 0 {
		return errors.New("TVDB series ID must be positive")
	}
	// A future time would make every later refresh look stale.
	if input.FetchStartedAt.IsZero() || input.FetchStartedAt.After(time.Now()) {
		return fmt.Errorf("TVDB series %d has a missing or future fetch time", input.TVDBID)
	}
	if strings.TrimSpace(input.Title) == "" {
		return fmt.Errorf("TVDB series %d has no title", input.TVDBID)
	}
	if input.Year != nil && *input.Year <= 0 {
		return fmt.Errorf("TVDB series %d has an invalid year", input.TVDBID)
	}
	seasonIDs, seasonNumbers, episodeIDs := map[int64]bool{}, map[int]bool{}, map[int64]bool{}
	for _, season := range input.Seasons {
		if season.TVDBID <= 0 || season.Number < 0 {
			return fmt.Errorf("TVDB season %d has an invalid ID or number", season.TVDBID)
		}
		if seasonIDs[season.TVDBID] || seasonNumbers[season.Number] {
			return fmt.Errorf("TVDB season %d repeats an ID or number", season.TVDBID)
		}
		seasonIDs[season.TVDBID], seasonNumbers[season.Number] = true, true
		episodeNumbers := map[int]bool{}
		for _, episode := range season.Episodes {
			if episode.TVDBID <= 0 || episode.Number < 0 || negative(episode.AbsoluteNumber) {
				return fmt.Errorf("TVDB episode %d has an invalid ID or number", episode.TVDBID)
			}
			if episodeIDs[episode.TVDBID] || episodeNumbers[episode.Number] {
				return fmt.Errorf("TVDB episode %d repeats an ID or number", episode.TVDBID)
			}
			episodeIDs[episode.TVDBID], episodeNumbers[episode.Number] = true, true
			placed := episode.AiredBeforeSeason != nil || episode.AiredBeforeEpisode != nil || episode.AiredAfterSeason != nil
			if placed && season.Number != 0 || negative(episode.AiredBeforeSeason) ||
				negative(episode.AiredBeforeEpisode) || negative(episode.AiredAfterSeason) {
				return fmt.Errorf("TVDB episode %d has an invalid placement", episode.TVDBID)
			}
		}
	}
	return nil
}

func negative(value *int) bool { return value != nil && *value < 0 }

// tvRefresh holds the stored rows of one series. Rows without an active TVDB ID
// are only in the slices.
type tvRefresh struct {
	tx           *Tx
	series       *ent.Entity
	seasons      []*ent.Entity
	episodes     []*ent.Item
	seasonByID   map[int64]*ent.Entity
	episodeByID  map[int64]*ent.Item
	seasonByRow  map[int64]*ent.Entity
	listedRow    map[int64]bool // Season rows that the snapshot lists.
	listedNodeID map[int64]bool // Item rows that the snapshot lists.
	delta        TVRefreshDelta
}

func loadTVRefresh(ctx context.Context, tx *Tx, series *ent.Entity) (*tvRefresh, error) {
	refresh := &tvRefresh{
		tx: tx, series: series,
		seasonByID: map[int64]*ent.Entity{}, episodeByID: map[int64]*ent.Item{}, seasonByRow: map[int64]*ent.Entity{},
		listedRow: map[int64]bool{}, listedNodeID: map[int64]bool{},
		delta: TVRefreshDelta{
			Type: TVRefreshedEvent, SeriesID: series.ID,
			Seasons:  TVRefreshRows{Added: []string{}, Updated: []string{}, Renumbered: []string{}},
			Episodes: TVRefreshRows{Added: []string{}, Updated: []string{}, Renumbered: []string{}},
		},
	}
	inSeries := entity.And(entity.KindEQ(entity.KindSeason), entity.ParentIDEQ(series.ID))
	var err error
	if refresh.seasons, err = tx.Catalog.Entity.Query().Where(inSeries).All(ctx); err != nil {
		return nil, err
	}
	if refresh.episodes, err = tx.Catalog.Item.Query().Where(item.KindEQ(item.KindEpisode), item.HasContainerWith(inSeries)).
		WithEpisodeInfo().All(ctx); err != nil {
		return nil, err
	}
	nodes := make(map[int64]*ent.Item, len(refresh.episodes))
	for _, node := range refresh.episodes {
		if node.Edges.EpisodeInfo == nil {
			return nil, fmt.Errorf("catalog episode %d has no episode info", node.ID)
		}
		nodes[node.ID] = node
	}
	for _, season := range refresh.seasons {
		refresh.seasonByRow[season.ID] = season
	}
	active := externalid.And(externalid.ProviderEQ("tvdb"), externalid.StateEQ(externalid.StateActive))
	ids, err := tx.Catalog.ExternalID.Query().Where(active, externalid.Or(
		externalid.And(externalid.NamespaceEQ(entity.KindSeason.String()), externalid.HasEntityWith(inSeries)),
		externalid.And(externalid.NamespaceEQ(item.KindEpisode.String()), externalid.HasItemWith(item.HasContainerWith(inSeries))),
	)).All(ctx)
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		value, err := strconv.ParseInt(id.Value, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("catalog has an invalid TVDB %s ID: %w", id.Namespace, err)
		}
		if id.EntityID != nil {
			refresh.seasonByID[value] = refresh.seasonByRow[*id.EntityID]
		} else if node := nodes[*id.ItemID]; node != nil {
			refresh.episodeByID[value] = node
		}
	}
	return refresh, nil
}

// TVRefreshEpisodes loads verified episode identities from the caller's snapshot.
// R8 moves this catalogue read with the TV refresh repository.
func (tx *Tx) TVRefreshEpisodes(ctx context.Context, series *ent.Entity) (map[int64]*ent.Item, error) {
	refresh, err := loadTVRefresh(ctx, tx, series)
	if err != nil {
		return nil, err
	}
	return refresh.episodeByID, nil
}

// checkIdentities marks the listed rows and refuses to add an ID that the
// catalog already uses in another series or has retired.
func (refresh *tvRefresh) checkIdentities(ctx context.Context, seasons []resolvedTVSeason) error {
	unused := func(namespace string, id int64) error {
		used, err := refresh.tx.Catalog.ExternalID.Query().Where(tvdbIdentity(namespace, id)).Exist(ctx)
		if err == nil && used {
			err = tvRefreshConflict("TVDB %s %d is retired or belongs to another series", namespace, id)
		}
		return err
	}
	for _, season := range seasons {
		if row := refresh.seasonByID[season.TVDBID]; row != nil {
			refresh.listedRow[row.ID] = true
		} else if err := unused(entity.KindSeason.String(), season.TVDBID); err != nil {
			return err
		}
		for _, episode := range season.episodes {
			if node := refresh.episodeByID[episode.TVDBID]; node != nil {
				refresh.listedNodeID[node.ID] = true
			} else if err := unused(item.KindEpisode.String(), episode.TVDBID); err != nil {
				return err
			}
		}
	}
	return nil
}

type tvEpisodeSlot struct {
	seasonID int64
	number   int
}

// checkNumbers refuses numbers held by rows that the snapshot omits. Listed rows
// cannot conflict, because validateRefresh made their new numbers unique.
func (refresh *tvRefresh) checkNumbers(seasons []resolvedTVSeason) error {
	omittedSeasons := map[int]bool{}
	for _, row := range refresh.seasons {
		if !refresh.listedRow[row.ID] {
			omittedSeasons[*row.Number] = true
		}
	}
	omittedEpisodes := map[tvEpisodeSlot]bool{}
	omittedPlacements := map[int64]bool{}
	for _, node := range refresh.episodes {
		if info := node.Edges.EpisodeInfo; !refresh.listedNodeID[node.ID] {
			omittedEpisodes[tvEpisodeSlot{info.SeasonID, info.EpisodeNumber}] = true
			if info.AiredBeforeSeason != nil || info.AiredBeforeEpisode != nil || info.AiredAfterSeason != nil {
				omittedPlacements[info.SeasonID] = true
			}
		}
	}
	for _, season := range seasons {
		if omittedSeasons[season.Number] {
			return tvRefreshConflict("season %d for TVDB season %d is held by a season that the snapshot omits", season.Number, season.TVDBID)
		}
		row := refresh.seasonByID[season.TVDBID]
		if row == nil {
			continue
		}
		if season.Number != 0 && omittedPlacements[row.ID] {
			return tvRefreshConflict("TVDB season %d is no longer specials but holds a placed special that the snapshot omits", season.TVDBID)
		}
		for _, episode := range season.episodes {
			if omittedEpisodes[tvEpisodeSlot{row.ID, episode.EpisodeNumber}] {
				return tvRefreshConflict("season %d episode %d for TVDB episode %d is held by an episode that the snapshot omits",
					season.Number, episode.EpisodeNumber, episode.TVDBID)
			}
		}
	}
	return nil
}

// tvParking hands out numbers that no stored or new row uses. The unique indexes
// are checked after every statement, so a moving row waits on such a number
// until all the old numbers are free.
type tvParking struct {
	used map[int]bool
	next int
}

func (parking *tvParking) number() int {
	for parking.used[parking.next] {
		parking.next++
	}
	parking.next++
	return parking.next - 1
}

// availabilityImpact covers old and new season membership, including changes
// across the specials boundary and changes to an episode's release status.
func (refresh *tvRefresh) availabilityImpact(seasons []resolvedTVSeason) AvailabilityImpact {
	var impact AvailabilityImpact
	for _, season := range seasons {
		target := AvailabilitySeason{SeriesID: refresh.series.ID, Specials: season.Number == 0}
		if row := refresh.seasonByID[season.TVDBID]; row != nil {
			target.ID = row.ID
			if (*row.Number == 0) != target.Specials || row.CatalogState == entity.CatalogStateTombstoned {
				impact.Seasons = append(impact.Seasons, target, AvailabilitySeason{
					ID: row.ID, SeriesID: refresh.series.ID, Specials: *row.Number == 0,
				})
				for _, node := range refresh.episodes {
					if node.Edges.EpisodeInfo.SeasonID == row.ID {
						impact.ItemIDs = append(impact.ItemIDs, node.ID)
					}
				}
			}
		}
		for _, input := range season.episodes {
			node := refresh.episodeByID[input.TVDBID]
			if node == nil {
				impact.Seasons = append(impact.Seasons, target)
				continue
			}
			if node.Edges.EpisodeInfo.SeasonID != target.ID || node.CatalogState == item.CatalogStateTombstoned ||
				!equalPtr(node.ReleaseAt, input.ReleaseAt) || !equalPtr(node.RuntimeMin, input.RuntimeMin) {
				impact.ItemIDs = append(impact.ItemIDs, node.ID)
				impact.Seasons = append(impact.Seasons, target)
			}
		}
	}
	return impact
}

// applySeasons returns the season row for each input, in the same order.
func (refresh *tvRefresh) applySeasons(ctx context.Context, seasons []resolvedTVSeason) ([]*ent.Entity, error) {
	catalog := refresh.tx.Catalog
	parking := tvParking{used: map[int]bool{}}
	for _, row := range refresh.seasons {
		parking.used[*row.Number] = true
	}
	for _, season := range seasons {
		parking.used[season.Number] = true
	}
	for _, season := range seasons {
		if row := refresh.seasonByID[season.TVDBID]; row != nil && *row.Number != season.Number {
			if err := catalog.Entity.UpdateOneID(row.ID).SetNumber(parking.number()).Exec(ctx); err != nil {
				return nil, fmt.Errorf("TVDB season %d: %w", season.TVDBID, err)
			}
		}
	}
	rows := make([]*ent.Entity, len(seasons))
	for i, season := range seasons {
		row, err := refresh.seasonByID[season.TVDBID], error(nil)
		if row == nil {
			if row, err = createTVSeason(ctx, refresh.tx, refresh.series, season.TVSeasonInput); err != nil {
				return nil, fmt.Errorf("TVDB season %d: %w", season.TVDBID, err)
			}
			addTVRow(&refresh.delta.Seasons.Added, row.ID)
			rows[i] = row
			continue
		}
		renumbered := *row.Number != season.Number
		updated := row.Title != season.Title || row.CatalogState != entity.CatalogStateComplete
		if renumbered {
			addTVRow(&refresh.delta.Seasons.Renumbered, row.ID)
		}
		if updated {
			addTVRow(&refresh.delta.Seasons.Updated, row.ID)
		}
		if renumbered || updated {
			row, err = catalog.Entity.UpdateOneID(row.ID).SetNumber(season.Number).SetTitle(season.Title).
				SetSortTitle(refreshedSortTitle(row, season.Title)).SetCleanTitle(cleanTVTitle(season.Title)).
				SetCatalogState(entity.CatalogStateComplete).Save(ctx)
		}
		if err != nil {
			return nil, fmt.Errorf("TVDB season %d: %w", season.TVDBID, err)
		}
		rows[i] = row
	}
	return rows, nil
}

// refreshedSortTitle follows the title unless the sort title was customized.
func refreshedSortTitle(row *ent.Entity, title string) string {
	if row.SortTitle == row.Title {
		return title
	}
	return row.SortTitle
}

func (refresh *tvRefresh) applyEpisodes(ctx context.Context, seasons []resolvedTVSeason, rows []*ent.Entity) error {
	catalog := refresh.tx.Catalog
	parking := tvParking{used: map[int]bool{}}
	for _, node := range refresh.episodes {
		parking.used[node.Edges.EpisodeInfo.EpisodeNumber] = true
	}
	for _, season := range seasons {
		for _, episode := range season.episodes {
			parking.used[episode.EpisodeNumber] = true
		}
	}
	for i, season := range seasons {
		for _, episode := range season.episodes {
			node := refresh.episodeByID[episode.TVDBID]
			if node == nil {
				continue
			}
			if info := node.Edges.EpisodeInfo; info.SeasonID != rows[i].ID || info.EpisodeNumber != episode.EpisodeNumber {
				if err := catalog.EpisodeInfo.UpdateOneID(node.ID).SetEpisodeNumber(parking.number()).Exec(ctx); err != nil {
					return fmt.Errorf("TVDB episode %d: %w", episode.TVDBID, err)
				}
			}
		}
	}
	for i, season := range seasons {
		for _, episode := range season.episodes {
			var err error
			if node := refresh.episodeByID[episode.TVDBID]; node != nil {
				err = refresh.applyEpisode(ctx, node, rows[i], episode)
			} else {
				var added *ent.EpisodeInfo
				if added, err = createTVEpisode(ctx, refresh.tx, rows[i], episode); err == nil {
					addTVRow(&refresh.delta.Episodes.Added, added.ID)
				}
			}
			if err != nil {
				return fmt.Errorf("TVDB episode %d: %w", episode.TVDBID, err)
			}
		}
	}
	// Omitted episodes stay in their season and mirror its number.
	numbers := make(map[int64]int, len(rows))
	for _, row := range rows {
		numbers[row.ID] = *row.Number
	}
	for _, node := range refresh.episodes {
		info := node.Edges.EpisodeInfo
		number, listed := numbers[info.SeasonID]
		if refresh.listedNodeID[node.ID] || !listed || number == info.SeasonNumber {
			continue
		}
		if err := catalog.EpisodeInfo.UpdateOneID(node.ID).SetSeasonNumber(number).Exec(ctx); err != nil {
			return fmt.Errorf("catalog episode %d: %w", node.ID, err)
		}
		addTVRow(&refresh.delta.Episodes.Renumbered, node.ID)
	}
	return nil
}

func (refresh *tvRefresh) applyEpisode(ctx context.Context, node *ent.Item, season *ent.Entity, input TVEpisodeInput) error {
	precision := item.ReleasePrecisionUnknown
	if input.ReleaseAt != nil {
		precision = item.ReleasePrecisionInstant
	}
	info := node.Edges.EpisodeInfo
	renumbered := info.SeasonID != season.ID || info.SeasonNumber != *season.Number || info.EpisodeNumber != input.EpisodeNumber
	// Compare the metadata at the stored position, so a move alone is no update.
	inPlace := input
	inPlace.EpisodeNumber = info.EpisodeNumber
	updated := !sameTVEpisode(node, &ent.Entity{ID: info.SeasonID}, inPlace) || node.ReleasePrecision != precision ||
		!equalPtr(node.ContainerID, &info.SeasonID) || node.SortKey != float64(info.EpisodeNumber)
	if !renumbered && !updated {
		return nil
	}
	if renumbered {
		addTVRow(&refresh.delta.Episodes.Renumbered, node.ID)
	}
	if updated {
		addTVRow(&refresh.delta.Episodes.Updated, node.ID)
	}
	row := refresh.tx.Catalog.Item.UpdateOneID(node.ID).SetContainerID(season.ID).SetTitle(input.Title).
		SetCleanTitle(cleanTVTitle(input.Title)).SetSortKey(float64(input.EpisodeNumber)).
		SetReleasePrecision(precision).SetCatalogState(item.CatalogStateComplete).SetNillableRuntimeMin(input.RuntimeMin)
	setOrClear(input.ReleaseAt, row.SetReleaseAt, row.ClearReleaseAt)
	if err := row.Exec(ctx); err != nil {
		return err
	}
	// One statement, because placements are only valid in season 0.
	numbers := refresh.tx.Catalog.EpisodeInfo.UpdateOneID(node.ID).SetSeasonID(season.ID).
		SetSeasonNumber(*season.Number).SetEpisodeNumber(input.EpisodeNumber)
	setOrClear(input.AbsoluteNumber, numbers.SetAbsoluteNumber, numbers.ClearAbsoluteNumber)
	setOrClear(input.AirDate, numbers.SetAirDate, numbers.ClearAirDate)
	setOrClear(input.AiredBeforeSeason, numbers.SetAiredBeforeSeason, numbers.ClearAiredBeforeSeason)
	setOrClear(input.AiredBeforeEpisode, numbers.SetAiredBeforeEpisode, numbers.ClearAiredBeforeEpisode)
	setOrClear(input.AiredAfterSeason, numbers.SetAiredAfterSeason, numbers.ClearAiredAfterSeason)
	return numbers.Exec(ctx)
}

func setOrClear[T, B any](value *T, set func(T) B, clear func() B) {
	if value == nil {
		clear()
	} else {
		set(*value)
	}
}

// applySeries records the fetch time even when the metadata is unchanged;
// updated_at then keeps its value.
func (refresh *tvRefresh) applySeries(ctx context.Context, input TVCatalogSeries, fetchedAt time.Time) (*ent.Entity, error) {
	info, err := refresh.series.QuerySeriesInfo().Only(ctx)
	if err != nil {
		return nil, err
	}
	if info.OriginalLanguage != input.OriginalLanguage {
		refresh.delta.SeriesUpdated = true
		if err := info.Update().SetOriginalLanguage(input.OriginalLanguage).Exec(ctx); err != nil {
			return nil, err
		}
	}
	// Only the catalog suggestion follows upstream. Title.series_type is the
	// user's and is never read or written here (MET-021).
	if suggestion := SuggestTVSeriesType(input.Seasons); refreshableTVSuggestion(info) && !suggestion.stored(info) {
		refresh.delta.SeriesUpdated = true
		update := info.Update().SetSuggestedSeriesType(suggestion.Type)
		setOrClear(suggestion.Origin, update.SetSuggestedSeriesTypeOrigin, update.ClearSuggestedSeriesTypeOrigin)
		if err := update.Exec(ctx); err != nil {
			return nil, err
		}
	}
	series := refresh.series
	row := series.Update().SetRefreshedAt(fetchedAt)
	if series.Title == input.Title && equalPtr(series.Year, input.Year) && series.CatalogState == entity.CatalogStateComplete {
		return row.SetUpdatedAt(series.UpdatedAt).Save(ctx)
	}
	refresh.delta.SeriesUpdated = true
	row.SetTitle(input.Title).SetSortTitle(refreshedSortTitle(series, input.Title)).
		SetCleanTitle(cleanTVTitle(input.Title)).SetCatalogState(entity.CatalogStateComplete)
	setOrClear(input.Year, row.SetYear, row.ClearYear)
	return row.Save(ctx)
}
