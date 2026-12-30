package movie

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pendinggrab"

	"github.com/gpdl49/bonnyread/internal/domain/profiles"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/delayslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// LoadDelayPolicy resolves the delay in effect for a movie slot (PRF-073):
// the slot override, else the delay profile of the quality profile bound to
// the slot, unless that delay profile is limited to other slots, else no
// delay. profile may be nil. TitleSlot overrides and tag-scoped profiles
// are not resolved yet.
func LoadDelayPolicy(ctx context.Context, client *ent.Client, slot string, profile *ent.QualityProfile) (*evaluate.DelayPolicy, error) {
	link, err := client.DelaySlot.Query().Where(delayslot.MediaKindEQ(delayslot.MediaKindMovie), delayslot.SlotEQ(slot)).
		WithDelayProfile().Only(ctx)
	switch {
	case err == nil:
		return profiles.DelayPolicyOf(link.Edges.DelayProfile), nil
	case !ent.IsNotFound(err):
		return nil, err
	case profile == nil || profile.DelayProfileID == nil:
		return nil, nil
	}
	p, err := client.DelayProfile.Get(ctx, *profile.DelayProfileID)
	if ent.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	// A movie slot's name is its discriminator.
	if len(p.Slots) > 0 && !slices.ContainsFunc(p.Slots, func(s string) bool { return strings.EqualFold(s, slot) }) {
		return nil, nil
	}
	return profiles.DelayPolicyOf(p), nil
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
	now := time.Now()
	for _, hold := range holds {
		if err := s.ScheduleResolve(ctx, tx, hold.ItemID, hold.Slot, now); err != nil {
			return err
		}
	}
	return nil
}

// ResolveSlotHolds re-evaluates delay holds after their settings change.
func (s *Search) ResolveSlotHolds(ctx context.Context, tx *store.Tx, slots ...string) error {
	if len(slots) == 0 {
		return nil
	}
	return s.ResolveHolds(ctx, tx, tx.Catalog.PendingGrab.Query().Where(pendinggrab.SlotIn(slots...), pendinggrab.ReasonEQ(pendinggrab.ReasonDelay)))
}
