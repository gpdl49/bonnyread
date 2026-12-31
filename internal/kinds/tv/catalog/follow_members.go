package catalog

import (
	"context"
	"strconv"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/domain/library/monitoring"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/follow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/searchintent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
)

func applyNewFollowMembers(ctx context.Context, tx *store.Tx, seriesID int64, addedSeasons, addedEpisodes []string, hadMembers bool, now time.Time) error {
	if len(addedSeasons)+len(addedEpisodes) == 0 {
		return nil
	}
	placements, err := tx.Catalog.TitleSlot.Query().Where(titleslot.HasTitleWith(title.EntityIDEQ(seriesID))).WithTitle().All(ctx)
	if err != nil || len(placements) == 0 {
		return err
	}
	seasonIDs, err := parseFollowIDs(addedSeasons)
	if err != nil {
		return err
	}
	episodeIDs, err := parseFollowIDs(addedEpisodes)
	if err != nil {
		return err
	}
	episodes, err := tx.Catalog.Item.Query().Where(item.IDIn(episodeIDs...)).WithEpisodeInfo().All(ctx)
	if err != nil {
		return err
	}
	scopes := append([]int64{seriesID}, seasonIDs...)
	for _, ep := range episodes {
		scopes = append(scopes, ep.Edges.EpisodeInfo.SeasonID)
	}
	follows, err := tx.Catalog.Follow.Query().Where(follow.EntityIDIn(scopes...)).All(ctx)
	if err != nil {
		return err
	}
	type key struct {
		node int64
		slot string
	}
	policies := map[key]*ent.Follow{}
	for _, row := range follows {
		policies[key{row.EntityID, row.SlotDefinitionID}] = row
	}
	for _, placement := range placements {
		parent := policies[key{seriesID, placement.SlotDefinitionID}]
		for _, seasonID := range seasonIDs {
			if parent == nil || policies[key{seasonID, placement.SlotDefinitionID}] != nil {
				continue
			}
			season, err := tx.Catalog.Entity.Get(ctx, seasonID)
			if err != nil {
				return err
			}
			includeSpecials := placement.Edges.Title.IncludeSpecials
			if season.Number == nil || *season.Number == 0 && !includeSpecials {
				continue
			}
			row, _, err := EnsureTVFollow(ctx, tx, seasonID, placement.SlotDefinitionID, TVFollowPolicy{
				Admission: parent.Admission, Monitor: parent.Monitor, SearchOnAdd: parent.SearchOnAdd,
			}, includeSpecials)
			if err != nil {
				return err
			}
			policies[key{seasonID, placement.SlotDefinitionID}] = row
		}
		var late []string
		for _, ep := range episodes {
			info := ep.Edges.EpisodeInfo
			policy := policies[key{info.SeasonID, placement.SlotDefinitionID}]
			if policy == nil {
				policy = parent
			}
			if policy == nil || info.SeasonNumber == 0 && !placement.Edges.Title.IncludeSpecials {
				continue
			}
			held := hadMembers && ep.ReleaseAt != nil && ep.ReleaseAt.Before(now.AddDate(0, 0, -14))
			slot, added, err := applyFollowEpisode(ctx, tx, placement, ep, policy, held)
			if err != nil {
				return err
			}
			if added && held {
				late = append(late, strconv.FormatInt(ep.ID, 10))
			}
			if added && !held && slot.Monitored && placement.Monitored && policy.SearchOnAdd && ep.ReleaseAt != nil {
				released := *ep.ReleaseAt
				if ep.RuntimeMin != nil {
					released = released.Add(time.Duration(*ep.RuntimeMin) * time.Minute)
				}
				if !released.After(now) {
					_, err := managed.EnqueueSearchIntent(ctx, tx, managed.SearchIntentInput{
						ItemID: ep.ID, Slot: placement.SlotDefinitionID, Lane: searchintent.LaneAdded, Reason: "follow",
					})
					if err != nil {
						return err
					}
				}
			}
		}
		if len(late) != 0 {
			if err := tx.Publish(ctx, "tv", "late_members.appeared", map[string]any{
				"type": "late_members.appeared", "seriesId": strconv.FormatInt(seriesID, 10), "slot": placement.SlotDefinitionID, "items": late,
			}); err != nil {
				return err
			}
		}
	}
	return nil
}

func applyFollowEpisode(ctx context.Context, tx *store.Tx, placement *ent.TitleSlot, episode *ent.Item, policy *ent.Follow, held bool) (*ent.ItemSlot, bool, error) {
	exists, err := tx.Catalog.ItemSlot.Query().Where(itemslot.ItemIDEQ(episode.ID), itemslot.TitleSlotIDEQ(placement.ID)).Exist(ctx)
	if err != nil || exists {
		return nil, false, err
	}
	slot, err := tx.Catalog.ItemSlot.Create().SetTitleSlotID(placement.ID).SetItemID(episode.ID).
		SetSlotDefinitionID(placement.SlotDefinitionID).SetMonitored(policy.Monitor == follow.MonitorAll).SetSearchHold(held).Save(ctx)
	if err != nil || !slot.Monitored {
		return slot, err == nil, err
	}
	return slot, true, monitoring.PublishChange(ctx, tx, slot, "follow")
}

func parseFollowIDs(values []string) ([]int64, error) {
	result := make([]int64, 0, len(values))
	for _, value := range values {
		id, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			return nil, err
		}
		result = append(result, id)
	}
	return result, nil
}
