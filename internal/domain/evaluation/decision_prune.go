package evaluation

import (
	"context"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/housekeeping"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/blocklist"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/grabdecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/releasedecision"
)

// BlocklistExpiration implements DLD-091. All first-live Usenet failures
// are permanent. Future torrent callers can indicate a public torrent.
func BlocklistExpiration(protocol blocklist.Protocol, public bool, reason string, now time.Time) *time.Time {
	if protocol == blocklist.ProtocolTorrent && public && reason == "no_progress" {
		expires := now.UTC().AddDate(0, 0, 30)
		return &expires
	}
	return nil
}

// PruneEvaluationHistory removes expired blocklist entries, and release and
// grab decisions older than DecisionRetention. It runs as the
// evaluation.history housekeeper.
func PruneEvaluationHistory(ctx context.Context, tx *store.Tx, now time.Time) (int, error) {
	expired, err := tx.Catalog.Blocklist.Delete().Where(blocklist.ExpiresAtLTE(now)).Exec(ctx)
	if err != nil {
		return 0, err
	}
	if expired > 0 {
		if err := tx.Publish(ctx, "profiles", "profiles.changed", map[string]any{"type": "profiles.changed", "kind": "blocklist", "action": "pruned"}); err != nil {
			return 0, err
		}
	}
	cutoff := now.Add(-DecisionRetention)
	decisions, err := tx.Catalog.ReleaseDecision.Delete().Where(releasedecision.CreatedAtLTE(cutoff)).Exec(ctx)
	if err != nil {
		return 0, err
	}
	grabs, err := tx.Catalog.GrabDecision.Delete().Where(grabdecision.CreatedAtLTE(cutoff)).Exec(ctx)
	return expired + decisions + grabs, err
}

func RegisterHistoryPrune(register housekeeping.RegisterTask, db *store.Store, now func() time.Time) error {
	return register("evaluation.history", 5*time.Minute, func(ctx context.Context) (housekeeping.Result, error) {
		var deleted int
		err := db.Transact(ctx, func(tx *store.Tx) error {
			n, err := PruneEvaluationHistory(ctx, tx, now())
			deleted = n
			return err
		})
		return housekeeping.Result{Deleted: deleted}, err
	})
}
