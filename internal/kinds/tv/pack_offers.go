package tv

import (
	"context"
	"slices"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexer"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// saveTVPackOffers runs behind the season search's completion fence. Private
// offers use the existing indexer search expiry and backup filtering.
func saveTVPackOffers(ctx context.Context, tx *store.Tx, jobID int64, createdAt time.Time, result evaluation.SeasonSearchResult) error {
	selected := make(map[string]bool, len(result.Selection))
	for _, pick := range result.Selection {
		selected[pick.Decision.ReleaseID] = pick.Selected && pick.Decision.Verdict == evaluate.Accept
	}
	for _, source := range result.Indexers {
		row, err := tx.Catalog.Indexer.Get(ctx, source.IndexerID)
		if ent.IsNotFound(err) {
			continue
		}
		if err != nil {
			return err
		}
		if row.Driver != indexer.DriverNewznab || !row.EnableInteractiveSearch {
			continue
		}
		var offers []model.Release
		for _, candidate := range source.Candidates {
			if slices.Contains(candidate.Decision.Reasons(), tvcatalog.TVPackCoveredGain) {
				offers = append(offers, model.Release{ID: candidate.Decision.ReleaseID, Reasons: []string{tvcatalog.TVPackCoveredGain}})
				continue
			}
			if candidate.PackRelease == nil || !selected[candidate.Decision.ReleaseID] {
				continue
			}
			release := *candidate.PackRelease
			link, err := SafeNZBURL(row, release.NZBURL)
			if err != nil || release.Protocol != model.ProtocolUsenet {
				continue
			}
			release.NZBURL = link
			offers = append(offers, release)
		}
		if len(offers) > 0 {
			if err := tx.Catalog.IndexerSearch.Create().SetSearchID(PackSearchKey(jobID, createdAt)).SetIndexerID(row.ID).
				SetExpiresAt(createdAt.Add(managed.IndexerSearchTTL)).SetReleases(offers).SetOutcome(source.Outcome).Exec(ctx); err != nil {
				return err
			}
		}
	}
	return nil
}

func PackSearchKey(jobID int64, createdAt time.Time) string {
	return workflow.SeasonOfferKey(jobID, createdAt)
}

// The creation time distinguishes a reused River ID after a logical restore.
