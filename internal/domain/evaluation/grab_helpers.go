package evaluation

import (
	"context"
	"maps"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

// FallbackTTL expires Fallback holds (EVL-079). GrabDecision rows are
// kept for decisionRetention and pruned by the evaluation.history
// housekeeper (EVL-099).
const FallbackTTL = 24 * time.Hour

// Bonnyread reason codes recorded on automatic grab decisions, additive
// under EVL-111.
const (
	// DownloadExists: a Download for the same release already exists for
	// the movie (a terminal Download that was not blocklisted).
	DownloadExists = "DownloadExists"
	// UntrustedNZBOrigin mirrors the search verdict reason: the release has
	// no NZB link on the indexer's origin.
	UntrustedNZBOrigin = "untrusted_nzb_origin"
)

func DelayParams(d evaluate.Decision) map[string]any {
	for _, f := range d.Findings {
		if f.Code == evaluate.Availability && f.Outcome == evaluate.Defer {
			params := maps.Clone(f.Params)
			params["code"] = string(f.Code)
			return params
		}
	}
	for _, f := range d.Findings {
		if f.Code == evaluate.Delay && f.Outcome == evaluate.Defer {
			return map[string]any{"code": string(evaluate.Delay), "until": f.Params["until"],
				"protocol": f.Params["protocol"], "delaySeconds": f.Params["delaySeconds"]}
		}
	}
	return nil
}

func DeleteHold(ctx context.Context, tx *store.Tx, hold *ent.PendingGrab) error {
	if hold == nil {
		return nil
	}
	err := tx.Catalog.PendingGrab.DeleteOneID(hold.ID).Exec(ctx)
	if ent.IsNotFound(err) {
		return nil
	}
	return err
}
