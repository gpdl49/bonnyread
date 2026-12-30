package pcdstore

import (
	"context"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/store"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/merge"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdentity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdpull"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// TestPcdPreviewPull: a preview reports the aggregates and fields a pull
// would change and the conflicts ask would leave pending, and changes
// nothing (PRF-094).
func TestPcdPreviewPull(t *testing.T) {
	eachEngine(t, func(t *testing.T, config store.DatabaseConfig) {
		ctx := t.Context()
		s := openTestStore(t, ctx, t.TempDir(), config)
		db, err := s.LinkPcdDatabase(ctx, PcdLinkSpec{Name: "Synthetic", ShortName: "syn", RepoURL: "https://example.test/db", Strategy: merge.StrategyAsk})
		pcdCheck(t, err)
		hdr := func(desc string) PcdPullDoc {
			return pullDoc(t, merge.AggregateCustomFormat, "HDR", map[string]string{"description": `"` + desc + `"`, "include_in_rename": "false"}, nil)
		}
		cf := func(name string) PcdPullDoc {
			return pullDoc(t, merge.AggregateCustomFormat, name, map[string]string{"include_in_rename": "false"}, nil)
		}
		applyPull(t, s, db, "c1", nil, hdr("one"), cf("Gone"), cf("Same"))
		ids := map[string]int64{}
		for _, e := range s.Catalog.PcdEntity.Query().AllX(ctx) {
			ids[e.Name] = e.ID
		}
		// A local description on HDR conflicts with upstream's new one under ask.
		state, err := s.ReadPcdEntity(ctx, ids["HDR"])
		pcdCheck(t, err)
		candidate := map[string]merge.Value{}
		for k, v := range state.Upstream {
			candidate[k] = v
		}
		candidate["description"] = pcdValue(t, `"mine"`)
		pcdCheck(t, s.Transact(ctx, func(tx *store.Tx) error {
			_, err := s.EditPcdEntity(ctx, tx, PcdEdit{EntityID: ids["HDR"], ExpectedRevision: state.Revision, Layer: merge.LayerLocal, Candidate: candidate})
			return err
		}))
		pinBefore, err := s.ReadPcdPin(ctx, db)
		pcdCheck(t, err)
		entitiesBefore := s.Catalog.PcdEntity.Query().CountX(ctx)
		pullsBefore := s.Catalog.PcdPull.Query().CountX(ctx)

		var hooked []int
		preview, err := s.PreviewPcdPull(ctx, PcdPullApply{
			DatabaseID: db, Trigger: pcdpull.TriggerManual, Commit: "c2", AppliedOps: pcdTestOps, Manifest: `{"name":"syn"}`, SchemaVersion: "1.1.0",
			Docs: []PcdPullDoc{hdr("two"), cf("Same"), pullDoc(t, merge.AggregateCustomFormat, "New", map[string]string{"include_in_rename": "true"}, nil)},
			Tree: PcdTree{Commit: "c2", Files: map[string][]byte{"pcd.json": []byte(`{"name":"syn"}`), "ops/1.sql": []byte("c2")}},
			Dependency: &PcdDependencyTree{URL: "https://github.com/dictionarry-hub/schema", Tag: "1.1.0",
				PcdTree: PcdTree{Commit: "s1", Files: map[string][]byte{"ops/0.schema.sql": []byte("CREATE TABLE x (id INTEGER)")}}},
		}, PcdPreviewHooks{
			Before: func(ctx context.Context, tx *store.Tx) error {
				hooked = append(hooked, tx.Catalog.PcdEntity.Query().CountX(ctx))
				return nil
			},
			After: func(ctx context.Context, tx *store.Tx) error {
				hooked = append(hooked, tx.Catalog.PcdEntity.Query().CountX(ctx))
				return nil
			},
		})
		pcdCheck(t, err)
		if preview.Commit != "c2" || preview.FromCommit != "c1" || preview.Stats.Added != 1 || preview.Stats.Changed != 1 || preview.Stats.Removed != 1 {
			t.Fatalf("preview = %+v", preview)
		}
		if len(hooked) != 2 || hooked[0] != entitiesBefore || hooked[1] != entitiesBefore+1 {
			t.Fatalf("hook counts = %v, want %d then %d", hooked, entitiesBefore, entitiesBefore+1)
		}
		byName := map[string]model.PcdPreviewChange{}
		for _, c := range preview.Changes {
			byName[c.Name] = c
		}
		if len(preview.Changes) != 3 || byName["New"].Change != "added" || byName["Gone"].Change != "removed" || byName["HDR"].Change != "changed" {
			t.Fatalf("changes = %+v", preview.Changes)
		}
		if f := byName["HDR"].Fields; len(f) != 1 || f[0].Path != "description" || string(f[0].Before) != `"one"` || string(f[0].After) != `"two"` {
			t.Fatalf("HDR fields = %+v", f)
		}
		if len(preview.Conflicts) != 1 || preview.Conflicts[0].Name != "HDR" || preview.Conflicts[0].Path != "description" || preview.Conflicts[0].Layer != "local" {
			t.Fatalf("conflicts = %+v", preview.Conflicts)
		}

		// Nothing changed.
		pinAfter, err := s.ReadPcdPin(ctx, db)
		pcdCheck(t, err)
		if pinAfter.Commit != pinBefore.Commit || pinAfter.Revision != pinBefore.Revision || s.Catalog.PcdEntity.Query().CountX(ctx) != entitiesBefore || s.Catalog.PcdPull.Query().CountX(ctx) != pullsBefore {
			t.Fatalf("preview changed state: pin %+v → %+v", pinBefore, pinAfter)
		}
		if g := s.Catalog.PcdEntity.GetX(ctx, ids["Gone"]); !g.UpstreamPresent || g.Origin != pcdentity.OriginUpstream {
			t.Fatalf("Gone after preview = %+v", g)
		}

		pcdCheck(t, s.StorePcdUpdatePreview(ctx, db, preview))
		if got := s.Catalog.PcdDatabase.GetX(ctx, db).UpdatePreview; got == nil || got.Commit != "c2" || len(got.Changes) != 3 {
			t.Fatalf("stored preview = %+v", got)
		}
	})
}
