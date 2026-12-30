package pcdstore

import (
	"context"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/store"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/merge"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdpull"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// TestPcdPullNotificationHooks checks when a pull runs its notification
// hooks (PRF-109): once per blocked spell, and only for new conflicts.
func TestPcdPullNotificationHooks(t *testing.T) {
	eachEngine(t, func(t *testing.T, config store.DatabaseConfig) {
		ctx := t.Context()
		s := openTestStore(t, ctx, t.TempDir(), config)
		db, err := s.LinkPcdDatabase(ctx, PcdLinkSpec{Name: "Synthetic", ShortName: "syn", RepoURL: "https://example.test/db",
			Branch: "v2", Strategy: merge.StrategyAsk})
		pcdCheck(t, err)

		blocked := 0
		fail := func(isBlocked bool) {
			t.Helper()
			_, err := s.RecordPcdPullFailure(ctx, PcdPullFailure{DatabaseID: db, Trigger: pcdpull.TriggerSchedule, Blocked: isBlocked,
				Error: "synthetic", OnBlocked: func(context.Context, *store.Tx, *ent.PcdDatabase) error { blocked++; return nil }})
			pcdCheck(t, err)
		}
		var conflicts []PcdNewConflicts
		pull := func(commit, desc string) {
			t.Helper()
			pin, err := s.ReadPcdPin(ctx, db)
			pcdCheck(t, err)
			_, err = s.ApplyPcdPull(ctx, PcdPullApply{DatabaseID: db, ExpectedPinRevision: pin.Revision, Trigger: pcdpull.TriggerManual,
				Commit: commit, AppliedOps: []model.PcdAppliedOp{}, Docs: []PcdPullDoc{pullDoc(t, merge.AggregateCustomFormat, "HDR",
					map[string]string{"description": `"` + desc + `"`, "include_in_rename": "false"}, nil)},
				OnNewConflicts: func(_ context.Context, _ *store.Tx, _ *ent.PcdDatabase, c PcdNewConflicts) error {
					conflicts = append(conflicts, c)
					return nil
				}})
			pcdCheck(t, err)
		}

		fail(false)
		fail(true)
		fail(true)
		fail(false)
		fail(true)
		if blocked != 1 {
			t.Fatalf("blocked hook ran %d times", blocked)
		}

		pull("c1", "one")
		id := s.Catalog.PcdEntity.Query().OnlyIDX(ctx)
		state, err := s.ReadPcdEntity(ctx, id)
		pcdCheck(t, err)
		candidate := map[string]merge.Value{}
		for k, v := range state.Upstream {
			candidate[k] = v
		}
		candidate["description"] = pcdValue(t, `"mine"`)
		pcdCheck(t, s.Transact(ctx, func(tx *store.Tx) error {
			_, err := s.EditPcdEntity(ctx, tx, PcdEdit{EntityID: id, ExpectedRevision: state.Revision, Layer: merge.LayerLocal, Candidate: candidate})
			return err
		}))
		pull("c2", "two")
		pull("c3", "three")
		if len(conflicts) != 1 || conflicts[0].Count != 1 || conflicts[0].Commit != "c2" || conflicts[0].Entity == nil || conflicts[0].Entity.ID != id {
			t.Fatalf("conflicts = %+v", conflicts)
		}

		fail(true)
		if blocked != 2 {
			t.Fatalf("blocked hook ran %d times after an applied pull", blocked)
		}
	})
}
