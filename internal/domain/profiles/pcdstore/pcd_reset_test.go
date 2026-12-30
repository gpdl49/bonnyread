package pcdstore

import (
	"errors"
	"reflect"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/store"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/merge"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/validate"
)

func (f pcdFixture) reset(t *testing.T, reset PcdReset) (PcdWriteResult, error) {
	t.Helper()
	var result PcdWriteResult
	err := f.store.Transact(t.Context(), func(tx *store.Tx) error {
		var err error
		result, err = f.store.ResetPcdEntity(t.Context(), tx, reset)
		return err
	})
	return result, err
}

func TestPcdResetAfterUpstreamRefresh(t *testing.T) {
	eachEngine(t, func(t *testing.T, config store.DatabaseConfig) {
		f := openPcd(t, config, merge.StrategyAsk)
		ctx := t.Context()
		f.store.Catalog.PcdDatabase.UpdateOneID(f.database).SetWritable(true).ExecX(ctx)

		// These documents represent the same entity decoded at two pins.
		firstPin := f.load(t, f.delay).Upstream
		nextPin := pcdDoc(t, pcdDelay, map[string]string{"torrent_delay": "90"})
		draft := pcdDoc(t, pcdDelay, map[string]string{"torrent_delay": "45"})
		local := pcdDoc(t, pcdDelay, map[string]string{"torrent_delay": "30", "usenet_delay": "15"})
		for i, edit := range []PcdEdit{
			{EntityID: f.delay, ExpectedRevision: 1, Layer: merge.LayerDraft, Candidate: draft, AuthorID: "bob"},
			{EntityID: f.delay, ExpectedRevision: 2, Layer: merge.LayerLocal, Candidate: local, AuthorID: "alice"},
		} {
			got, err := f.edit(t, edit)
			if err != nil || got.Revision != int64(i+2) || !reflect.DeepEqual(got.Effective, edit.Candidate) {
				t.Fatalf("edit %s = %+v, %v", edit.Layer, got, err)
			}
		}
		if _, err := f.edit(t, PcdEdit{EntityID: f.peer, ExpectedRevision: 1, Layer: merge.LayerLocal,
			Candidate: pcdDoc(t, f.profileDoc("UHD"), map[string]string{"min_cf_score": "5"})}); err != nil {
			t.Fatal(err)
		}
		peerBefore := f.rows(t, f.peer)

		beforePull := f.load(t, f.delay)
		pulled := f.upstream(t, f.delay, nextPin)
		if !pulled.Changed || pulled.Revision != beforePull.Revision+1 || !reflect.DeepEqual(pulled.Effective, local) {
			t.Fatalf("refresh = %+v", pulled)
		}
		pending := f.rows(t, f.delay)
		for _, key := range []string{"draft:torrent_delay", "local:torrent_delay"} {
			row := pending[key]
			if row.State != "pending" || row.PendingUpstream == nil || *row.PendingUpstream != "90" {
				t.Fatalf("%s = %+v", key, row)
			}
		}
		if repeat := f.upstream(t, f.delay, nextPin); repeat.Changed || repeat.Revision != pulled.Revision {
			t.Fatalf("reapplying the same pin = %+v", repeat)
		}

		reset := PcdReset{EntityID: f.delay, ExpectedRevision: beforePull.Revision,
			Layer: merge.LayerLocal, Paths: []string{"torrent_delay"}}
		if _, err := f.reset(t, reset); !errors.Is(err, ErrPcdStaleRevision) {
			t.Fatalf("reset prepared before refresh: %v", err)
		}
		if _, err := f.edit(t, PcdEdit{EntityID: f.delay, ExpectedRevision: beforePull.Revision,
			Layer: merge.LayerLocal, Candidate: local}); !errors.Is(err, ErrPcdStaleRevision) {
			t.Fatalf("edit prepared before refresh: %v", err)
		}
		if state := f.load(t, f.delay); state.Revision != pulled.Revision || !reflect.DeepEqual(state.Upstream, nextPin) ||
			!reflect.DeepEqual(f.rows(t, f.delay), pending) {
			t.Fatalf("stale writes or repeated refresh changed stored state: %+v", state)
		}

		reset.ExpectedRevision = pulled.Revision
		got, err := f.reset(t, reset)
		if err != nil || !got.Changed || got.Revision != pulled.Revision+1 ||
			got.Effective["torrent_delay"] != draft["torrent_delay"] || got.Effective["usenet_delay"] != local["usenet_delay"] {
			t.Fatalf("partial reset = %+v, %v", got, err)
		}
		delete(pending, "local:torrent_delay")
		if !reflect.DeepEqual(f.rows(t, f.delay), pending) {
			t.Fatal("partial reset changed a patch outside its selection")
		}
		if state := f.load(t, f.delay); !reflect.DeepEqual(state.Patches, got.Patches) ||
			!reflect.DeepEqual(effective(t, state), got.Effective) {
			t.Fatalf("partial reset did not persist: %+v", state)
		}
		reset.ExpectedRevision = got.Revision
		for _, paths := range [][]string{{}, {"torrent_delay"}} {
			reset.Paths = paths
			if noop, err := f.reset(t, reset); err != nil || noop.Changed || noop.Revision != got.Revision {
				t.Fatalf("reset %v with no matching patches = %+v, %v", paths, noop, err)
			}
		}
		reset.Paths = nil
		all, err := f.reset(t, reset)
		if err != nil || !all.Changed || all.Revision != got.Revision+1 || !reflect.DeepEqual(all.Effective, draft) {
			t.Fatalf("whole local layer reset = %+v, %v", all, err)
		}
		delete(pending, "local:usenet_delay")
		if !reflect.DeepEqual(f.rows(t, f.delay), pending) {
			t.Fatal("whole local layer reset changed the draft")
		}

		reset.Layer, reset.ExpectedRevision = merge.LayerDraft, all.Revision
		withoutDraft, err := f.reset(t, reset)
		if err != nil || !withoutDraft.Changed || withoutDraft.Revision != all.Revision+1 ||
			!reflect.DeepEqual(withoutDraft.Effective, nextPin) || len(f.rows(t, f.delay)) != 0 {
			t.Fatalf("draft reset = %+v, %v", withoutDraft, err)
		}
		rolledBack := f.upstream(t, f.delay, firstPin)
		if !rolledBack.Changed || rolledBack.Revision != withoutDraft.Revision+1 ||
			!reflect.DeepEqual(rolledBack.Effective, firstPin) || len(rolledBack.Patches) != 0 {
			t.Fatalf("refresh to earlier pin = %+v", rolledBack)
		}
		if !reflect.DeepEqual(f.rows(t, f.peer), peerBefore) || f.load(t, f.peer).Revision != 2 {
			t.Fatal("reset or refresh changed the peer entity")
		}
	})
}

func TestPcdResetValidationAndRollback(t *testing.T) {
	eachEngine(t, func(t *testing.T, config store.DatabaseConfig) {
		f := openPcd(t, config, merge.StrategyAsk)
		ctx := t.Context()
		local := pcdDoc(t, pcdDelay, map[string]string{"torrent_delay": "30", "usenet_delay": "15"})
		if _, err := f.edit(t, PcdEdit{EntityID: f.delay, ExpectedRevision: 1, Layer: merge.LayerLocal,
			Candidate: local, AuthorID: "alice"}); err != nil {
			t.Fatal(err)
		}
		// The refresh may bring in invalid upstream values. The local patch
		// still masks the negative delay, so resetting it would introduce a problem.
		f.upstream(t, f.delay, pcdDoc(t, pcdDelay, map[string]string{"torrent_delay": "-5"}))
		before := f.load(t, f.delay)
		rows := f.rows(t, f.delay)
		tests := []struct {
			name     string
			revision int64
			layer    merge.Layer
			paths    []string
			want     error
		}{
			{"missing revision", 0, merge.LayerLocal, nil, ErrPcdStaleRevision},
			{"unknown layer", before.Revision, "other", nil, merge.ErrInvalidPatch},
			{"read-only draft", before.Revision, merge.LayerDraft, nil, ErrPcdUnsupported},
			{"malformed path", before.Revision, merge.LayerLocal, []string{"usenet_delay", "tags["}, merge.ErrInvalidPatch},
			{"invalid aggregate", before.Revision, merge.LayerLocal, []string{"usenet_delay", "torrent_delay"}, validate.ErrInvalidAggregate},
		}
		assertUnchanged := func() {
			t.Helper()
			if state := f.load(t, f.delay); !reflect.DeepEqual(state, before) || !reflect.DeepEqual(f.rows(t, f.delay), rows) {
				t.Fatalf("rejected or rolled back reset changed state: %+v", state)
			}
		}
		for _, tt := range tests {
			_, err := f.reset(t, PcdReset{EntityID: f.delay, ExpectedRevision: tt.revision, Layer: tt.layer, Paths: tt.paths})
			if !errors.Is(err, tt.want) {
				t.Fatalf("%s: %v, want %v", tt.name, err, tt.want)
			}
			assertUnchanged()
		}

		rollback := errors.New("synthetic failure after reset")
		err := f.store.Transact(ctx, func(tx *store.Tx) error {
			got, err := f.store.ResetPcdEntity(ctx, tx, PcdReset{EntityID: f.delay, ExpectedRevision: before.Revision,
				Layer: merge.LayerLocal, Paths: []string{"usenet_delay"}})
			if err != nil {
				return err
			}
			if !got.Changed || got.Revision != before.Revision+1 || len(got.Patches) != 1 {
				t.Fatalf("reset within transaction = %+v", got)
			}
			return rollback
		})
		if !errors.Is(err, rollback) {
			t.Fatalf("transaction = %v", err)
		}
		assertUnchanged()
	})
}
