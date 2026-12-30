package pcdstore

import (
	"errors"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/store"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/merge"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcddatabase"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdentity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdpull"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// pullDoc is a synthetic decoded aggregate. refs maps a path to the name
// of a custom format whose id becomes the value.
func pullDoc(t *testing.T, kind merge.Aggregate, name string, fields map[string]string, refs map[string]string) PcdPullDoc {
	t.Helper()
	return PcdPullDoc{Kind: kind, Name: name, Encode: func(resolve PcdResolver) (map[string]merge.Value, []model.PcdProblem, error) {
		out := map[string]merge.Value{"name": pcdValue(t, `"`+name+`"`)}
		for path, raw := range fields {
			out[path] = pcdValue(t, raw)
		}
		var problems []model.PcdProblem
		for path, cf := range refs {
			id, ok := resolve(merge.AggregateCustomFormat, cf)
			if !ok {
				problems = append(problems, model.PcdProblem{Code: "reference_missing", Path: path})
				continue
			}
			out[strings.ReplaceAll(path, "{id}", itoa(id))] = pcdValue(t, "10")
		}
		return out, problems, nil
	}}
}

func itoa(id int64) string {
	b := []byte{}
	for id > 0 {
		b = append([]byte{byte('0' + id%10)}, b...)
		id /= 10
	}
	return string(b)
}

func applyPull(t *testing.T, s *testStore, db int64, commit string, renames []model.PcdRename, docs ...PcdPullDoc) PcdPullResult {
	t.Helper()
	pin, err := s.ReadPcdPin(t.Context(), db)
	pcdCheck(t, err)
	got, err := s.ApplyPcdPull(t.Context(), PcdPullApply{
		DatabaseID: db, ExpectedPinRevision: pin.Revision, Trigger: pcdpull.TriggerManual, Commit: commit,
		AppliedOps: pcdTestOps, Manifest: `{"name":"syn"}`, SchemaVersion: "1.1.0", Docs: docs, Renames: renames,
		Tree:       PcdTree{Commit: commit, Files: map[string][]byte{"pcd.json": []byte(`{"name":"syn"}`), "ops/1.sql": []byte(commit)}},
		Dependency: &PcdDependencyTree{URL: "https://github.com/dictionarry-hub/schema", Tag: "1.1.0", PcdTree: PcdTree{Commit: "s1", Files: map[string][]byte{"ops/0.schema.sql": []byte("CREATE TABLE x (id INTEGER)")}}},
	})
	pcdCheck(t, err)
	return got
}

func TestPcdPullLifecycle(t *testing.T) {
	eachEngine(t, func(t *testing.T, config store.DatabaseConfig) {
		ctx := t.Context()
		s := openTestStore(t, ctx, t.TempDir(), config)
		db, err := s.LinkPcdDatabase(ctx, PcdLinkSpec{Name: "Synthetic", ShortName: "syn", RepoURL: "https://example.test/db", Branch: "v2"})
		pcdCheck(t, err)
		if _, err := s.LinkPcdDatabase(ctx, PcdLinkSpec{Name: "Other", ShortName: "oth", RepoURL: "https://example.test/o", Priority: 1}); !errors.Is(err, ErrPcdPriorityTaken) {
			t.Fatalf("duplicate priority = %v", err)
		}
		second, err := s.LinkPcdDatabase(ctx, PcdLinkSpec{Name: "Other", ShortName: "oth", RepoURL: "https://example.test/o"})
		pcdCheck(t, err)
		if row := s.Catalog.PcdDatabase.GetX(ctx, second); *row.Priority != 2 {
			t.Fatalf("default priority = %d", *row.Priority)
		}

		hdr := func(desc string) PcdPullDoc {
			return pullDoc(t, merge.AggregateCustomFormat, "HDR", map[string]string{"description": `"` + desc + `"`, "include_in_rename": "false"}, nil)
		}
		x265 := pullDoc(t, merge.AggregateCustomFormat, "x265 (HD)", map[string]string{"include_in_rename": "true"}, nil)
		gone := pullDoc(t, merge.AggregateCustomFormat, "Gone", map[string]string{"include_in_rename": "false"}, nil)
		kept := pullDoc(t, merge.AggregateCustomFormat, "Kept", map[string]string{"include_in_rename": "false"}, nil)
		profile := pullDoc(t, merge.AggregateQualityProfile, "1080p", map[string]string{"upgrade_score_increment": "1", "items": pcdItems}, map[string]string{"scores[{id}][*]": "x265 (HD)"})

		first := applyPull(t, s, db, "c1", nil, hdr("one"), x265, gone, kept, profile)
		if first.Status != pcdpull.StatusApplied || first.Stats.Added != 5 || first.Pin.Commit != "c1" {
			t.Fatalf("first pull = %+v", first)
		}
		ids := map[string]int64{}
		for _, e := range s.Catalog.PcdEntity.Query().AllX(ctx) {
			ids[e.Name] = e.ID
		}
		// The profile doc references the custom format by id (PRF-021).
		p, err := s.ReadPcdEntity(ctx, ids["1080p"])
		pcdCheck(t, err)
		if _, ok := p.Upstream["scores["+itoa(ids["x265 (HD)"])+"][*]"]; !ok {
			t.Fatalf("profile doc = %v", p.Upstream)
		}

		// PRF-027: the same commit again is a no-op.
		again := applyPull(t, s, db, "c1", nil, hdr("one"))
		if again.Status != pcdpull.StatusNoChange || again.Pin.Revision != first.Pin.Revision {
			t.Fatalf("same-commit pull = %+v", again)
		}

		// A local override on HDR and on Kept, then upstream changes HDR,
		// renames x265, removes Gone and Kept.
		for _, name := range []string{"HDR", "Kept"} {
			state, err := s.ReadPcdEntity(ctx, ids[name])
			pcdCheck(t, err)
			candidate := map[string]merge.Value{}
			for k, v := range state.Upstream {
				candidate[k] = v
			}
			candidate["include_in_rename"] = pcdValue(t, "true")
			pcdCheck(t, s.Transact(ctx, func(tx *store.Tx) error {
				_, err := s.EditPcdEntity(ctx, tx, PcdEdit{EntityID: ids[name], ExpectedRevision: state.Revision, Layer: merge.LayerLocal, Candidate: candidate})
				return err
			}))
		}
		renamed := pullDoc(t, merge.AggregateCustomFormat, "x265 (1080p)", map[string]string{"include_in_rename": "true"}, nil)
		profile2 := pullDoc(t, merge.AggregateQualityProfile, "1080p", map[string]string{"upgrade_score_increment": "1", "items": pcdItems}, map[string]string{"scores[{id}][*]": "x265 (1080p)"})
		rename := []model.PcdRename{{Kind: "custom_format", OldName: "x265 (HD)", NewName: "x265 (1080p)", Journal: true}}
		res := applyPull(t, s, db, "c2", rename, hdr("two"), renamed, profile2)
		if res.Stats.Changed != 2 || res.Stats.Unchanged != 1 || res.Stats.Removed != 1 || res.Stats.Detached != 1 || len(res.Stats.Renames) != 1 {
			t.Fatalf("second pull stats = %+v", res.Stats)
		}
		x := s.Catalog.PcdEntity.GetX(ctx, ids["x265 (HD)"])
		if x.Name != "x265 (1080p)" || !x.UpstreamPresent {
			t.Fatalf("renamed entity = %+v", x)
		}
		// The profile references the CF by id, so its doc is unchanged.
		if pp := s.Catalog.PcdEntity.GetX(ctx, ids["1080p"]); pp.Revision != 1 {
			t.Fatalf("profile revision after a CF rename = %d", pp.Revision)
		}
		if g := s.Catalog.PcdEntity.GetX(ctx, ids["Gone"]); g.UpstreamPresent || g.Origin != pcdentity.OriginUpstream {
			t.Fatalf("tombstoned = %+v", g)
		}
		if k := s.Catalog.PcdEntity.GetX(ctx, ids["Kept"]); k.UpstreamPresent || k.Origin != pcdentity.OriginDetached {
			t.Fatalf("detached = %+v", k)
		}
		// PRF-047: the detached entity holds its last effective doc as a
		// local create, and is editable as one.
		kd, err := s.ReadPcdEntity(ctx, ids["Kept"])
		pcdCheck(t, err)
		if kd.Create == nil || len(kd.Patches) != 0 || kd.Create.Doc["include_in_rename"] != pcdValue(t, "true") || kd.Create.Patch.Layer != merge.LayerLocal {
			t.Fatalf("detached state = %+v", kd)
		}
		edited := map[string]merge.Value{}
		for k, v := range kd.Create.Doc {
			edited[k] = v
		}
		edited["description"] = pcdValue(t, `"mine"`)
		pcdCheck(t, s.Transact(ctx, func(tx *store.Tx) error {
			_, err := s.EditPcdEntity(ctx, tx, PcdEdit{EntityID: ids["Kept"], ExpectedRevision: kd.Revision, Layer: merge.LayerLocal, Candidate: edited})
			return err
		}))
		if kd, _ = s.ReadPcdEntity(ctx, ids["Kept"]); kd.Create.Doc["description"] != pcdValue(t, `"mine"`) || kd.Origin != pcdentity.OriginDetached {
			t.Fatalf("edited detached = %+v", kd)
		}
		h, err := s.ReadPcdEntity(ctx, ids["HDR"])
		pcdCheck(t, err)
		if h.Upstream["description"] != pcdValue(t, `"two"`) || len(h.Patches) != 1 || h.Patches[0].State != merge.StateActive {
			t.Fatalf("HDR after upstream change = %+v", h)
		}

		// Re-adding Kept re-attaches it (PRF-048); an equal-content rename
		// of HDR is inferred (PRF-030).
		hdrMoved := pullDoc(t, merge.AggregateCustomFormat, "HDR10", map[string]string{"description": `"two"`, "include_in_rename": "false"}, nil)
		res = applyPull(t, s, db, "c3", nil, hdrMoved, renamed, profile2, kept)
		if k := s.Catalog.PcdEntity.GetX(ctx, ids["Kept"]); !k.UpstreamPresent || k.Origin != pcdentity.OriginUpstream {
			t.Fatalf("re-attached = %+v", k)
		}
		// Under override the user's values win as patches on the re-added
		// upstream doc (PRF-048).
		if kr, _ := s.ReadPcdEntity(ctx, ids["Kept"]); kr.Create != nil || len(kr.Patches) != 2 {
			t.Fatalf("re-attached state = %+v", kr)
		}
		if hm := s.Catalog.PcdEntity.GetX(ctx, ids["HDR"]); hm.Name != "HDR10" || len(res.Stats.Renames) != 1 || res.Stats.Renames[0].Journal {
			t.Fatalf("inferred rename = %+v, stats %+v", hm, res.Stats)
		}

		// Events, tied to their pulls (07-profiles §4 PcdEvent).
		events, next, err := s.ListPcdEvents(ctx, PcdEventFilter{DatabaseID: db, Limit: 50})
		pcdCheck(t, err)
		counts := map[string]int{}
		for _, e := range events {
			counts[string(e.Type)]++
			if e.PullID == nil {
				t.Fatalf("event %+v has no pull", e)
			}
		}
		if next != 0 || counts["applied"] != 3 || counts["renamed"] != 2 || counts["detached"] != 1 || counts["rebased"] != 1 || len(events) != 7 {
			t.Fatalf("events = %v (next %d)", counts, next)
		}
		page, next, err := s.ListPcdEvents(ctx, PcdEventFilter{DatabaseID: db, EntityID: ids["Kept"], Limit: 2})
		pcdCheck(t, err)
		if len(page) != 2 || page[0].Type != "rebased" || page[1].Type != "detached" || next != 0 {
			t.Fatalf("Kept events = %+v next %d", page, next)
		}

		// Stored trees (PRF-018, PRF-011).
		files, ok, err := s.LoadPcdTree(ctx, db, "c3")
		pcdCheck(t, err)
		if !ok || string(files["ops/1.sql"]) != "c3" {
			t.Fatalf("tree = %v %v", ok, files)
		}
		if _, ok, _ := s.LoadPcdTree(ctx, db, "c1"); ok {
			t.Fatal("an old tree is still stored")
		}
		commit, dep, ok, err := s.LoadPcdDependency(ctx, "https://github.com/dictionarry-hub/schema", "1.1.0")
		pcdCheck(t, err)
		if !ok || commit != "s1" || len(dep) != 1 {
			t.Fatalf("dependency = %v %s %v", ok, commit, dep)
		}

		// A blocked pull keeps the pin (PRF-024).
		_, err = s.RecordPcdPullFailure(ctx, PcdPullFailure{DatabaseID: db, Trigger: pcdpull.TriggerSchedule, Blocked: true, File: "ops/9.bad.sql", Error: "no such table"})
		pcdCheck(t, err)
		row := s.Catalog.PcdDatabase.GetX(ctx, db)
		if row.Health != pcddatabase.HealthUpdateBlocked || *row.PinnedCommit != "c3" || !strings.Contains(*row.LastError, "ops/9.bad.sql") {
			t.Fatalf("blocked database = %+v", row)
		}
		pulls, _, err := s.ListPcdPulls(ctx, db, 0, 10)
		pcdCheck(t, err)
		if len(pulls) != 5 || pulls[0].Status != pcdpull.StatusBlocked || pulls[0].Stats.File != "ops/9.bad.sql" {
			t.Fatalf("pulls = %d, newest %+v", len(pulls), pulls[0])
		}
		// A later successful pull clears the health.
		applyPull(t, s, db, "c4", nil, hdrMoved, renamed, profile2, kept)
		if row := s.Catalog.PcdDatabase.GetX(ctx, db); row.Health != pcddatabase.HealthOk || row.LastError != nil {
			t.Fatalf("recovered database = %+v", row)
		}
		// A stale pin revision is refused.
		_, err = s.ApplyPcdPull(ctx, PcdPullApply{DatabaseID: db, ExpectedPinRevision: 1, Trigger: pcdpull.TriggerManual, Commit: "c5"})
		if !errors.Is(err, ErrPcdStalePin) {
			t.Fatalf("stale pull = %v", err)
		}
	})
}
