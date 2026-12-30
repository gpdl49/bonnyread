package feedmatch

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// RecordAmbiguous saves the rejection on the discovery record. Zero denotes
// a release-level decision, since ambiguity leaves no target title.
func RecordAmbiguous(ctx context.Context, db *ent.Client, rows []*ent.IndexerDiscoveredRelease) error {
	for _, row := range rows {
		current, err := db.IndexerDiscoveredRelease.Get(ctx, row.ID)
		if ent.IsNotFound(err) {
			continue
		}
		if err != nil {
			return err
		}
		if current.Verdicts == nil {
			current.Verdicts = map[int]model.Release{}
		}
		current.Verdicts[0] = model.Release{ID: row.ReleaseKey, Title: row.Release.Title, Reasons: []string{AmbiguousTitle}}
		if err := current.Update().SetVerdicts(current.Verdicts).Exec(ctx); err != nil {
			return err
		}
	}
	return nil
}
