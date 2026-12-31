package movie

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/platform/store"

	"github.com/gpdl49/bonnyread/internal/domain/profiles"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/delayslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func LoadDelayPolicy(ctx context.Context, client *ent.Client, slot string, profile *ent.QualityProfile, placements ...*ent.TitleSlot) (*evaluate.DelayPolicy, error) {
	var placement *ent.TitleSlot
	if len(placements) > 0 {
		placement = placements[0]
	}
	return profiles.ResolveDelay(ctx, client, delayslot.MediaKindMovie, slot, placement, profile)
}

func ProtocolOf(protocol model.ReleaseProtocol) string {
	if protocol == model.ProtocolTorrent {
		return string(model.ProtocolTorrent)
	}
	return string(model.ProtocolUsenet)
}

// ResolveHolds schedules the movie resolve job of each matching hold.
func (s *Search) ResolveHolds(ctx context.Context, tx *store.Tx, query *ent.PendingGrabQuery) error {
	holds, err := query.All(ctx)
	if err != nil {
		return err
	}
	now := s.clock()
	type slotKey struct {
		item int64
		slot string
	}
	seen := make(map[slotKey]struct{})
	for _, hold := range holds {
		key := slotKey{item: hold.ItemID, slot: hold.Slot}
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		if err := s.ScheduleResolve(ctx, tx, hold.ItemID, hold.Slot, now); err != nil {
			return err
		}
	}
	return nil
}
