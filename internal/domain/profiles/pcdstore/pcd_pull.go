package pcdstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/merge"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/validate"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdblob"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcddatabase"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdentity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdpatch"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdpull"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdtreefile"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// The apply phase of a pull (07-profiles §5.1 steps 7 to 13, PRF-026). One
// transaction holds the PcdDatabase row lock and applies renames, upserts
// upstream docs, tombstones or detaches removed entities, re-merges the
// touched entities with their patches, stores the tree, moves the pin and
// records the pull. Re-applying the same target commit is a no-op
// (PRF-027).
//
// A removed entity with patches, or whose materialised rows a slot or a
// local profile uses, is detached; any other is tombstoned. The
// materialiser then rewrites the effective rows (pcd_materialise.go).
// Events (renamed, detached, merge outcomes, applied) are tied to the pull
// record.

// PcdResolver maps a reference to an entity id of the pulled database.
type PcdResolver = func(kind merge.Aggregate, name string) (int64, bool)

// PcdPullDoc is one decoded upstream aggregate. Encode resolves its
// references by name and returns the canonical doc and its problems.
type PcdPullDoc struct {
	Kind   merge.Aggregate
	Name   string
	Encode func(resolve PcdResolver) (map[string]merge.Value, []model.PcdProblem, error)
}

// PcdTree is one stored file tree (PRF-018).
type PcdTree struct {
	Commit string
	Files  map[string][]byte
}

// PcdDependencyTree is a schema dependency tree, cached per url@tag.
type PcdDependencyTree struct {
	URL string
	Tag string
	PcdTree
}

// PcdPullApply is a prepared pull of one database to one commit.
type PcdPullApply struct {
	DatabaseID          int64
	ExpectedPinRevision int64
	Trigger             pcdpull.Trigger
	Commit              string
	AppliedOps          []model.PcdAppliedOp
	Manifest            string
	SchemaVersion       string
	// RemoteHead is the branch head seen by the fetch, if known.
	RemoteHead string
	Docs       []PcdPullDoc
	Renames    []model.PcdRename
	Notices    []string
	Tree       PcdTree
	Dependency *PcdDependencyTree
	// Extension is the extension schema tree when the manifest declares
	// it (PRF-067); nil marks the database Profilarr-compatible.
	Extension *PcdDependencyTree
	// OnNewConflicts, if set, runs in the apply transaction when the pull
	// left patches pending that were not pending before (PRF-109).
	OnNewConflicts func(ctx context.Context, tx *store.Tx, database *ent.PcdDatabase, conflicts PcdNewConflicts) error
}

// PcdNewConflicts are the patches one pull newly left pending.
type PcdNewConflicts struct {
	Commit string
	Count  int
	// Entity is set when every conflict is on one entity.
	Entity *ent.PcdEntity
}

// PcdPullResult is the outcome of an applied pull.
type PcdPullResult struct {
	PullID int64
	Status pcdpull.Status
	Stats  model.PcdPullStats
	Pin    PcdPin
}

type entityKey struct {
	kind merge.Aggregate
	name string
}

// ApplyPcdPull applies a prepared pull.
func (repo *Repository) ApplyPcdPull(ctx context.Context, pull PcdPullApply) (PcdPullResult, error) {
	if pull.Commit == "" {
		return PcdPullResult{}, errors.New("PCD pull requires a target commit")
	}
	if err := (PcdRefresh{ExpectedPinRevision: pull.ExpectedPinRevision, TargetCommit: pull.Commit, AppliedOps: pull.AppliedOps}).check(); err != nil {
		return PcdPullResult{}, err
	}
	var result PcdPullResult
	err := repo.db.Transact(ctx, func(tx *store.Tx) error {
		var err error
		result, err = repo.applyPcdPull(ctx, tx, pull)
		return err
	})
	return result, err
}

func (repo *Repository) applyPcdPull(ctx context.Context, tx *store.Tx, pull PcdPullApply) (PcdPullResult, error) {
	started := time.Now().UTC()
	database, err := repo.lockPcdDatabase(ctx, tx, pull.DatabaseID)
	if err != nil {
		return PcdPullResult{}, err
	}
	if database.Kind == pcddatabase.KindLocal {
		return PcdPullResult{}, fmt.Errorf("%w: local database %d has no upstream", ErrPcdUnsupported, database.ID)
	}
	result := PcdPullResult{Pin: pcdPin(database)}
	from := database.PinnedCommit
	mark, err := repo.pcdEventMark(ctx, tx)
	if err != nil {
		return PcdPullResult{}, err
	}
	if result.Pin.Commit == pull.Commit {
		result.Status = pcdpull.StatusNoChange
		update := tx.Catalog.PcdDatabase.UpdateOneID(database.ID).SetHealth(pcddatabase.HealthOk).ClearLastError().SetCheckedAt(started)
		if database.Kind == pcddatabase.KindBundled && pull.Trigger != pcdpull.TriggerBootstrap {
			update.SetKind(pcddatabase.KindGit) // fetched the bundled commit itself
		}
		if pull.RemoteHead != "" {
			update.SetRemoteHead(pull.RemoteHead)
		}
		if err := update.Exec(ctx); err != nil {
			return PcdPullResult{}, err
		}
		result.PullID, err = repo.recordPcdPull(ctx, tx, database.ID, from, pull.Commit, pull.Trigger, result.Status, result.Stats, started)
		return result, err
	}
	if result.Pin.Revision != pull.ExpectedPinRevision {
		return PcdPullResult{}, fmt.Errorf("%w: database %d is at revision %d, expected %d",
			ErrPcdStalePin, database.ID, result.Pin.Revision, pull.ExpectedPinRevision)
	}
	stats := &result.Stats
	stats.Notices = slices.Clone(pull.Notices)
	pendingBefore, err := repo.pcdPendingPatches(ctx, tx, database.ID)
	if err != nil {
		return PcdPullResult{}, err
	}

	rows, err := tx.Catalog.PcdEntity.Query().Where(pcdentity.DatabaseID(database.ID)).All(ctx)
	if err != nil {
		return PcdPullResult{}, err
	}
	byKey := make(map[entityKey]*ent.PcdEntity, len(rows))
	for _, row := range rows {
		byKey[entityKey{merge.Aggregate(row.Kind), row.Name}] = row
	}
	docs := make(map[entityKey]PcdPullDoc, len(pull.Docs))
	for _, doc := range pull.Docs {
		key := entityKey{doc.Kind, doc.Name}
		if _, dup := docs[key]; dup {
			return PcdPullResult{}, fmt.Errorf("PCD pull lists %s %q twice", doc.Kind, doc.Name)
		}
		docs[key] = doc
	}

	// Journaled renames first (PRF-029): the entity keeps its id.
	renamed := map[int64]bool{}
	for _, r := range pull.Renames {
		from, to := entityKey{merge.Aggregate(r.Kind), r.OldName}, entityKey{merge.Aggregate(r.Kind), r.NewName}
		row, ok := byKey[from]
		if _, taken := byKey[to]; !ok || taken {
			continue
		}
		delete(byKey, from)
		byKey[to] = row
		renamed[row.ID] = true
		stats.Renames = append(stats.Renames, r)
	}

	resolve := func(kind merge.Aggregate, name string) (int64, bool) {
		key := entityKey{kind, name}
		if _, upstream := docs[key]; !upstream {
			return 0, false
		}
		if row, ok := byKey[key]; ok {
			return row.ID, true
		}
		return 0, false
	}

	// Inferred renames (PRF-030): a removed and an added key of one kind
	// whose docs are equal apart from the name.
	if err := inferPcdRenames(byKey, docs, resolve, renamed, stats); err != nil {
		return PcdPullResult{}, err
	}
	for _, r := range stats.Renames {
		if row, ok := byKey[entityKey{merge.Aggregate(r.Kind), r.NewName}]; ok {
			if err := repo.RecordPcdEvent(ctx, tx, PcdEventSpec{DatabaseID: database.ID, EntityID: row.ID, Type: pcdevent.TypeRenamed,
				Detail: map[string]any{"oldName": r.OldName, "newName": r.NewName, "journal": r.Journal}}); err != nil {
				return PcdPullResult{}, err
			}
		}
	}

	// Create identities for added aggregates so references resolve.
	for _, key := range sortedKeys(docs) {
		if _, ok := byKey[key]; ok {
			continue
		}
		row, err := tx.Catalog.PcdEntity.Create().SetDatabaseID(database.ID).SetKind(pcdentity.Kind(key.kind)).
			SetName(key.name).SetNameFold(validate.FoldName(key.name)).Save(ctx)
		if err != nil {
			return PcdPullResult{}, err
		}
		byKey[key] = row
	}

	for _, key := range sortedKeys(docs) {
		row := byKey[key]
		doc, problems, err := docs[key].Encode(resolve)
		if err != nil {
			return PcdPullResult{}, err
		}
		if err := repo.applyPcdDoc(ctx, tx, database, row, doc, problems, renamed[row.ID], stats); err != nil {
			return PcdPullResult{}, fmt.Errorf("%s %q: %w", key.kind, key.name, err)
		}
	}

	// Removals (PRF-046, PRF-047).
	for key, row := range byKey {
		if _, upstream := docs[key]; upstream {
			continue
		}
		if row.Origin == pcdentity.OriginLocal && row.UpstreamPresent {
			// Upstream dropped the entity a pending local create collided
			// with: the create is in effect again, unconflicted.
			if _, err := tx.Catalog.PcdPatch.Update().Where(pcdpatch.EntityID(row.ID), pcdpatch.Path(pcdCreatePath)).
				SetState(pcdpatch.StateActive).ClearConflictReason().ClearPendingUpstream().Save(ctx); err != nil {
				return PcdPullResult{}, err
			}
			if err := tx.Catalog.PcdEntity.UpdateOneID(row.ID).SetUpstreamPresent(false).ClearUpstreamDoc().AddRevision(1).Exec(ctx); err != nil {
				return PcdPullResult{}, err
			}
			continue
		}
		if row.Origin != pcdentity.OriginUpstream || !row.UpstreamPresent {
			continue
		}
		// A delete patch is satisfied once upstream removes the entity
		// (PRF-038), for example after its draft was published.
		deletes, err := tx.Catalog.PcdPatch.Delete().Where(pcdpatch.EntityID(row.ID), pcdpatch.Path(pcdDeletePath)).Exec(ctx)
		if err != nil {
			return PcdPullResult{}, err
		}
		if deletes > 0 {
			if err := repo.RecordPcdEvent(ctx, tx, PcdEventSpec{DatabaseID: database.ID, EntityID: row.ID, Type: pcdevent.TypeSatisfied,
				Detail: map[string]any{"path": pcdDeletePath, "class": string(merge.ClassSatisfied)}}); err != nil {
				return PcdPullResult{}, err
			}
		}
		patched, err := tx.Catalog.PcdPatch.Query().Where(pcdpatch.EntityID(row.ID)).Exist(ctx)
		if err != nil {
			return PcdPullResult{}, err
		}
		referenced, err := repo.pcdReferenced(ctx, tx, row)
		if err != nil {
			return PcdPullResult{}, err
		}
		update := tx.Catalog.PcdEntity.UpdateOneID(row.ID).SetUpstreamPresent(false).AddRevision(1)
		switch {
		case patched:
			// The last upstream doc stays as the base the patches apply to,
			// so the effective state is unchanged.
			update.SetOrigin(pcdentity.OriginDetached)
			stats.Detached++
			stats.Notices = append(stats.Notices, fmt.Sprintf("%s %q was removed upstream and is kept as a detached copy because it has local changes", key.kind, key.name))
		case referenced:
			update.SetOrigin(pcdentity.OriginDetached)
			stats.Detached++
			stats.Notices = append(stats.Notices, fmt.Sprintf("%s %q was removed upstream and is kept as a detached copy because a slot or local profile uses it", key.kind, key.name))
		default:
			stats.Removed++
		}
		if err := update.Exec(ctx); err != nil {
			return PcdPullResult{}, err
		}
		if patched || referenced {
			// PRF-047: the last effective doc becomes a local create.
			row.Origin, row.UpstreamPresent, row.Revision = pcdentity.OriginDetached, false, row.Revision+1
			if err := repo.refreshDetachedPcdEntity(ctx, tx, database, row); err != nil {
				return PcdPullResult{}, err
			}
			if err := repo.RecordPcdEvent(ctx, tx, PcdEventSpec{DatabaseID: database.ID, EntityID: row.ID, Type: pcdevent.TypeDetached,
				Detail: map[string]any{"kind": string(key.kind), "name": key.name, "patched": patched, "referenced": referenced}}); err != nil {
				return PcdPullResult{}, err
			}
		}
	}

	if _, err := repo.MaterialisePcd(ctx, tx, database.ID); err != nil {
		return PcdPullResult{}, fmt.Errorf("materialise: %w", err)
	}

	if err := repo.storePcdTree(ctx, tx, pcdtreefile.OwnerDatabase, strconv.FormatInt(database.ID, 10), pull.Tree, true); err != nil {
		return PcdPullResult{}, err
	}
	for _, dep := range []*PcdDependencyTree{pull.Dependency, pull.Extension} {
		if dep == nil {
			continue
		}
		if err := repo.storePcdTree(ctx, tx, pcdtreefile.OwnerDependency, dep.URL+"@"+dep.Tag, dep.PcdTree, false); err != nil {
			return PcdPullResult{}, err
		}
	}

	ops := pull.AppliedOps
	if ops == nil {
		ops = []model.PcdAppliedOp{}
	}
	update := tx.Catalog.PcdDatabase.UpdateOneID(database.ID).SetPinnedCommit(pull.Commit).SetAppliedOps(ops).AddPinRevision(1).
		SetHealth(pcddatabase.HealthOk).ClearLastError().SetCheckedAt(started)
	// PRF-015: the first fetched commit converts a bundled database in
	// place; entity ids are kept because the diff is keyed by names.
	if database.Kind == pcddatabase.KindBundled && pull.Trigger != pcdpull.TriggerBootstrap {
		update.SetKind(pcddatabase.KindGit)
	}
	if pull.Manifest != "" {
		update.SetManifest(pull.Manifest)
		if pull.Extension != nil {
			update.SetExtensionVersion(pull.Extension.Tag)
		} else {
			update.ClearExtensionVersion()
		}
	}
	if pull.SchemaVersion != "" {
		update.SetSchemaVersion(pull.SchemaVersion)
	}
	if pull.RemoteHead != "" {
		update.SetRemoteHead(pull.RemoteHead)
	}
	updated, err := update.Save(ctx)
	if err != nil {
		return PcdPullResult{}, err
	}
	result.Pin = pcdPin(updated)
	result.Status = pcdpull.StatusApplied
	result.PullID, err = repo.recordPcdPull(ctx, tx, database.ID, from, pull.Commit, pull.Trigger, result.Status, *stats, started)
	if err != nil {
		return result, err
	}
	if err := repo.RecordPcdEvent(ctx, tx, PcdEventSpec{DatabaseID: database.ID, Type: pcdevent.TypeApplied, Detail: map[string]any{
		"commit": pull.Commit, "trigger": string(pull.Trigger), "added": stats.Added, "changed": stats.Changed,
		"removed": stats.Removed, "detached": stats.Detached, "conflicts": stats.Conflicts,
	}}); err != nil {
		return result, err
	}
	if pull.OnNewConflicts != nil {
		conflicts, err := repo.pcdNewConflicts(ctx, tx, database.ID, pendingBefore)
		if err != nil {
			return result, err
		}
		if conflicts.Count > 0 {
			conflicts.Commit = pull.Commit
			if err := pull.OnNewConflicts(ctx, tx, database, conflicts); err != nil {
				return result, err
			}
		}
	}
	return result, repo.linkPcdEvents(ctx, tx, database.ID, mark, result.PullID)
}

func (repo *Repository) pcdPendingPatches(ctx context.Context, tx *store.Tx, databaseID int64) ([]*ent.PcdPatch, error) {
	return tx.Catalog.PcdPatch.Query().Where(pcdpatch.StateEQ(pcdpatch.StatePending),
		pcdpatch.HasEntityWith(pcdentity.DatabaseID(databaseID))).All(ctx)
}

// pcdNewConflicts compares the pending patches with those before a pull. A
// patch that stays pending, even against a newer upstream value, is not new.
func (repo *Repository) pcdNewConflicts(ctx context.Context, tx *store.Tx, databaseID int64, before []*ent.PcdPatch) (PcdNewConflicts, error) {
	after, err := repo.pcdPendingPatches(ctx, tx, databaseID)
	if err != nil {
		return PcdNewConflicts{}, err
	}
	// Keyed by entity, layer and path: a rewritten patch keeps its identity.
	key := func(p *ent.PcdPatch) string { return fmt.Sprintf("%d/%s/%s", p.EntityID, p.Layer, p.Path) }
	known := make(map[string]bool, len(before))
	for _, p := range before {
		known[key(p)] = true
	}
	var conflicts PcdNewConflicts
	entities := map[int64]bool{}
	for _, p := range after {
		if !known[key(p)] {
			conflicts.Count++
			entities[p.EntityID] = true
		}
	}
	if len(entities) == 1 {
		for id := range entities {
			if conflicts.Entity, err = tx.Catalog.PcdEntity.Get(ctx, id); err != nil {
				return PcdNewConflicts{}, err
			}
		}
	}
	return conflicts, nil
}

func sortedKeys(docs map[entityKey]PcdPullDoc) []entityKey {
	return slices.SortedFunc(maps.Keys(docs), func(a, b entityKey) int {
		if a.kind != b.kind {
			return compareStrings(string(a.kind), string(b.kind))
		}
		return compareStrings(a.name, b.name)
	})
}

func compareStrings(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// inferPcdRenames pairs removed and added keys of one kind whose docs match
// without their names. A pair is taken only when it is unambiguous.
func inferPcdRenames(byKey map[entityKey]*ent.PcdEntity, docs map[entityKey]PcdPullDoc, resolve PcdResolver,
	renamed map[int64]bool, stats *model.PcdPullStats,
) error {
	removed := map[merge.Aggregate]map[string][]entityKey{}
	for key, row := range byKey {
		if _, upstream := docs[key]; upstream || row.UpstreamDoc == nil || row.Origin != pcdentity.OriginUpstream || !row.UpstreamPresent {
			continue
		}
		doc, err := decodeDoc(row.UpstreamDoc)
		if err != nil {
			return err
		}
		body, err := encodeDoc(withoutName(doc))
		if err != nil {
			return err
		}
		if removed[key.kind] == nil {
			removed[key.kind] = map[string][]entityKey{}
		}
		removed[key.kind][body] = append(removed[key.kind][body], key)
	}
	if len(removed) == 0 {
		return nil
	}
	added := map[merge.Aggregate]map[string][]entityKey{}
	for _, key := range sortedKeys(docs) {
		if _, ok := byKey[key]; ok || removed[key.kind] == nil {
			continue
		}
		doc, _, err := docs[key].Encode(resolve)
		if err != nil {
			return err
		}
		body, err := encodeDoc(withoutName(doc))
		if err != nil {
			return err
		}
		if added[key.kind] == nil {
			added[key.kind] = map[string][]entityKey{}
		}
		added[key.kind][body] = append(added[key.kind][body], key)
	}
	for kind, bodies := range added {
		for body, to := range bodies {
			from := removed[kind][body]
			if len(from) != 1 || len(to) != 1 {
				continue
			}
			row := byKey[from[0]]
			delete(byKey, from[0])
			byKey[to[0]] = row
			renamed[row.ID] = true
			stats.Renames = append(stats.Renames, model.PcdRename{Kind: string(kind), OldName: from[0].name, NewName: to[0].name})
		}
	}
	return nil
}

func withoutName(doc map[string]merge.Value) map[string]merge.Value {
	out := maps.Clone(doc)
	delete(out, "name")
	return out
}

// applyPcdDoc stores one aggregate's upstream doc and re-merges its patches
// when the doc changed (PRF-023).
func (repo *Repository) applyPcdDoc(ctx context.Context, tx *store.Tx, database *ent.PcdDatabase, row *ent.PcdEntity, doc map[string]merge.Value,
	problems []model.PcdProblem, renamed bool, stats *model.PcdPullStats,
) error {
	if problems == nil {
		problems = []model.PcdProblem{}
	}
	encoded, err := encodeDoc(doc)
	if err != nil {
		return err
	}
	if row.Origin == pcdentity.OriginLocal || row.Origin == pcdentity.OriginDetached {
		// A local entity of the same name (PRF-041 duplicate_key), a
		// published draft coming back (PRF-061), or a re-add of a detached
		// entity (PRF-048), which holds its doc as a local create.
		rows, err := tx.Catalog.PcdPatch.Query().Where(pcdpatch.EntityID(row.ID)).All(ctx)
		if err != nil {
			return err
		}
		row.Edges.Database = database
		state, err := entityState(row, rows)
		if err != nil {
			return err
		}
		if state.Create != nil {
			if row.UpstreamDoc != nil && *row.UpstreamDoc == encoded && state.Create.Patch.State == merge.StatePending {
				stats.Unchanged++
				return nil
			}
			var counters PcdPullCounters
			if err := repo.reconcileLocalCreate(ctx, tx, database, row, state, doc, encoded, &counters); err != nil {
				return err
			}
			stats.Changed++
			stats.Conflicts += counters.Conflicts
			return tx.Catalog.PcdEntity.UpdateOneID(row.ID).SetProblems(problems).Exec(ctx)
		}
	}
	if row.UpstreamDoc == nil && row.Origin == pcdentity.OriginUpstream {
		// Added by this pull.
		stats.Added++
		return tx.Catalog.PcdEntity.UpdateOneID(row.ID).SetUpstreamDoc(encoded).SetProblems(problems).Exec(ctx)
	}
	reattach := row.Origin != pcdentity.OriginUpstream || !row.UpstreamPresent
	if reattach {
		// Upstream re-added a removed or detached entity (PRF-048): it is
		// attached again and its patches are re-merged against the new doc
		// under the database strategy.
		if err := tx.Catalog.PcdEntity.UpdateOneID(row.ID).SetOrigin(pcdentity.OriginUpstream).SetUpstreamPresent(true).Exec(ctx); err != nil {
			return err
		}
		row.Origin, row.UpstreamPresent = pcdentity.OriginUpstream, true
	}
	if !slices.Equal(row.Problems, problems) {
		if err := tx.Catalog.PcdEntity.UpdateOneID(row.ID).SetProblems(problems).Exec(ctx); err != nil {
			return err
		}
	}
	if row.UpstreamDoc != nil && *row.UpstreamDoc == encoded && !renamed && !reattach {
		stats.Unchanged++
		return nil
	}
	stats.Changed++
	state, patches, err := repo.loadPcdEntityForWrite(ctx, tx, database, row, 0)
	if err != nil {
		return err
	}
	write, err := repo.updatePcdUpstream(ctx, tx, state, patches, doc)
	if err != nil {
		return err
	}
	if !write.Changed {
		// A rename or re-attach with an equal doc still bumps the revision.
		if err := tx.Catalog.PcdEntity.UpdateOneID(row.ID).AddRevision(1).Exec(ctx); err != nil {
			return err
		}
	}
	for _, p := range write.Patches {
		if p.State == merge.StatePending {
			stats.Conflicts++
		}
	}
	return nil
}

// storePcdTree stores the files as content-addressed blobs with a per-commit
// manifest (PRF-018). For a database, the manifests of other commits are
// dropped; a dependency tree is immutable per url@tag and is written once.
func (repo *Repository) storePcdTree(ctx context.Context, tx *store.Tx, owner pcdtreefile.Owner, key string, tree PcdTree, replace bool) error {
	if tree.Commit == "" || len(tree.Files) == 0 {
		return nil
	}
	exists, err := tx.Catalog.PcdTreeFile.Query().Where(pcdtreefile.OwnerEQ(owner), pcdtreefile.OwnerKey(key), pcdtreefile.Commit(tree.Commit)).Exist(ctx)
	if err != nil {
		return err
	}
	if replace {
		if _, err := tx.Catalog.PcdTreeFile.Delete().Where(pcdtreefile.OwnerEQ(owner), pcdtreefile.OwnerKey(key), pcdtreefile.CommitNEQ(tree.Commit)).Exec(ctx); err != nil {
			return err
		}
	}
	if exists {
		return nil
	}
	paths := slices.Sorted(maps.Keys(tree.Files))
	hashes := make([]string, len(paths))
	for i, path := range paths {
		sum := sha256.Sum256(tree.Files[path])
		hashes[i] = hex.EncodeToString(sum[:])
	}
	have, err := tx.Catalog.PcdBlob.Query().Where(pcdblob.IDIn(hashes...)).IDs(ctx)
	if err != nil {
		return err
	}
	stored := map[string]bool{}
	for _, id := range have {
		stored[id] = true
	}
	for i, path := range paths {
		if !stored[hashes[i]] {
			if err := tx.Catalog.PcdBlob.Create().SetID(hashes[i]).SetContent(tree.Files[path]).Exec(ctx); err != nil {
				return err
			}
			stored[hashes[i]] = true
		}
		if err := tx.Catalog.PcdTreeFile.Create().SetOwner(owner).SetOwnerKey(key).SetCommit(tree.Commit).
			SetPath(path).SetBlobID(hashes[i]).Exec(ctx); err != nil {
			return err
		}
	}
	return nil
}

func (repo *Repository) recordPcdPull(ctx context.Context, tx *store.Tx, databaseID int64, from *string, to string, trigger pcdpull.Trigger,
	status pcdpull.Status, stats model.PcdPullStats, started time.Time,
) (int64, error) {
	create := tx.Catalog.PcdPull.Create().SetDatabaseID(databaseID).SetNillableFromCommit(from).SetTrigger(trigger).
		SetStatus(status).SetStats(stats).SetStartedAt(started).SetFinishedAt(time.Now().UTC())
	if to != "" {
		create.SetToCommit(to)
	}
	row, err := create.Save(ctx)
	if err != nil {
		return 0, err
	}
	return row.ID, nil
}

// PcdPullFailure records a pull that did not reach the apply phase.
type PcdPullFailure struct {
	DatabaseID int64
	Trigger    pcdpull.Trigger
	// Blocked marks an incompatible manifest or a failing op
	// (update_blocked, PRF-024); otherwise the pull failed (error).
	Blocked bool
	Target  string
	File    string
	Error   string
	// OnBlocked, if set, runs in the transaction when this failure blocks a
	// database that the last pull to reach the repository did not leave
	// blocked (PRF-109).
	OnBlocked func(ctx context.Context, tx *store.Tx, database *ent.PcdDatabase) error
}

// RecordPcdPullFailure writes the pull record and the database health. The
// pin and all effective state stay as they were (PRF-024).
func (repo *Repository) RecordPcdPullFailure(ctx context.Context, failure PcdPullFailure) (int64, error) {
	var id int64
	err := repo.db.Transact(ctx, func(tx *store.Tx) error {
		database, err := repo.lockPcdDatabase(ctx, tx, failure.DatabaseID)
		if err != nil {
			return err
		}
		status, health := pcdpull.StatusFailed, pcddatabase.HealthError
		if failure.Blocked {
			status, health = pcdpull.StatusBlocked, pcddatabase.HealthUpdateBlocked
		}
		message := failure.Error
		if failure.File != "" {
			message = failure.File + ": " + message
		}
		if err := tx.Catalog.PcdDatabase.UpdateOneID(database.ID).SetHealth(health).SetLastError(message).
			SetCheckedAt(time.Now().UTC()).Exec(ctx); err != nil {
			return err
		}
		notify := false
		if failure.Blocked && failure.OnBlocked != nil {
			// A fetch failure in between says nothing about compatibility,
			// so it does not end a blocked spell.
			last, err := tx.Catalog.PcdPull.Query().Where(pcdpull.DatabaseID(database.ID), pcdpull.StatusNEQ(pcdpull.StatusFailed)).
				Order(ent.Desc(pcdpull.FieldID)).First(ctx)
			if err != nil && !ent.IsNotFound(err) {
				return err
			}
			notify = last == nil || last.Status != pcdpull.StatusBlocked
		}
		id, err = repo.recordPcdPull(ctx, tx, database.ID, database.PinnedCommit, failure.Target, failure.Trigger, status,
			model.PcdPullStats{File: failure.File, Error: failure.Error}, time.Now().UTC())
		if err != nil {
			return err
		}
		detail := map[string]any{"trigger": string(failure.Trigger), "blocked": failure.Blocked, "error": failure.Error}
		if failure.File != "" {
			detail["file"] = failure.File
		}
		if err := repo.RecordPcdEvent(ctx, tx, PcdEventSpec{DatabaseID: database.ID, PullID: id, Type: pcdevent.TypePullFailed, Detail: detail}); err != nil {
			return err
		}
		if notify {
			return failure.OnBlocked(ctx, tx, database)
		}
		return nil
	})
	return id, err
}

// LoadPcdDependency returns a cached schema dependency tree (PRF-011).
func (repo *Repository) LoadPcdDependency(ctx context.Context, url, tag string) (string, map[string][]byte, bool, error) {
	rows, err := repo.db.Catalog.PcdTreeFile.Query().Where(pcdtreefile.OwnerEQ(pcdtreefile.OwnerDependency),
		pcdtreefile.OwnerKey(url+"@"+tag)).WithBlob().All(ctx)
	if err != nil || len(rows) == 0 {
		return "", nil, false, err
	}
	files := make(map[string][]byte, len(rows))
	for _, row := range rows {
		files[row.Path] = row.Edges.Blob.Content
	}
	return rows[0].Commit, files, true, nil
}

// LoadPcdTree returns a database's stored tree at its pin, if stored.
func (repo *Repository) LoadPcdTree(ctx context.Context, databaseID int64, commit string) (map[string][]byte, bool, error) {
	rows, err := repo.db.Catalog.PcdTreeFile.Query().Where(pcdtreefile.OwnerEQ(pcdtreefile.OwnerDatabase),
		pcdtreefile.OwnerKey(strconv.FormatInt(databaseID, 10)), pcdtreefile.Commit(commit)).WithBlob().All(ctx)
	if err != nil || len(rows) == 0 {
		return nil, false, err
	}
	files := make(map[string][]byte, len(rows))
	for _, row := range rows {
		files[row.Path] = row.Edges.Blob.Content
	}
	return files, true, nil
}
