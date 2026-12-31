package tv

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/domain/profiles"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/delayslot"
)

func LoadDelayPolicy(ctx context.Context, client *ent.Client, placement *ent.TitleSlot) (*evaluate.DelayPolicy, error) {
	var profile *ent.QualityProfile
	if placement.QualityProfileID > 0 {
		var err error
		profile, err = client.QualityProfile.Get(ctx, placement.QualityProfileID)
		if err != nil {
			return nil, err
		}
	}
	return profiles.ResolveDelay(ctx, client, delayslot.MediaKindTv, placement.SlotDefinitionID, placement, profile)
}

func originalSeriesLanguage(ctx context.Context, catalog *ent.Client, seriesID int64) (string, error) {
	info, err := catalog.SeriesInfo.Get(ctx, seriesID)
	if ent.IsNotFound(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return info.OriginalLanguage, nil
}
