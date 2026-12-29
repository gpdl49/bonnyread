package store

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"ariga.io/atlas/sql/migrate"
	"entgo.io/ent/dialect"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/merge"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/validate"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdpatch"
)

const pcdMigration = "_pcd_patches.sql"

// Synthetic PCD fixture: one database with a custom format, a delay profile
// and two quality profiles that reference them.
type pcdFixture struct {
	store                    *Store
	database                 int64
	cf, delay, profile, peer int64
}

const pcdItems = `[{"quality":"HDTV-1080p","enabled":true,"cutoff":false},` +
	`{"group":{"name":"WEB 1080p","members":["WEBDL-1080p","WEBRip-1080p"]},"enabled":true,"cutoff":true}]`

var pcdDelay = map[string]string{
	"name":          `"Default"`,
	"protocol":      `{"preferred_protocol":"prefer_usenet"}`,
	"usenet_delay":  `0`,
	"torrent_delay": `60`,
	"bypass":        `{"bypass_if_highest_quality":true,"bypass_if_above_custom_format_score":true,"minimum_custom_format_score":500}`,
}

func pcdValue(t *testing.T, raw string) merge.Value {
	t.Helper()
	v, err := merge.ParseValue([]byte(raw))
	if err != nil {
		t.Fatalf("parse %s: %v", raw, err)
	}
	return v
}

func pcdDoc(t *testing.T, raw map[string]string, changes ...map[string]string) map[string]merge.Value {
	t.Helper()
	out := map[string]merge.Value{}
	for k, v := range raw {
		out[k] = pcdValue(t, v)
	}
	for _, change := range changes {
		for k, v := range change {
			if v == "" {
				delete(out, k)
			} else {
				out[k] = pcdValue(t, v)
			}
		}
	}
	return out
}

func (f pcdFixture) profileDoc(name string) map[string]string {
	return map[string]string{
		"name":                                  fmt.Sprintf("%q", name),
		"upgrades_allowed":                      `true`,
		"min_cf_score":                          `0`,
		"upgrade_until_score":                   `10000`,
		"upgrade_score_increment":               `1`,
		"delay_profile":                         fmt.Sprint(f.delay),
		"items":                                 pcdItems,
		merge.ScorePath(f.cf, "*").String():     `100`,
		merge.ScorePath(f.cf, "movie").String(): `-10`,
	}
}

func openPcd(t *testing.T, config DatabaseConfig, strategy merge.Strategy) pcdFixture {
	t.Helper()
	ctx := t.Context()
	f := pcdFixture{store: openConformanceStoreConfig(t, ctx, t.TempDir(), nil, config)}
	for _, id := range []string{"alice", "bob"} {
		f.store.Catalog.User.Create().SetID(id).SetKind("human").SetUsername(id).SetUsernameFolded(id).SetRole("admin").ExecX(ctx)
	}
	err := f.store.Transact(ctx, func(tx *Tx) error {
		var err error
		if f.database, err = tx.CreatePcdDatabase(ctx, PcdDatabaseSpec{Name: "Synthetic", ShortName: "syn", Kind: "git", Strategy: strategy}); err != nil {
			return err
		}
		if f.cf, err = tx.CreatePcdEntity(ctx, f.database, merge.AggregateCustomFormat, pcdDoc(t, map[string]string{
			"name": `"HDR Formats"`, "include_in_rename": `false`,
		})); err != nil {
			return err
		}
		if f.delay, err = tx.CreatePcdEntity(ctx, f.database, merge.AggregateDelayProfile, pcdDoc(t, pcdDelay)); err != nil {
			return err
		}
		if f.profile, err = tx.CreatePcdEntity(ctx, f.database, merge.AggregateQualityProfile, pcdDoc(t, f.profileDoc("WEB-1080p"))); err != nil {
			return err
		}
		f.peer, err = tx.CreatePcdEntity(ctx, f.database, merge.AggregateQualityProfile, pcdDoc(t, f.profileDoc("UHD")))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func (f pcdFixture) load(t *testing.T, id int64) PcdEntityState {
	t.Helper()
	var state PcdEntityState
	if err := f.store.Transact(t.Context(), func(tx *Tx) error {
		var err error
		state, err = tx.LoadPcdEntity(t.Context(), id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return state
}

func (f pcdFixture) edit(t *testing.T, edit PcdEdit) (PcdWriteResult, error) {
	t.Helper()
	var result PcdWriteResult
	err := f.store.Transact(t.Context(), func(tx *Tx) error {
		var err error
		result, err = tx.EditPcdEntity(t.Context(), edit)
		return err
	})
	return result, err
}

func (f pcdFixture) resolve(t *testing.T, r PcdResolution) (PcdWriteResult, error) {
	t.Helper()
	var result PcdWriteResult
	err := f.store.Transact(t.Context(), func(tx *Tx) error {
		var err error
		result, err = tx.ResolvePcdConflicts(t.Context(), r)
		return err
	})
	return result, err
}

func (f pcdFixture) upstream(t *testing.T, id int64, doc map[string]merge.Value) PcdWriteResult {
	t.Helper()
	var result PcdWriteResult
	if err := f.store.Transact(t.Context(), func(tx *Tx) error {
		var err error
		result, err = tx.UpdatePcdUpstream(t.Context(), id, doc)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return result
}

// pcdRow is a comparable snapshot of one stored patch.
type pcdRow struct {
	ID                           int64
	Op, State                    string
	Base, Value, PendingUpstream *string
	ConflictReason, AuthorID     *string
	LocalOnly                    bool
	UpdatedAt                    int64
}

func (f pcdFixture) rows(t *testing.T, id int64) map[string]pcdRow {
	t.Helper()
	out := map[string]pcdRow{}
	for _, r := range f.store.Catalog.PcdPatch.Query().Where(pcdpatch.EntityID(id)).AllX(t.Context()) {
		row := pcdRow{ID: r.ID, Op: string(r.Op), State: string(r.State), Base: r.Base, Value: r.Value,
			PendingUpstream: r.PendingUpstream, AuthorID: r.AuthorID, LocalOnly: r.LocalOnly, UpdatedAt: r.UpdatedAt.UnixMicro()}
		if r.ConflictReason != nil {
			reason := string(*r.ConflictReason)
			row.ConflictReason = &reason
		}
		out[string(r.Layer)+":"+r.Path] = row
	}
	return out
}

// effective merges an entity's stored state as a reader would.
func effective(t *testing.T, state PcdEntityState) map[string]merge.Value {
	t.Helper()
	merged, err := merge.Merge(state.Upstream, state.Patches, state.Strategy)
	if err != nil {
		t.Fatal(err)
	}
	return merged.Effective
}

func TestPcdPatchEditStoresAndPreserves(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config DatabaseConfig) {
		f := openPcd(t, config, merge.StrategyOverride)
		score := merge.ScorePath(f.cf, "*").String()
		upstream := pcdDoc(t, f.profileDoc("WEB-1080p"))
		start := f.load(t, f.profile)
		if start.Revision != 1 || len(start.Patches) != 0 || !reflect.DeepEqual(start.Upstream, upstream) {
			t.Fatalf("initial state = %+v", start)
		}

		// A local write stores one patch per changed path, based on upstream.
		candidate := pcdDoc(t, f.profileDoc("WEB-1080p"), map[string]string{score: `250`, "min_cf_score": `50`})
		first, err := f.edit(t, PcdEdit{EntityID: f.profile, ExpectedRevision: 1, Layer: merge.LayerLocal, Candidate: candidate, AuthorID: "alice"})
		if err != nil {
			t.Fatal(err)
		}
		if !first.Changed || first.Revision != 2 || len(first.Patches) != 2 || !reflect.DeepEqual(first.Effective, candidate) {
			t.Fatalf("first write = %+v", first)
		}
		rows := f.rows(t, f.profile)
		if r, ok := rows["local:"+score]; !ok || *r.Base != `100` || *r.Value != `250` || r.State != "active" || *r.AuthorID != "alice" {
			t.Fatalf("score patch = %+v", r)
		}
		if got := f.load(t, f.profile); !reflect.DeepEqual(got.Patches, first.Patches) || got.Revision != 2 {
			t.Fatalf("reloaded = %+v, want %+v", got, first.Patches)
		}

		// A draft on another path, written directly as a stored row, and the
		// other profile's patch must survive later local writes untouched.
		f.store.Catalog.PcdPatch.Create().SetEntityID(f.profile).SetLayer("draft").SetOp("set").SetPath("upgrade_until_score").
			SetBase(`10000`).SetValue(`9000`).SetAuthorID("bob").SetLocalOnly(true).ExecX(t.Context())
		f.store.Catalog.PcdEntity.UpdateOneID(f.profile).SetRevision(3).ExecX(t.Context())
		if _, err := f.edit(t, PcdEdit{EntityID: f.peer, ExpectedRevision: 1, Layer: merge.LayerLocal, AuthorID: "bob",
			Candidate: pcdDoc(t, f.profileDoc("UHD"), map[string]string{"upgrades_allowed": `false`})}); err != nil {
			t.Fatal(err)
		}
		before := f.rows(t, f.profile)
		peerBefore := f.rows(t, f.peer)

		// Second local write: the score goes back to upstream (its patch is
		// deleted), min_cf_score keeps its patch row and base, and a new
		// path is added. The draft value shows through in the candidate.
		candidate = pcdDoc(t, f.profileDoc("WEB-1080p"), map[string]string{"min_cf_score": `75`, "upgrade_score_increment": `5`, "upgrade_until_score": `9000`})
		second, err := f.edit(t, PcdEdit{EntityID: f.profile, ExpectedRevision: 3, Layer: merge.LayerLocal, Candidate: candidate, AuthorID: "bob"})
		if err != nil {
			t.Fatal(err)
		}
		after := f.rows(t, f.profile)
		if second.Revision != 4 || len(after) != 3 || after["local:"+score].ID != 0 {
			t.Fatalf("second write = %+v rows %v", second, after)
		}
		if a, b := after["local:min_cf_score"], before["local:min_cf_score"]; a.ID != b.ID || *a.Base != `0` || *a.Value != `75` || *a.AuthorID != "bob" {
			t.Fatalf("min_cf_score row = %+v (was %+v)", a, b)
		}
		if a, b := after["draft:upgrade_until_score"], before["draft:upgrade_until_score"]; !reflect.DeepEqual(a, b) {
			t.Fatalf("draft row changed: %+v, was %+v", a, b)
		}
		if !reflect.DeepEqual(f.rows(t, f.peer), peerBefore) {
			t.Fatal("another entity's patches changed")
		}
		if !reflect.DeepEqual(effective(t, f.load(t, f.profile)), candidate) {
			t.Fatalf("effective = %v, want %v", effective(t, f.load(t, f.profile)), candidate)
		}

		// Repeating the write is a no-op and keeps the revision.
		again, err := f.edit(t, PcdEdit{EntityID: f.profile, ExpectedRevision: 4, Layer: merge.LayerLocal, Candidate: candidate, AuthorID: "alice"})
		if err != nil || again.Changed || again.Revision != 4 {
			t.Fatalf("repeat = %+v, %v", again, err)
		}
		if !reflect.DeepEqual(f.rows(t, f.profile), after) {
			t.Fatal("a no-op write changed rows")
		}

		// Deleting the author keeps the patch (ON DELETE SET NULL); deleting
		// the entity removes its patches only.
		f.store.Catalog.User.DeleteOneID("bob").ExecX(t.Context())
		if r := f.rows(t, f.profile)["local:min_cf_score"]; r.AuthorID != nil {
			t.Fatalf("author kept after user delete: %v", *r.AuthorID)
		}
		f.store.Catalog.PcdEntity.DeleteOneID(f.peer).ExecX(t.Context())
		if len(f.rows(t, f.peer)) != 0 || len(f.rows(t, f.profile)) != 3 {
			t.Fatal("entity delete did not cascade to exactly its own patches")
		}
		if err := f.store.Catalog.PcdDatabase.DeleteOneID(f.database).Exec(t.Context()); err == nil {
			t.Fatal("deleted a database that still has entities")
		}
	})
}

func TestPcdPatchValidationAndRollback(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config DatabaseConfig) {
		ctx := t.Context()
		f := openPcd(t, config, merge.StrategyOverride)
		valid := pcdDoc(t, f.profileDoc("WEB-1080p"), map[string]string{"min_cf_score": `10`})
		unchanged := func(t *testing.T, revision int64, rows map[string]pcdRow) {
			t.Helper()
			if got := f.load(t, f.profile); got.Revision != revision {
				t.Fatalf("revision = %d, want %d", got.Revision, revision)
			}
			if !reflect.DeepEqual(f.rows(t, f.profile), rows) {
				t.Fatal("rows changed after a rejected write")
			}
		}

		for name, change := range map[string]map[string]string{
			"zero increment":        {"upgrade_score_increment": `0`},
			"missing custom format": {merge.ScorePath(f.cf+1000, "*").String(): `1`},
			"wrong reference kind":  {"delay_profile": fmt.Sprint(f.cf)},
			"name collision":        {"name": `"uhd"`},
		} {
			_, err := f.edit(t, PcdEdit{EntityID: f.profile, ExpectedRevision: 1, Layer: merge.LayerLocal,
				Candidate: pcdDoc(t, f.profileDoc("WEB-1080p"), change)})
			if !errors.Is(err, validate.ErrInvalidAggregate) {
				t.Fatalf("%s: err = %v, want ErrInvalidAggregate", name, err)
			}
			unchanged(t, 1, map[string]pcdRow{})
		}
		if _, err := f.edit(t, PcdEdit{EntityID: f.profile, ExpectedRevision: 1, Layer: merge.LayerLocal,
			Candidate: pcdDoc(t, f.profileDoc("WEB-1080p"), map[string]string{"bogus": `1`})}); !errors.Is(err, merge.ErrInvalidPatch) {
			t.Fatalf("unknown path: %v", err)
		}

		// Uniqueness uses effective names: a local rename of the peer frees
		// its upstream name and takes the new one.
		if _, err := f.edit(t, PcdEdit{EntityID: f.peer, ExpectedRevision: 1, Layer: merge.LayerLocal,
			Candidate: pcdDoc(t, f.profileDoc("UHD"), map[string]string{"name": `"Remux"`})}); err != nil {
			t.Fatal(err)
		}
		if _, err := f.edit(t, PcdEdit{EntityID: f.profile, ExpectedRevision: 1, Layer: merge.LayerLocal,
			Candidate: pcdDoc(t, f.profileDoc("WEB-1080p"), map[string]string{"name": `"REMUX"`})}); !errors.Is(err, validate.ErrInvalidAggregate) {
			t.Fatalf("rename onto a patched name: %v", err)
		}
		renamed, err := f.edit(t, PcdEdit{EntityID: f.profile, ExpectedRevision: 1, Layer: merge.LayerLocal,
			Candidate: pcdDoc(t, f.profileDoc("WEB-1080p"), map[string]string{"name": `"UHD"`})})
		if err != nil || renamed.Revision != 2 {
			t.Fatalf("rename onto a freed upstream name: %+v %v", renamed, err)
		}
		rows := f.rows(t, f.profile)

		// A later failure in the same transaction rolls the stored write back.
		boom := errors.New("synthetic failure after the write")
		err = f.store.Transact(ctx, func(tx *Tx) error {
			if _, err := tx.EditPcdEntity(ctx, PcdEdit{EntityID: f.profile, ExpectedRevision: 2, Layer: merge.LayerLocal, Candidate: valid}); err != nil {
				return err
			}
			return boom
		})
		if !errors.Is(err, boom) {
			t.Fatal(err)
		}
		unchanged(t, 2, rows)

		// A database failure part-way through the patch set (an unknown
		// author fails the foreign key on the insert, after the update of the
		// name patch) rolls back the whole write.
		_, err = f.edit(t, PcdEdit{EntityID: f.profile, ExpectedRevision: 2, Layer: merge.LayerLocal, AuthorID: "ghost",
			Candidate: pcdDoc(t, f.profileDoc("WEB-1080p"), map[string]string{"name": `"Renamed"`, "upgrade_score_increment": `2`})})
		if err == nil || errors.Is(err, ErrPcdStaleRevision) {
			t.Fatalf("write with an unknown author: %v", err)
		}
		unchanged(t, 2, rows)
	})
}

func TestPcdPatchStaleConcurrentWrites(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config DatabaseConfig) {
		f := openPcd(t, config, merge.StrategyOverride)
		read := f.load(t, f.profile)
		write := func(path, value string) PcdEdit {
			return PcdEdit{EntityID: f.profile, ExpectedRevision: read.Revision, Layer: merge.LayerLocal,
				Candidate: pcdDoc(t, f.profileDoc("WEB-1080p"), map[string]string{path: value})}
		}
		if _, err := f.edit(t, PcdEdit{EntityID: f.profile, Layer: merge.LayerLocal, Candidate: read.Upstream}); !errors.Is(err, ErrPcdStaleRevision) {
			t.Fatalf("missing revision: %v", err)
		}
		if _, err := f.edit(t, write("min_cf_score", `5`)); err != nil {
			t.Fatal(err)
		}
		committed := f.rows(t, f.profile)
		// Prepared against the same read: would silently drop min_cf_score.
		if _, err := f.edit(t, write("upgrade_until_score", `500`)); !errors.Is(err, ErrPcdStaleRevision) {
			t.Fatalf("stale write: %v", err)
		}
		if !reflect.DeepEqual(f.rows(t, f.profile), committed) {
			t.Fatal("stale write changed rows")
		}

		// Concurrent writers prepared against one revision: exactly one
		// commits, the rest see ErrPcdStaleRevision and leave no rows.
		read = f.load(t, f.profile)
		const writers = 6
		var wg sync.WaitGroup
		errs := make([]error, writers)
		for i := range writers {
			wg.Go(func() {
				candidate := pcdDoc(t, f.profileDoc("WEB-1080p"), map[string]string{
					"min_cf_score": `5`, "upgrade_until_score": fmt.Sprint(1000 + i),
				})
				errs[i] = f.store.Transact(context.WithoutCancel(t.Context()), func(tx *Tx) error {
					_, err := tx.EditPcdEntity(t.Context(), PcdEdit{EntityID: f.profile, ExpectedRevision: read.Revision,
						Layer: merge.LayerLocal, Candidate: candidate})
					return err
				})
			})
		}
		wg.Wait()
		won := -1
		for i, err := range errs {
			switch {
			case err == nil && won < 0:
				won = i
			case err == nil:
				t.Fatalf("writers %d and %d both committed", won, i)
			case !errors.Is(err, ErrPcdStaleRevision):
				t.Fatalf("writer %d: %v", i, err)
			}
		}
		if won < 0 {
			t.Fatal("no writer committed")
		}
		final := f.load(t, f.profile)
		if final.Revision != read.Revision+1 || effective(t, final)["upgrade_until_score"] != pcdValue(t, fmt.Sprint(1000+won)) {
			t.Fatalf("final = %+v, winner %d", final, won)
		}

		// Drafts need a writable database (PRF-036).
		draft := PcdEdit{EntityID: f.profile, ExpectedRevision: final.Revision, Layer: merge.LayerDraft,
			Candidate: pcdDoc(t, f.profileDoc("WEB-1080p"), map[string]string{"min_cf_score": `7`})}
		if _, err := f.edit(t, draft); !errors.Is(err, ErrPcdUnsupported) {
			t.Fatalf("draft on a read-only database: %v", err)
		}
		f.store.Catalog.PcdDatabase.UpdateOneID(f.database).SetWritable(true).ExecX(t.Context())
		drafted, err := f.edit(t, draft)
		if err != nil || drafted.Revision != final.Revision+1 {
			t.Fatalf("draft = %+v %v", drafted, err)
		}
		if r := f.rows(t, f.profile); *r["draft:min_cf_score"].Value != `7` || *r["local:min_cf_score"].Value != `5` {
			t.Fatalf("layers after draft = %+v", r)
		}

		// A detached entity is refreshed into a local create (PRF-047) and
		// edited as one; its revision guard still applies.
		f.store.Catalog.PcdEntity.UpdateOneID(f.peer).SetOrigin("detached").SetUpstreamPresent(false).ExecX(t.Context())
		peer := f.load(t, f.peer)
		candidate := effective(t, peer)
		candidate["min_cf_score"] = pcdValue(t, "42")
		if _, err := f.edit(t, PcdEdit{EntityID: f.peer, ExpectedRevision: peer.Revision, Layer: merge.LayerLocal, Candidate: candidate}); err != nil {
			t.Fatalf("detached entity: %v", err)
		}
		if p := f.load(t, f.peer); p.Create == nil || len(p.Patches) != 0 || p.Create.Doc["min_cf_score"] != pcdValue(t, "42") || p.Revision != peer.Revision+1 {
			t.Fatalf("edited detached entity = %+v", p)
		}
		// A tombstoned entity is refused before any change.
		f.store.Catalog.PcdEntity.UpdateOneID(f.profile).SetUpstreamPresent(false).ExecX(t.Context())
		if _, err := f.edit(t, PcdEdit{EntityID: f.profile, ExpectedRevision: drafted.Revision, Layer: merge.LayerLocal, Candidate: read.Upstream}); !errors.Is(err, ErrPcdUnsupported) {
			t.Fatalf("tombstoned entity: %v", err)
		}
	})
}

func TestPcdPatchConflictsAndResolution(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config DatabaseConfig) {
		f := openPcd(t, config, merge.StrategyAsk)
		// Local write of the torrent delay.
		local := pcdDoc(t, pcdDelay, map[string]string{"torrent_delay": `30`})
		written, err := f.edit(t, PcdEdit{EntityID: f.delay, ExpectedRevision: 1, Layer: merge.LayerLocal, Candidate: local, AuthorID: "alice"})
		if err != nil || written.Revision != 2 || len(written.Patches) != 1 {
			t.Fatalf("local write = %+v %v", written, err)
		}

		// Upstream changes it to a value that breaks a CHECK rule, which a
		// pull records rather than rejects (PRF-025). Under ask the patch
		// pends and the user's value stays in effect (PRF-042).
		changed := pcdDoc(t, pcdDelay, map[string]string{"torrent_delay": `-5`})
		pulled := f.upstream(t, f.delay, changed)
		if pulled.Revision != 3 || !reflect.DeepEqual(pulled.Effective, local) {
			t.Fatalf("pull = %+v", pulled)
		}
		row := f.rows(t, f.delay)["local:torrent_delay"]
		if row.State != "pending" || *row.ConflictReason != "guard_mismatch" || *row.PendingUpstream != `-5` || *row.Base != `60` ||
			*row.Value != `30` || *row.AuthorID != "alice" {
			t.Fatalf("pending row = %+v", row)
		}
		if again := f.upstream(t, f.delay, changed); again.Changed || again.Revision != 3 {
			t.Fatalf("repeated pull = %+v", again)
		}
		pending := f.rows(t, f.delay)

		take := []merge.ResolutionRequest{{Layer: merge.LayerLocal, Path: "torrent_delay", Resolution: merge.ResolutionTake}}
		keep := []merge.ResolutionRequest{{Layer: merge.LayerLocal, Path: "torrent_delay", Resolution: merge.ResolutionKeep}}
		if _, err := f.resolve(t, PcdResolution{EntityID: f.delay, ExpectedRevision: 2, Requests: keep}); !errors.Is(err, ErrPcdStaleRevision) {
			t.Fatalf("stale revision: %v", err)
		}
		stale := []merge.ResolutionRequest{{Layer: merge.LayerLocal, Path: "usenet_delay", Resolution: merge.ResolutionKeep}, keep[0]}
		if _, err := f.resolve(t, PcdResolution{EntityID: f.delay, ExpectedRevision: 3, Requests: stale}); !errors.Is(err, merge.ErrStaleConflict) {
			t.Fatalf("stale selection: %v", err)
		}
		// Take would expose upstream's negative delay, so it is rejected.
		if _, err := f.resolve(t, PcdResolution{EntityID: f.delay, ExpectedRevision: 3, Requests: take}); !errors.Is(err, validate.ErrInvalidAggregate) {
			t.Fatalf("invalid take: %v", err)
		}
		if !reflect.DeepEqual(f.rows(t, f.delay), pending) || f.load(t, f.delay).Revision != 3 {
			t.Fatal("a rejected resolution changed state")
		}

		resolved, err := f.resolve(t, PcdResolution{EntityID: f.delay, ExpectedRevision: 3, Requests: keep, AuthorID: "bob"})
		if err != nil || resolved.Revision != 4 || !reflect.DeepEqual(resolved.Effective, local) {
			t.Fatalf("keep = %+v %v", resolved, err)
		}
		if r := f.rows(t, f.delay)["local:torrent_delay"]; r.ID != pending["local:torrent_delay"].ID || r.State != "active" ||
			r.ConflictReason != nil || r.PendingUpstream != nil || *r.Base != `-5` || *r.AuthorID != "bob" {
			t.Fatalf("kept row = %+v", r)
		}
		if _, err := f.resolve(t, PcdResolution{EntityID: f.delay, ExpectedRevision: 4, Requests: keep}); !errors.Is(err, merge.ErrStaleConflict) {
			t.Fatalf("resolving twice: %v", err)
		}

		// A second path pends; the kept torrent patch stays untouched by its
		// pull. Upstream then reverts it, so it becomes active again
		// (PRF-044), and an upstream that reaches the user's value satisfies
		// and deletes it (PRF-038).
		withUsenet := func(v string) map[string]merge.Value {
			return pcdDoc(t, pcdDelay, map[string]string{"torrent_delay": `-5`, "usenet_delay": v})
		}
		f.upstream(t, f.delay, withUsenet(`30`))
		if _, err := f.edit(t, PcdEdit{EntityID: f.delay, ExpectedRevision: 5, Layer: merge.LayerLocal,
			Candidate: pcdDoc(t, pcdDelay, map[string]string{"torrent_delay": `30`, "usenet_delay": `15`})}); err != nil {
			t.Fatal(err)
		}
		kept := f.rows(t, f.delay)["local:torrent_delay"]
		f.upstream(t, f.delay, withUsenet(`45`))
		rows := f.rows(t, f.delay)
		if r := rows["local:usenet_delay"]; r.State != "pending" || *r.PendingUpstream != `45` || *r.Base != `30` {
			t.Fatalf("usenet pending = %+v", r)
		}
		if !reflect.DeepEqual(rows["local:torrent_delay"], kept) {
			t.Fatalf("unrelated patch changed: %+v, was %+v", rows["local:torrent_delay"], kept)
		}
		f.upstream(t, f.delay, withUsenet(`30`))
		if r := f.rows(t, f.delay)["local:usenet_delay"]; r.State != "active" || r.PendingUpstream != nil || *r.Value != `15` {
			t.Fatalf("usenet after revert = %+v", r)
		}
		final := f.upstream(t, f.delay, withUsenet(`15`))
		if _, ok := f.rows(t, f.delay)["local:usenet_delay"]; ok || final.Effective["usenet_delay"] != pcdValue(t, `15`) {
			t.Fatalf("satisfied patch kept: %+v", f.rows(t, f.delay))
		}
	})
}

// Values keep their canonical text on both engines, and JSON null differs
// from an absent value.
func TestPcdPatchCanonicalValues(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config DatabaseConfig) {
		f := openPcd(t, config, merge.StrategyOverride)
		candidate := pcdDoc(t, f.profileDoc("WEB-1080p"), map[string]string{
			"language":                           `null`,
			"items":                              `[ {"quality":"HDTV-1080p","enabled":true,"cutoff":true, "note":"«ü» 9007199254740993"} ]`,
			merge.ScorePath(f.cf, "tv").String(): `9007199254740993`,
		})
		if _, err := f.edit(t, PcdEdit{EntityID: f.profile, ExpectedRevision: 1, Layer: merge.LayerLocal, Candidate: candidate}); err != nil {
			t.Fatal(err)
		}
		rows := f.rows(t, f.profile)
		if r, ok := rows["local:language"]; !ok || r.Base != nil || *r.Value != `null` || r.Op != "set" {
			t.Fatalf("null patch = %+v", r)
		}
		if r := rows["local:items"]; !strings.Contains(*r.Value, `"cutoff":true,"enabled":true,"note":"«ü» 9007199254740993","quality":"HDTV-1080p"`) {
			t.Fatalf("items not canonical: %s", *r.Value)
		}
		if r := rows["local:"+merge.ScorePath(f.cf, "tv").String()]; *r.Value != `9007199254740993` || r.Base != nil || r.Op != "add" {
			t.Fatalf("score = %+v", r)
		}
		if got := effective(t, f.load(t, f.profile)); !reflect.DeepEqual(got, candidate) {
			t.Fatalf("effective = %v", got)
		}
	})
}

func TestPcdMigrationIsAdditive(t *testing.T) {
	versions := map[string]string{}
	for _, engine := range []string{dialect.SQLite, dialect.Postgres} {
		dir, err := catalogMigrationDir(engine)
		if err != nil {
			t.Fatal(err)
		}
		files, err := dir.Files()
		if err != nil {
			t.Fatal(err)
		}
		at := slices.IndexFunc(files, func(file migrate.File) bool {
			return strings.HasSuffix(file.Name(), pcdMigration)
		})
		if at < 0 {
			t.Fatalf("%s: missing %s", engine, pcdMigration)
		}
		pcd := files[at]
		versions[engine] = pcd.Version()
		if err := LintCatalogMigration(pcd.Name(), pcd.Bytes(), false); err != nil {
			t.Errorf("%s: %v", engine, err)
		}
		for _, statement := range strings.Split(string(pcd.Bytes()), "\n") {
			if s := strings.TrimSpace(statement); s != "" && !strings.HasPrefix(s, "--") &&
				!strings.HasPrefix(s, "CREATE TABLE") && !strings.HasPrefix(s, "CREATE INDEX") && !strings.HasPrefix(s, "CREATE UNIQUE INDEX") {
				t.Errorf("%s: non-additive statement %q", engine, s)
			}
		}
	}
	if versions[dialect.SQLite] != versions[dialect.Postgres] {
		t.Fatalf("dialect versions differ: %v", versions)
	}
}
