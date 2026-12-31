package profiles

import (
	"context"
	"slices"
	"strings"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/delayslot"
)

// ResolveDelay reads the placement override, the slot binding, and then the
// quality profile's delay from the same catalog snapshot as evaluation.
func ResolveDelay(ctx context.Context, client *ent.Client, kind delayslot.MediaKind, slot string, placement *ent.TitleSlot, profile *ent.QualityProfile) (*evaluate.DelayPolicy, error) {
	if placement != nil && placement.DelayProfileOverrideID != nil {
		row, err := client.DelayProfile.Get(ctx, *placement.DelayProfileOverrideID)
		if !ent.IsNotFound(err) {
			return DelayPolicyOf(row), err
		}
	}
	link, err := client.DelaySlot.Query().Where(delayslot.MediaKindEQ(kind), delayslot.SlotEQ(slot)).
		WithDelayProfile().Only(ctx)
	if !ent.IsNotFound(err) {
		if err != nil {
			return nil, err
		}
		return DelayPolicyOf(link.Edges.DelayProfile), nil
	}
	if profile == nil || profile.DelayProfileID == nil {
		return nil, nil
	}
	row, err := client.DelayProfile.Get(ctx, *profile.DelayProfileID)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	if len(row.Slots) > 0 && !slices.ContainsFunc(row.Slots, func(name string) bool { return strings.EqualFold(name, slot) }) {
		return nil, nil
	}
	return DelayPolicyOf(row), nil
}
