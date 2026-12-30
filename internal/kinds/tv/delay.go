package tv

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/domain/profiles"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/delayslot"
)

// LoadDelayPolicy resolves the delay of a TV placement (PRF-073): the
// placement's override, else its slot definition's link, else no delay.
func LoadDelayPolicy(ctx context.Context, client *ent.Client, placement *ent.TitleSlot) (*evaluate.DelayPolicy, error) {
	if id := placement.DelayProfileOverrideID; id != nil {
		profile, err := client.DelayProfile.Get(ctx, *id)
		if err == nil || !ent.IsNotFound(err) {
			return profiles.DelayPolicyOf(profile), err
		}
	}
	link, err := client.DelaySlot.Query().Where(delayslot.MediaKindEQ(delayslot.MediaKindTv), delayslot.SlotEQ(placement.SlotDefinitionID)).
		WithDelayProfile().Only(ctx)
	if ent.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return profiles.DelayPolicyOf(link.Edges.DelayProfile), nil
}
