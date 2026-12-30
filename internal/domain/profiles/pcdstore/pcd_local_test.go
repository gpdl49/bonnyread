package pcdstore

import (
	"errors"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/store"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/merge"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/validate"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/customformat"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdentity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdpatch"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdpull"
)

func (f pcdFixture) createLocal(t *testing.T, create PcdLocalCreate) (int64, error) {
	t.Helper()
	if create.DatabaseID == 0 {
		create.DatabaseID = f.database
	}
	var id int64
	err := f.store.Transact(t.Context(), func(tx *store.Tx) error {
		var err error
		id, err = f.store.CreatePcdLocalEntity(t.Context(), tx, create)
		return err
	})
	return id, err
}

func (f pcdFixture) deleteEntity(t *testing.T, del PcdDelete) (PcdWriteResult, error) {
	t.Helper()
	var result PcdWriteResult
	err := f.store.Transact(t.Context(), func(tx *store.Tx) error {
		var err error
		result, err = f.store.DeletePcdEntity(t.Context(), tx, del)
		return err
	})
	return result, err
}

func readState(t *testing.T, s *testStore, id int64) PcdEntityState {
	t.Helper()
	state, err := s.ReadPcdEntity(t.Context(), id)
	pcdCheck(t, err)
	return state
}

func hasProblem(err error, code validate.Code) bool {
	var v *validate.Error
	if !errors.As(err, &v) {
		return false
	}
	for _, p := range v.Problems {
		if p.Code == code {
			return true
		}
	}
	return false
}

// PRF-035, PRF-050, PRF-053, PRF-056: local entities are created, edited
// and deleted in place; upstream entities take a delete patch; references
// from local entities block a delete; drafts are listed and discarded.
func TestPcdLocalAuthoring(t *testing.T) {
	eachEngine(t, func(t *testing.T, config store.DatabaseConfig) {
		ctx := t.Context()
		f := openPcd(t, config, merge.StrategyAsk)
		s := f.store

		cf := map[string]string{"name": `"Local CF"`, "include_in_rename": `false`}
		id, err := f.createLocal(t, PcdLocalCreate{Kind: merge.AggregateCustomFormat, Doc: pcdDoc(t, cf), AuthorID: "alice"})
		pcdCheck(t, err)
		state := readState(t, s, id)
		doc, ok, err := EffectivePcdDoc(state)
		pcdCheck(t, err)
		if state.Origin != pcdentity.OriginLocal || state.Create == nil || state.Create.Patch.Layer != merge.LayerLocal || !ok || doc["name"] != pcdValue(t, `"Local CF"`) {
			t.Fatalf("local entity = %+v, doc %v", state, doc)
		}
		if !s.Catalog.CustomFormat.Query().Where(customformat.PcdEntityID(id)).ExistX(ctx) {
			t.Fatal("local custom format was not materialised")
		}
		// PRF-053: names are unique case-insensitively within a kind.
		if _, err := f.createLocal(t, PcdLocalCreate{Kind: merge.AggregateCustomFormat, Doc: pcdDoc(t, cf, map[string]string{"name": `"hdr formats"`})}); !hasProblem(err, validate.CodeNameDuplicate) {
			t.Fatalf("duplicate name = %v", err)
		}
		// PRF-036: a database that is not writable takes no drafts.
		if _, err := f.createLocal(t, PcdLocalCreate{Kind: merge.AggregateCustomFormat, Layer: merge.LayerDraft, Doc: pcdDoc(t, cf, map[string]string{"name": `"Draft CF"`})}); !errors.Is(err, ErrPcdUnsupported) {
			t.Fatalf("draft on read-only = %v", err)
		}

		// Editing rewrites the create patch and renames the row.
		renamed := pcdDoc(t, cf, map[string]string{"name": `"Local CF v2"`, "description": `"edited"`})
		res, err := f.edit(t, PcdEdit{EntityID: id, ExpectedRevision: state.Revision, Layer: merge.LayerLocal, Candidate: renamed})
		pcdCheck(t, err)
		state = readState(t, s, id)
		if !res.Changed || state.Name != "Local CF v2" || state.Revision != res.Revision || state.Create.Doc["description"] != pcdValue(t, `"edited"`) {
			t.Fatalf("edited = %+v, result %+v", state, res)
		}
		if _, err := f.edit(t, PcdEdit{EntityID: id, ExpectedRevision: state.Revision - 1, Candidate: renamed}); !errors.Is(err, ErrPcdStaleRevision) {
			t.Fatalf("stale edit = %v", err)
		}

		// A local profile scoring the local format blocks deleting it.
		profileDoc := f.profileDoc("Local Profile")
		delete(profileDoc, "delay_profile")
		profileDoc[merge.ScorePath(id, "*").String()] = `25`
		profile, err := f.createLocal(t, PcdLocalCreate{Kind: merge.AggregateQualityProfile, Doc: pcdDoc(t, profileDoc)})
		pcdCheck(t, err)
		var referenced *ErrPcdReferenced
		if _, err := f.deleteEntity(t, PcdDelete{EntityID: id, ExpectedRevision: state.Revision}); !errors.As(err, &referenced) || len(referenced.Referrers) != 1 {
			t.Fatalf("referenced delete = %v", err)
		}
		pcdCheck(t, func() error {
			_, err := f.deleteEntity(t, PcdDelete{EntityID: profile, ExpectedRevision: readState(t, s, profile).Revision})
			return err
		}())
		if _, err := f.deleteEntity(t, PcdDelete{EntityID: id, ExpectedRevision: state.Revision}); err != nil {
			t.Fatal(err)
		}
		if a, b, c := s.Catalog.PcdEntity.Query().Where(pcdentity.ID(id)).ExistX(ctx), s.Catalog.PcdPatch.Query().Where(pcdpatch.EntityID(id)).ExistX(ctx),
			s.Catalog.CustomFormat.Query().Where(customformat.Name("syn/Local CF v2")).ExistX(ctx); a || b || c {
			t.Fatalf("local delete left rows behind: entity %v patches %v format %v", a, b, c)
		}

		// An upstream entity takes an entity-level delete patch; it leaves
		// the effective set and refuses edits until the patch goes.
		peer := readState(t, s, f.peer)
		res, err = f.deleteEntity(t, PcdDelete{EntityID: f.peer, ExpectedRevision: peer.Revision, AuthorID: "bob"})
		pcdCheck(t, err)
		peer = readState(t, s, f.peer)
		if _, ok, _ := EffectivePcdDoc(peer); ok || peer.Delete == nil || peer.Delete.Patch.Layer != merge.LayerLocal || res.Revision != peer.Revision {
			t.Fatalf("upstream delete = %+v", peer)
		}
		if _, err := f.edit(t, PcdEdit{EntityID: f.peer, ExpectedRevision: peer.Revision, Layer: merge.LayerLocal, Candidate: peer.Upstream}); err == nil {
			t.Fatal("edit of a deleted entity succeeded")
		}
		if again, err := f.deleteEntity(t, PcdDelete{EntityID: f.peer, ExpectedRevision: peer.Revision}); err != nil || again.Changed {
			t.Fatalf("repeat delete = %+v, %v", again, err)
		}

		// Drafts need a writable database.
		pcdCheck(t, s.Catalog.PcdDatabase.UpdateOneID(f.database).SetWritable(true).Exec(ctx))
		draft, err := f.createLocal(t, PcdLocalCreate{Kind: merge.AggregateCustomFormat, Layer: merge.LayerDraft, Doc: pcdDoc(t, cf, map[string]string{"name": `"Draft CF"`}), AuthorID: "alice"})
		pcdCheck(t, err)
		hdr := readState(t, s, f.cf)
		_, err = f.edit(t, PcdEdit{EntityID: f.cf, ExpectedRevision: hdr.Revision, Layer: merge.LayerDraft,
			Candidate: pcdDoc(t, map[string]string{"name": `"HDR Formats"`, "include_in_rename": `true`})})
		pcdCheck(t, err)
		drafts, err := s.ListPcdDrafts(ctx, f.database)
		pcdCheck(t, err)
		if len(drafts) != 2 || drafts[0].EntityID != f.cf || drafts[0].Patch.Path != "include_in_rename" ||
			drafts[1].EntityID != draft || drafts[1].Patch.Op != merge.OpCreate || drafts[1].AuthorID != "alice" {
			t.Fatalf("drafts = %+v", drafts)
		}
		var discarded int
		pcdCheck(t, s.Transact(ctx, func(tx *store.Tx) error {
			var err error
			discarded, err = f.store.DiscardPcdDrafts(ctx, tx, f.database, []int64{drafts[0].PatchID, drafts[1].PatchID})
			return err
		}))
		drafts, err = s.ListPcdDrafts(ctx, f.database)
		pcdCheck(t, err)
		if discarded != 2 || len(drafts) != 0 || s.Catalog.PcdEntity.Query().Where(pcdentity.ID(draft)).ExistX(ctx) {
			t.Fatalf("after discard: %d discarded, %d left", discarded, len(drafts))
		}

		events, _, err := s.ListPcdEvents(ctx, PcdEventFilter{DatabaseID: f.database, Limit: 100})
		pcdCheck(t, err)
		counts := map[pcdevent.Type]int{}
		for _, e := range events {
			counts[e.Type]++
		}
		if counts[pcdevent.TypeCreated] != 3 || counts[pcdevent.TypeDeleted] != 4 {
			t.Fatalf("events = %v", counts)
		}
	})
}

// PRF-041, PRF-048, PRF-061: an upstream doc arriving under the name of a
// local create satisfies it when equal (a published draft), pends as
// duplicate_key otherwise, and resolves keep or take. An upstream removal
// satisfies a delete patch.
func TestPcdLocalCreateMeetsUpstream(t *testing.T) {
	eachEngine(t, func(t *testing.T, config store.DatabaseConfig) {
		ctx := t.Context()
		s := openTestStore(t, ctx, t.TempDir(), config)
		db, err := s.LinkPcdDatabase(ctx, PcdLinkSpec{Name: "Synthetic", ShortName: "syn", RepoURL: "https://example.test/db", Branch: "v2", Strategy: merge.StrategyAsk})
		pcdCheck(t, err)
		f := pcdFixture{store: s, database: db}
		old := pullDoc(t, merge.AggregateCustomFormat, "Old", map[string]string{"include_in_rename": "false"}, nil)
		applyPull(t, s, db, "c1", nil, old)
		pcdCheck(t, s.Catalog.PcdDatabase.UpdateOneID(db).SetWritable(true).Exec(ctx))

		published, err := f.createLocal(t, PcdLocalCreate{Kind: merge.AggregateCustomFormat, Layer: merge.LayerDraft,
			Doc: pcdDoc(t, map[string]string{"name": `"Published"`, "include_in_rename": `true`})})
		pcdCheck(t, err)
		clash, err := f.createLocal(t, PcdLocalCreate{Kind: merge.AggregateCustomFormat,
			Doc: pcdDoc(t, map[string]string{"name": `"Clash"`, "include_in_rename": `true`, "description": `"mine"`})})
		pcdCheck(t, err)
		taken, err := f.createLocal(t, PcdLocalCreate{Kind: merge.AggregateCustomFormat,
			Doc: pcdDoc(t, map[string]string{"name": `"Taken"`, "include_in_rename": `true`})})
		pcdCheck(t, err)
		oldID := s.Catalog.PcdEntity.Query().Where(pcdentity.Name("Old")).OnlyIDX(ctx)
		pcdCheck(t, func() error {
			_, err := f.deleteEntity(t, PcdDelete{EntityID: oldID, ExpectedRevision: readState(t, s, oldID).Revision})
			return err
		}())

		res := applyPull(t, s, db, "c2", nil,
			pullDoc(t, merge.AggregateCustomFormat, "Published", map[string]string{"include_in_rename": "true"}, nil),
			pullDoc(t, merge.AggregateCustomFormat, "Clash", map[string]string{"include_in_rename": "false"}, nil),
			pullDoc(t, merge.AggregateCustomFormat, "Taken", map[string]string{"include_in_rename": "false"}, nil))
		if res.Status != pcdpull.StatusApplied {
			t.Fatalf("pull = %+v", res)
		}
		p := readState(t, s, published)
		if p.Origin != pcdentity.OriginUpstream || p.Create != nil || len(p.Patches) != 0 || !p.UpstreamPresent {
			t.Fatalf("published draft = %+v", p)
		}
		c := readState(t, s, clash)
		if c.Create == nil || c.Create.Patch.State != merge.StatePending || !c.UpstreamPresent {
			t.Fatalf("clash = %+v", c)
		}
		if s.Catalog.PcdEntity.Query().Where(pcdentity.ID(oldID)).OnlyX(ctx).UpstreamPresent {
			t.Fatal("removed entity still present")
		}
		if s.Catalog.PcdPatch.Query().Where(pcdpatch.EntityID(oldID)).ExistX(ctx) {
			t.Fatal("satisfied delete patch kept")
		}

		// keep: the user's values become field patches over upstream.
		pcdCheck(t, s.Transact(ctx, func(tx *store.Tx) error {
			return s.ResolvePcdLocalCreate(ctx, tx, clash, c.Revision, merge.ResolutionKeep)
		}))
		c = readState(t, s, clash)
		doc, _, err := EffectivePcdDoc(c)
		pcdCheck(t, err)
		if c.Origin != pcdentity.OriginUpstream || c.Create != nil || doc["include_in_rename"] != pcdValue(t, "true") || doc["description"] != pcdValue(t, `"mine"`) {
			t.Fatalf("kept = %+v, doc %v", c, doc)
		}
		// take: upstream wins; a stale revision is refused first.
		tk := readState(t, s, taken)
		if err := s.Transact(ctx, func(tx *store.Tx) error {
			return s.ResolvePcdLocalCreate(ctx, tx, taken, tk.Revision-1, merge.ResolutionTake)
		}); !errors.Is(err, ErrPcdStaleRevision) {
			t.Fatalf("stale resolve = %v", err)
		}
		pcdCheck(t, s.Transact(ctx, func(tx *store.Tx) error {
			return s.ResolvePcdLocalCreate(ctx, tx, taken, tk.Revision, merge.ResolutionTake)
		}))
		tk = readState(t, s, taken)
		doc, _, err = EffectivePcdDoc(tk)
		pcdCheck(t, err)
		if tk.Create != nil || len(tk.Patches) != 0 || doc["include_in_rename"] != pcdValue(t, "false") {
			t.Fatalf("taken = %+v", tk)
		}
		events, _, err := s.ListPcdEvents(ctx, PcdEventFilter{DatabaseID: db, Limit: 100})
		pcdCheck(t, err)
		counts := map[pcdevent.Type]int{}
		for _, e := range events {
			counts[e.Type]++
		}
		if counts[pcdevent.TypeSatisfied] != 2 || counts[pcdevent.TypePending] != 2 || counts[pcdevent.TypeResolved] != 2 {
			t.Fatalf("events = %v", counts)
		}
	})
}
