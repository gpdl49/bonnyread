package tv

import (
	"context"
	"strconv"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/irc"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/episodeinfo"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/grabdecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pendinggrab"
)

// PrepareFeed connects a discovered RSS batch to the same episode grab
// transaction used by automatic search.
func (s *Search) PrepareFeed(ctx context.Context) (context.Context, managed.EvaluateDiscovered) {
	return ctx, s.evaluateFeed
}

func (s *Search) evaluateFeed(ctx context.Context, tx *store.Tx, load managed.LoadDiscovered, links map[string]string) error {
	rows, err := load()
	if err != nil {
		return err
	}
	type coordinates struct{ season, episode int }
	offers := map[coordinates][]Candidate{}
	for _, row := range rows {
		indexer := row.Edges.Indexer
		release := row.Release
		release.Download = links[strconv.Itoa(row.ID)]
		if indexer == nil || !indexer.EnableRss || release.Download == "" || release.Attributes[irc.AttrOrigin] == irc.OriginIRC {
			continue
		}
		scope := acquisition.TVCategories(indexer)
		if len(scope) == 0 || !acquisition.MatchesCategory(release.Categories, scope) {
			continue
		}
		parsed, err := s.engine.ParseTV(release.Title)
		if err != nil || len(parsed.Seasons) != 1 || len(parsed.Episodes) != 1 ||
			parsed.Seasons[0] <= 0 || parsed.Episodes[0] <= 0 {
			continue
		}
		if release.Protocol == "" {
			release.Protocol = managed.IndexerProtocol(indexer)
		}
		key := coordinates{parsed.Seasons[0], parsed.Episodes[0]}
		offers[key] = append(offers[key], NewCandidate(row.ReleaseKey, row.IndexerID, release, pendinggrab.SourceRss, row.DiscoveredAt))
	}
	if len(offers) == 0 {
		return nil
	}
	query := tx.Catalog.ItemSlot.Query().Where(itemslot.MonitoredEQ(true), itemslot.HasItemWith(
		item.KindEQ(item.KindEpisode), item.HasEpisodeInfoWith(episodeinfo.SeasonNumberGT(0)))).
		Order(itemslot.ByTitleSlotID(), itemslot.ByID())
	WithSearchSlot(query)
	slots, err := query.All(ctx)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	type scope struct{ placement, season int64 }
	batches := map[scope][]Candidate{}
	var order []scope
	for _, slot := range slots {
		if !EligibleSearch(slot, now) {
			continue
		}
		info := slot.Edges.Item.Edges.EpisodeInfo
		candidates := offers[coordinates{info.SeasonNumber, info.EpisodeNumber}]
		if len(candidates) == 0 {
			continue
		}
		key := scope{slot.TitleSlotID, info.SeasonID}
		if _, exists := batches[key]; !exists {
			order = append(order, key)
		}
		batches[key] = append(batches[key], candidates...)
	}
	for _, key := range order {
		if _, err := s.Autograb(ctx, tx, key.placement, key.season, grabdecision.SourceRss, batches[key], now); err != nil {
			return err
		}
	}
	return nil
}
