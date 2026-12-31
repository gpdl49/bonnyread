package catalog

import (
	"context"
	"errors"
	"fmt"
	"github.com/gpdl49/bonnyread/internal/domain/importing"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/metadata"
	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tvassemble"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/episodeinfo"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
)

var ErrTVFoldBlocked = errors.New("TV series fold has unresolved episode matches")

type episodePosition struct{ Season, Number int }

type localSeries struct {
	series       *ent.Entity
	rows         *catalogrow.TVRefreshSnapshot
	episodeIDs   map[int64]*ent.ExternalID
	seasonIDs    map[int64]*ent.ExternalID
	episodeStamp map[int64][2]time.Time
	seasonStamp  map[int64]time.Time
}

type TVFoldPlan struct {
	From        string                   `json:"from"`
	To          string                   `json:"to"`
	FromTitle   string                   `json:"fromTitle"`
	ToTitle     string                   `json:"toTitle"`
	Episodes    []metadata.RelinkEpisode `json:"episodes"`
	Blocked     bool                     `json:"blocked"`
	fromID      *ent.ExternalID
	toID        *ent.ExternalID
	old, target *localSeries
	snapshot    tvassemble.Snapshot
	moves       []episodeMove
}

func (plan *TVFoldPlan) IsFold() bool { return plan.target != nil }

type episodeMove struct {
	row     *ent.Item
	target  string
	pos     episodePosition
	deleted bool
}

func readFoldSeries(ctx context.Context, c *ent.Client, id int64) (*localSeries, error) {
	series, err := c.Entity.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	rows, err := catalogrow.ReadTVRefreshSnapshot(ctx, c, series)
	if err != nil {
		return nil, err
	}
	state := &localSeries{series: series, rows: rows, episodeIDs: map[int64]*ent.ExternalID{}, seasonIDs: map[int64]*ent.ExternalID{},
		episodeStamp: map[int64][2]time.Time{}, seasonStamp: map[int64]time.Time{}}
	var itemIDs, entityIDs []int64
	for _, row := range rows.Episodes {
		itemIDs = append(itemIDs, row.ID)
		state.episodeStamp[row.ID] = [2]time.Time{row.UpdatedAt, row.Edges.EpisodeInfo.UpdatedAt}
	}
	for _, row := range rows.Seasons {
		entityIDs = append(entityIDs, row.ID)
		state.seasonStamp[row.ID] = row.UpdatedAt
	}
	for _, group := range []struct {
		ids  []int64
		item bool
	}{{itemIDs, true}, {entityIDs, false}} {
		for batch := range slices.Chunk(group.ids, 300) {
			q := c.ExternalID.Query().Where(externalid.ProviderEQ("tvdb"), externalid.StateNEQ(externalid.StateMerged)).
				Order(externalid.ByID())
			if group.item {
				q.Where(externalid.ItemIDIn(batch...))
			} else {
				q.Where(externalid.EntityIDIn(batch...))
			}
			identities, err := q.All(ctx)
			if err != nil {
				return nil, err
			}
			for _, identity := range identities {
				owner, index := metadatarepo.OwnerID(identity), state.seasonIDs
				if group.item {
					index = state.episodeIDs
				}
				if index[owner] == nil || identity.State == externalid.StateActive {
					index[owner] = identity
				}
			}
		}
	}
	return state, nil
}

func (state *localSeries) unchanged(ctx context.Context, tx *store.Tx) error {
	current, err := readFoldSeries(ctx, tx.Catalog, state.series.ID)
	if err != nil {
		return err
	}
	if !current.series.UpdatedAt.Equal(state.series.UpdatedAt) || !equalPtr(current.series.RefreshedAt, state.series.RefreshedAt) ||
		!reflect.DeepEqual(current.episodeStamp, state.episodeStamp) || !reflect.DeepEqual(current.seasonStamp, state.seasonStamp) {
		return metadatarepo.ErrIdentityChanged
	}
	for _, pair := range [][2]map[int64]*ent.ExternalID{{current.episodeIDs, state.episodeIDs}, {current.seasonIDs, state.seasonIDs}} {
		if len(pair[0]) != len(pair[1]) {
			return metadatarepo.ErrIdentityChanged
		}
		for owner, id := range pair[0] {
			prior := pair[1][owner]
			if prior == nil || id.ID != prior.ID || id.State != prior.State || !id.UpdatedAt.Equal(prior.UpdatedAt) {
				return metadatarepo.ErrIdentityChanged
			}
		}
	}
	return nil
}

func PrepareTVFold(ctx context.Context, db *store.Store, from *ent.ExternalID, snapshot tvassemble.Snapshot, fetch metadata.Fetcher, confirmed []metadata.EpisodePair) (*TVFoldPlan, error) {
	plan := &TVFoldPlan{From: from.Value, To: snapshot.Series.Ref.ID, ToTitle: snapshot.Series.Name,
		Episodes: []metadata.RelinkEpisode{}, fromID: from, snapshot: snapshot}
	err := db.Transact(ctx, func(tx *store.Tx) (err error) {
		if err := metadatarepo.CheckIdentity(ctx, tx, from); err != nil {
			return err
		}
		plan.old, err = readFoldSeries(ctx, tx.Catalog, *from.EntityID)
		if err != nil {
			return err
		}
		plan.FromTitle = plan.old.series.Title
		plan.toID, err = metadatarepo.FindIdentity(ctx, tx.Catalog, "tvdb", "series", plan.To)
		if err != nil || plan.toID == nil || *plan.toID.EntityID == *from.EntityID {
			return err
		}
		plan.target, err = readFoldSeries(ctx, tx.Catalog, *plan.toID.EntityID)
		return err
	})
	if err != nil || plan.target == nil {
		return plan, err
	}
	type currentEpisode struct {
		position episodePosition
		episode  tvassemble.Episode
	}
	byID := map[string]currentEpisode{}
	byNumber := map[episodePosition]string{}
	for _, season := range snapshot.Seasons {
		for _, ep := range season.Episodes {
			pos := episodePosition{season.Number, ep.EpisodeNumber}
			byID[ep.Ref.ID], byNumber[pos] = currentEpisode{pos, ep}, ep.Ref.ID
		}
	}
	if len(byID) == 0 {
		plan.Blocked = true
		return plan, nil
	}
	// A locally retained target episode omitted by the provider still occupies
	// its old number until refresh confirms a deletion or move.
	for _, row := range plan.target.rows.Episodes {
		ref := plan.target.episodeIDs[row.ID]
		if ref == nil || ref.State == externalid.StateDeleted {
			continue
		}
		if _, listed := byID[ref.Value]; !listed {
			info := row.Edges.EpisodeInfo
			pos := episodePosition{info.SeasonNumber, info.EpisodeNumber}
			if current := byNumber[pos]; current != "" {
				plan.Blocked = true
				plan.Episodes = append(plan.Episodes, metadata.RelinkEpisode{
					EpisodePair: metadata.EpisodePair{From: ref.Value, To: current},
					Season:      pos.Season, Number: pos.Number, Title: row.Title, Verdict: "unknown",
				})
			} else {
				byNumber[pos] = ref.Value
			}
		}
	}
	usedConfirmations := map[metadata.EpisodePair]bool{}
	slices.SortFunc(plan.old.rows.Episodes, func(a, b *ent.Item) int { return int(a.ID - b.ID) })
	for _, row := range plan.old.rows.Episodes {
		info := row.Edges.EpisodeInfo
		pos := episodePosition{info.SeasonNumber, info.EpisodeNumber}
		id := plan.old.episodeIDs[row.ID]
		move := episodeMove{row: row, pos: pos}
		summary := metadata.RelinkEpisode{Season: pos.Season, Number: pos.Number, Title: row.Title, Verdict: "unknown"}
		if id == nil {
			plan.Episodes = append(plan.Episodes, summary)
			plan.Blocked = true
			continue
		}
		summary.From = id.Value
		if match, listed := byID[id.Value]; listed {
			move.target, move.pos = id.Value, match.position
			summary.Verdict = "matched"
		} else {
			_, lookup := fetch.Fetch(ctx, metadata.Ref{Source: "tvdb", Kind: metadata.Episode, ID: id.Value}, metadata.FetchOpts{})
			other := byNumber[pos]
			switch redirect, redirected := errors.AsType[*metadata.RedirectedError](lookup); {
			case redirected:
				if match, exists := byID[redirect.To.ID]; exists && redirect.To.Source == "tvdb" && redirect.To.Kind == metadata.Episode {
					move.target, move.pos = redirect.To.ID, match.position
					summary.Verdict = "redirected"
				}
			case errors.Is(lookup, metadata.ErrNotFound):
				move.deleted = true
				if other == "" {
					summary.Verdict = "removed"
				} else if match, exists := byID[other]; exists && episodesAgree(row, match.episode) {
					move.target, move.pos = other, match.position
					summary.Verdict = "matched"
				}
			case lookup == nil && other == "":
				summary.Verdict = "moved"
			}
			if move.target == "" && other != "" && (lookup == nil || errors.Is(lookup, metadata.ErrNotFound)) {
				summary.To = other
				summary.Verdict = "conflict"
				if pair := (metadata.EpisodePair{From: id.Value, To: other}); slices.Contains(confirmed, pair) {
					if match, exists := byID[other]; exists {
						move.target, move.pos = other, match.position
						summary.Verdict = "confirmed"
						usedConfirmations[pair] = true
					}
				}
			}
		}
		if move.target != "" {
			summary.To = move.target
		}
		if summary.Verdict == "unknown" || summary.Verdict == "conflict" {
			plan.Blocked = true
		}
		plan.Episodes = append(plan.Episodes, summary)
		plan.moves = append(plan.moves, move)
	}
	for _, pair := range confirmed {
		if !usedConfirmations[pair] {
			return nil, fmt.Errorf("episode confirmation no longer matches the preview: %w", ErrTVFoldBlocked)
		}
	}
	return plan, nil
}

func episodesAgree(old *ent.Item, current tvassemble.Episode) bool {
	left, right := old.Edges.EpisodeInfo.AirDate, current.AirDate
	if left != nil && right != nil {
		return *left == *right
	}
	name := catalogrow.CleanTitle(current.Name)
	return name != "" && name == catalogrow.CleanTitle(old.Title)
}

func (plan *TVFoldPlan) Apply(ctx context.Context, tx *store.Tx, at time.Time) error {
	if plan.Blocked {
		return ErrTVFoldBlocked
	}
	if err := plan.check(ctx, tx); err != nil {
		return err
	}
	if plan.target == nil {
		if err := metadatarepo.Rekey(ctx, tx, plan.fromID, plan.To, at); err != nil {
			return err
		}
		if err := plan.clearIssues(ctx, tx, at); err != nil {
			return err
		}
		return metadatarepo.PublishRekey(ctx, tx, "tv", plan.old.series.ID)
	}
	from, to := plan.old.series.ID, plan.target.series.ID
	if err := importing.CheckCatalogueFold(ctx, tx, nil, []int64{from, to}); err != nil {
		return err
	}
	for _, side := range []*localSeries{plan.old, plan.target} {
		impact := store.AvailabilityImpact{}
		for _, season := range side.rows.Seasons {
			impact.Seasons = append(impact.Seasons, store.AvailabilitySeason{ID: season.ID, SeriesID: side.series.ID, Specials: *season.Number == 0})
		}
		if err := tx.BeforeAvailabilityChange(ctx, impact); err != nil {
			return err
		}
	}
	if err := metadatarepo.FenceTVFoldDownloads(ctx, tx, from, to); err != nil {
		return err
	}
	for _, side := range []*localSeries{plan.old, plan.target} {
		if err := metadatarepo.PreserveTVPackTitle(ctx, tx, side.series.ID, side.series.Title); err != nil {
			return err
		}
	}
	if err := metadatarepo.FoldTitles(ctx, tx, "tv", from, to); err != nil {
		return err
	}
	seasons, retired, err := plan.foldSeasons(ctx, tx, at)
	if err != nil {
		return err
	}
	if err := plan.foldEpisodes(ctx, tx, seasons, at); err != nil {
		return err
	}
	for _, id := range retired {
		if err := tx.Catalog.Entity.DeleteOneID(id).Exec(ctx); err != nil {
			return err
		}
	}
	if err := metadatarepo.PreserveFoldTitle(ctx, tx, "tv", to, plan.old.series.Title, plan.target.series.Title); err != nil {
		return err
	}
	if err := metadatarepo.ReanchorTVHolds(ctx, tx, to); err != nil {
		return err
	}
	if err := metadatarepo.FoldEntityRows(ctx, tx, from, to, at); err != nil {
		return err
	}
	if err := tx.Catalog.Entity.DeleteOneID(from).Exec(ctx); err != nil {
		return err
	}
	if err := plan.clearIssues(ctx, tx, at); err != nil {
		return err
	}
	return metadatarepo.PublishMerge(ctx, tx, "tv", from, to)
}

func (plan *TVFoldPlan) clearIssues(ctx context.Context, tx *store.Tx, at time.Time) error {
	for _, code := range []string{metadatarepo.RemovedUpstream, metadatarepo.MergeBlocked} {
		if err := metadatarepo.IdentityIssue(ctx, tx, code, metadatarepo.IdentitySubject(plan.fromID), nil, at); err != nil {
			return err
		}
	}
	return nil
}

func (plan *TVFoldPlan) check(ctx context.Context, tx *store.Tx) error {
	if err := metadatarepo.CheckIdentity(ctx, tx, plan.fromID); err != nil {
		return err
	}
	if err := plan.old.unchanged(ctx, tx); err != nil {
		return err
	}
	if plan.toID == nil {
		got, err := metadatarepo.FindIdentity(ctx, tx.Catalog, "tvdb", "series", plan.To)
		if err == nil && got != nil {
			return metadatarepo.ErrIdentityChanged
		}
		return err
	}
	if err := metadatarepo.CheckIdentity(ctx, tx, plan.toID); err != nil {
		return err
	}
	if plan.target == nil {
		return nil
	}
	if plan.toID.State != externalid.StateActive {
		return metadatarepo.ErrIdentityChanged
	}
	return plan.target.unchanged(ctx, tx)
}

func (plan *TVFoldPlan) foldSeasons(ctx context.Context, tx *store.Tx, at time.Time) (map[int]*ent.Entity, []int64, error) {
	seasons := map[int]*ent.Entity{}
	var retired []int64
	for _, row := range plan.target.rows.Seasons {
		seasons[*row.Number] = row
	}
	for _, old := range plan.old.rows.Seasons {
		number := *old.Number
		kept := seasons[number]
		if kept == nil {
			seasons[number] = old
			continue
		}
		targetRef := plan.target.seasonIDs[kept.ID]
		if old.CreatedAt.Before(kept.CreatedAt) || old.CreatedAt.Equal(kept.CreatedAt) && old.ID < kept.ID {
			old, kept = kept, old
			seasons[number] = kept
		}
		if err := metadatarepo.FoldEntityRows(ctx, tx, old.ID, kept.ID, at); err != nil {
			return nil, nil, err
		}
		if targetRef != nil && targetRef.State == externalid.StateActive {
			if err := promoteTVID(ctx, tx, "season", targetRef.Value, kept.ID, at); err != nil {
				return nil, nil, err
			}
		}
		retired = append(retired, old.ID)
		// Retired seasons cannot occupy the canonical number while the older
		// season is attached to the surviving series.
		if err := tx.Catalog.Entity.UpdateOneID(old.ID).SetCatalogState("tombstoned").Exec(ctx); err != nil {
			return nil, nil, err
		}
	}
	for _, row := range seasons {
		if row.ParentID != nil && *row.ParentID != plan.target.series.ID {
			if err := tx.Catalog.Entity.UpdateOneID(row.ID).SetParentID(plan.target.series.ID).Exec(ctx); err != nil {
				return nil, nil, err
			}
		}
	}
	for _, season := range plan.snapshot.Seasons {
		if row := seasons[season.Number]; row != nil {
			if err := promoteTVID(ctx, tx, "season", season.Ref.ID, row.ID, at); err != nil {
				return nil, nil, err
			}
			continue
		}
		id, err := strconv.ParseInt(season.Ref.ID, 10, 64)
		if err != nil {
			return nil, nil, err
		}
		row, err := catalogrow.CreateTVSeason(ctx, tx.Catalog, plan.target.series, catalogrow.TVSeasonInput{TVDBID: id, Number: season.Number, Title: season.Name})
		if err != nil {
			return nil, nil, err
		}
		seasons[season.Number] = row
	}
	return seasons, retired, nil
}

func (plan *TVFoldPlan) foldEpisodes(ctx context.Context, tx *store.Tx, seasons map[int]*ent.Entity, at time.Time) error {
	localTargets := map[string]*ent.Item{}
	for _, row := range plan.target.rows.Episodes {
		if id := plan.target.episodeIDs[row.ID]; id != nil {
			localTargets[id.Value] = row
		}
	}
	losers := map[int64]bool{}
	var ids []int64
	for _, row := range plan.old.rows.Episodes {
		ids = append(ids, row.ID)
	}
	for _, row := range plan.target.rows.Episodes {
		ids = append(ids, row.ID)
	}
	if err := metadatarepo.LockFoldSlots(ctx, tx, ids); err != nil {
		return err
	}
	for batch := range slices.Chunk(ids, 300) {
		if err := tx.BeforeAvailabilityChange(ctx, store.AvailabilityImpact{ItemIDs: batch}); err != nil {
			return err
		}
	}
	for _, move := range plan.moves {
		row, target := move.row, localTargets[move.target]
		if move.target != "" && target == nil {
			localTargets[move.target] = row
			continue
		}
		if target != nil && target.ID != row.ID {
			loser := row
			if row.CreatedAt.Before(target.CreatedAt) || row.CreatedAt.Equal(target.CreatedAt) && row.ID < target.ID {
				loser, target = target, row
			}
			if err := metadatarepo.FoldEpisode(ctx, tx, loser.ID, target.ID, at); err != nil {
				return err
			}
			losers[loser.ID] = true
			localTargets[move.target] = target
		}
	}
	// Release all positions before applying the authoritative numbers. These
	// flags exist only inside this transaction and are restored below.
	for batch := range slices.Chunk(ids, 300) {
		if err := parkFoldEpisodes(ctx, tx, batch); err != nil {
			return err
		}
	}
	positioned := map[int64]bool{}
	for _, season := range plan.snapshot.Seasons {
		for _, ep := range season.Episodes {
			row := localTargets[ep.Ref.ID]
			if row == nil {
				continue
			}
			if err := positionTVEpisode(ctx, tx, row, seasons[season.Number], ep.EpisodeNumber, ep.Name, false); err != nil {
				return err
			}
			if err := promoteTVID(ctx, tx, "episode", ep.Ref.ID, row.ID, at); err != nil {
				return err
			}
			positioned[row.ID] = true
		}
	}
	for _, move := range plan.moves {
		row := move.row
		if losers[row.ID] || positioned[row.ID] {
			continue
		}
		if err := positionTVEpisode(ctx, tx, row, seasons[move.pos.Season], move.pos.Number, "", move.deleted && move.target == ""); err != nil {
			return err
		}
		if move.target != "" {
			if err := promoteTVID(ctx, tx, "episode", move.target, row.ID, at); err != nil {
				return err
			}
		} else if move.deleted {
			if err := DeleteUpstreamTV(ctx, tx, plan.old.episodeIDs[row.ID], at); err != nil {
				return err
			}
		}
	}
	for _, row := range plan.target.rows.Episodes {
		if losers[row.ID] || positioned[row.ID] {
			continue
		}
		info := row.Edges.EpisodeInfo
		if err := positionTVEpisode(ctx, tx, row, seasons[info.SeasonNumber], info.EpisodeNumber, "", info.ProviderDeleted); err != nil {
			return err
		}
	}
	return nil
}

func promoteTVID(ctx context.Context, tx *store.Tx, namespace, value string, owner int64, at time.Time) error {
	target, err := metadatarepo.FindIdentity(ctx, tx.Catalog, "tvdb", namespace, value)
	if err != nil || target != nil && metadatarepo.OwnerID(target) == owner && target.State == externalid.StateActive {
		return err
	}
	q := tx.Catalog.ExternalID.Query().Where(externalid.ProviderEQ("tvdb"), externalid.NamespaceEQ(namespace)).Order(externalid.ByState(), externalid.ByID())
	if namespace == "season" {
		q.Where(externalid.EntityIDEQ(owner))
	} else {
		q.Where(externalid.ItemIDEQ(owner))
	}
	from, err := q.First(ctx)
	if err != nil {
		return err
	}
	if from.Value == value {
		return tx.Catalog.ExternalID.UpdateOneID(from.ID).SetState(externalid.StateActive).ClearMergedIntoValue().SetConfirmedAt(at).Exec(ctx)
	}
	return metadatarepo.Rekey(ctx, tx, from, value, at)
}

func parkFoldEpisodes(ctx context.Context, tx *store.Tx, ids []int64) error {
	return tx.Catalog.EpisodeInfo.Update().Where(episodeinfo.IDIn(ids...)).SetProviderDeleted(true).Exec(ctx)
}

func positionTVEpisode(ctx context.Context, tx *store.Tx, row *ent.Item, season *ent.Entity, number int, name string, deleted bool) error {
	if season == nil {
		return ErrTVFoldBlocked
	}
	update := tx.Catalog.EpisodeInfo.UpdateOneID(row.ID).SetSeasonID(season.ID).
		SetSeasonNumber(*season.Number).SetEpisodeNumber(number).SetProviderDeleted(deleted)
	if *season.Number != 0 {
		update.ClearAiredBeforeSeason().ClearAiredBeforeEpisode().ClearAiredAfterSeason()
	}
	if err := update.Exec(ctx); err != nil {
		return err
	}
	itemUpdate := tx.Catalog.Item.UpdateOneID(row.ID).SetContainerID(season.ID).SetSortKey(float64(number))
	if strings.TrimSpace(name) != "" && name != row.Title {
		itemUpdate.SetTitle(name).SetCleanTitle(catalogrow.CleanTitle(name))
	}
	if !deleted {
		itemUpdate.SetCatalogState(item.CatalogStateComplete)
	}
	return itemUpdate.Exec(ctx)
}
