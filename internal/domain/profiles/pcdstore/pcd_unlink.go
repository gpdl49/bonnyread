package pcdstore

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/gpdl49/bonnyread/internal/platform/store"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/merge"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/validate"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/customformat"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/delayprofile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/delayslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/mediasettingspreset"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/namingpreset"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcddatabase"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdentity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/profilescore"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/qualityprofile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/qualitysizepreset"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotprofile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
)

// Unlinking (07-profiles PRF-013). A database whose materialised rows
// nothing uses is deleted with its entities. Otherwise the unlink is
// refused with the referrers, unless the caller asks to move the in-use
// entities to Local: each is cloned with its reference closure (a
// profile's delay profile and scored formats, a format's regexes) into the
// Local database as drafts, renamed on a name collision (PRF-055), and its
// referrers are repointed to the clone's rows, all in one transaction, so
// a slot is never left without a profile.

// ErrPcdDatabaseInUse refuses an unlink while something uses the
// database's rows.
type ErrPcdDatabaseInUse struct{ Referrers []string }

func (e *ErrPcdDatabaseInUse) Error() string {
	return "the profile database is in use: " + strings.Join(e.Referrers, "; ")
}

// PcdMovedEntity is one entity cloned into Local by an unlink.
type PcdMovedEntity struct {
	From, To int64
	Kind     merge.Aggregate
	Name     string
}

// PcdUnlinkResult reports an unlink.
type PcdUnlinkResult struct {
	Name  string
	Moved []PcdMovedEntity
}

// UnlinkPcdDatabase deletes a database (PRF-013). moveToLocal clones the
// in-use entities into Local and repoints their referrers first.
func (repo *Repository) UnlinkPcdDatabase(ctx context.Context, id int64, moveToLocal bool) (PcdUnlinkResult, error) {
	var out PcdUnlinkResult
	err := repo.db.Transact(ctx, func(tx *store.Tx) error {
		var err error
		out, err = repo.UnlinkPcdDatabaseTx(ctx, tx, id, moveToLocal)
		return err
	})
	return out, err
}

// UnlinkPcdDatabase runs an unlink in the caller's transaction.
func (repo *Repository) UnlinkPcdDatabaseTx(ctx context.Context, tx *store.Tx, id int64, moveToLocal bool) (PcdUnlinkResult, error) {
	database, err := repo.lockPcdDatabase(ctx, tx, id)
	if err != nil {
		return PcdUnlinkResult{}, err
	}
	out := PcdUnlinkResult{Name: database.Name}
	if database.Kind == pcddatabase.KindLocal {
		return out, fmt.Errorf("%w: the Local database cannot be unlinked", ErrPcdUnsupported)
	}
	rows, err := tx.Catalog.PcdEntity.Query().Where(pcdentity.DatabaseID(id)).WithDatabase().All(ctx)
	if err != nil {
		return out, err
	}
	byID := map[int64]*ent.PcdEntity{}
	var used []*ent.PcdEntity
	var referrers []string
	for _, row := range rows {
		byID[row.ID] = row
		inUse, err := repo.pcdReferenced(ctx, tx, row)
		if err != nil {
			return out, err
		}
		if inUse {
			used = append(used, row)
			referrers = append(referrers, fmt.Sprintf("%s %q is in use", row.Kind, row.Name))
		}
	}
	if len(used) > 0 && !moveToLocal {
		return out, &ErrPcdDatabaseInUse{Referrers: referrers}
	}
	if len(used) > 0 {
		if out.Moved, err = repo.moveToLocal(ctx, tx, byID, used); err != nil {
			return out, err
		}
	}
	// Tombstone everything and materialise, so the rows go, then delete.
	ids := make([]int64, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	if len(ids) > 0 {
		if err := tx.Catalog.PcdEntity.Update().Where(pcdentity.IDIn(ids...)).SetOrigin(pcdentity.OriginUpstream).SetUpstreamPresent(false).Exec(ctx); err != nil {
			return out, err
		}
	}
	if _, err := repo.MaterialisePcd(ctx, tx, id); err != nil {
		return out, err
	}
	for _, check := range []func() (bool, error){
		func() (bool, error) {
			return tx.Catalog.QualityProfile.Query().Where(qualityprofile.PcdEntityIDIn(ids...)).Exist(ctx)
		},
		func() (bool, error) {
			return tx.Catalog.CustomFormat.Query().Where(customformat.PcdEntityIDIn(ids...)).Exist(ctx)
		},
		func() (bool, error) {
			return tx.Catalog.DelayProfile.Query().Where(delayprofile.PcdEntityIDIn(ids...)).Exist(ctx)
		},
		func() (bool, error) {
			return tx.Catalog.NamingPreset.Query().Where(namingpreset.PcdEntityIDIn(ids...)).Exist(ctx)
		},
		func() (bool, error) {
			return tx.Catalog.MediaSettingsPreset.Query().Where(mediasettingspreset.PcdEntityIDIn(ids...)).Exist(ctx)
		},
		func() (bool, error) {
			return tx.Catalog.QualitySizePreset.Query().Where(qualitysizepreset.PcdEntityIDIn(ids...)).Exist(ctx)
		},
	} {
		if left, err := check(); err != nil {
			return out, err
		} else if left {
			return out, &ErrPcdDatabaseInUse{Referrers: []string{"a materialised row is still in use"}}
		}
	}
	if len(ids) > 0 {
		if _, err := tx.Catalog.PcdEntity.Delete().Where(pcdentity.IDIn(ids...)).Exec(ctx); err != nil {
			return out, err
		}
	}
	return out, tx.Catalog.PcdDatabase.DeleteOneID(id).Exec(ctx)
}

// moveToLocal clones used entities and their closure into Local and
// repoints the referrers of the used ones.
func (repo *Repository) moveToLocal(ctx context.Context, tx *store.Tx, byID map[int64]*ent.PcdEntity, used []*ent.PcdEntity) ([]PcdMovedEntity, error) {
	local, err := tx.Catalog.PcdDatabase.Query().Where(pcddatabase.KindEQ(pcddatabase.KindLocal)).First(ctx)
	if err != nil {
		return nil, fmt.Errorf("the Local database: %w", err)
	}
	if local, err = repo.lockPcdDatabase(ctx, tx, local.ID); err != nil {
		return nil, err
	}
	docs := map[int64]map[string]merge.Value{}
	doc := func(id int64) (map[string]merge.Value, error) {
		if d, ok := docs[id]; ok {
			return d, nil
		}
		state, err := repo.LoadPcdEntity(ctx, tx, id)
		if err != nil {
			return nil, err
		}
		d, ok, err := EffectivePcdDoc(state)
		if err != nil {
			return nil, err
		}
		if !ok {
			d = nil
		}
		docs[id] = d
		return d, nil
	}
	closure := map[int64]bool{}
	var visit func(id int64) error
	visit = func(id int64) error {
		if closure[id] || byID[id] == nil {
			return nil
		}
		closure[id] = true
		d, err := doc(id)
		if err != nil || d == nil {
			return err
		}
		for _, ref := range docRefs(d) {
			if err := visit(ref); err != nil {
				return err
			}
		}
		return nil
	}
	for _, row := range used {
		if err := visit(row.ID); err != nil {
			return nil, err
		}
	}
	order := []pcdentity.Kind{pcdentity.KindRegex, pcdentity.KindCustomFormat, pcdentity.KindDelayProfile, pcdentity.KindQualityProfile}
	ids := make([]int64, 0, len(closure))
	for id := range closure {
		ids = append(ids, id)
	}
	slices.SortFunc(ids, func(a, b int64) int {
		if d := slices.Index(order, byID[a].Kind) - slices.Index(order, byID[b].Kind); d != 0 {
			return d
		}
		return int(a - b)
	})
	taken := map[string]bool{}
	existing, err := tx.Catalog.PcdEntity.Query().Where(pcdentity.DatabaseID(local.ID)).All(ctx)
	if err != nil {
		return nil, err
	}
	for _, e := range existing {
		taken[string(e.Kind)+"\x00"+e.NameFold] = true
	}
	mapping := map[int64]int64{}
	var moved []PcdMovedEntity
	for _, id := range ids {
		row := byID[id]
		d, err := doc(id)
		if err != nil {
			return nil, err
		}
		if d == nil {
			continue
		}
		clone := remapDoc(d, mapping)
		name := row.Name
		for n := 2; taken[string(row.Kind)+"\x00"+validate.FoldName(name)]; n++ {
			name = fmt.Sprintf("%s (%d)", row.Name, n)
		}
		taken[string(row.Kind)+"\x00"+validate.FoldName(name)] = true
		clone["name"], _ = merge.ValueOf(name)
		to, err := repo.CreatePcdLocalEntity(ctx, tx, PcdLocalCreate{DatabaseID: local.ID, Kind: merge.Aggregate(row.Kind), Layer: merge.LayerDraft, Doc: clone})
		if err != nil {
			return nil, fmt.Errorf("clone %s %q: %w", row.Kind, row.Name, err)
		}
		mapping[id] = to
		moved = append(moved, PcdMovedEntity{From: id, To: to, Kind: merge.Aggregate(row.Kind), Name: name})
	}
	for _, row := range used {
		if err := repo.repoint(ctx, tx, row, mapping[row.ID]); err != nil {
			return nil, err
		}
	}
	return moved, nil
}

// repoint moves the referrers of an entity's materialised row to the row
// of its clone.
func (repo *Repository) repoint(ctx context.Context, tx *store.Tx, row *ent.PcdEntity, to int64) error {
	switch row.Kind {
	case pcdentity.KindQualityProfile:
		// One row per media kind; each kind's referrers move to the
		// clone's row of the same kind.
		froms, err := tx.Catalog.QualityProfile.Query().Where(qualityprofile.PcdEntityID(row.ID)).All(ctx)
		if err != nil {
			return err
		}
		for _, from := range froms {
			next, err := tx.Catalog.QualityProfile.Query().Where(qualityprofile.PcdEntityID(to), qualityprofile.MediaKindEQ(from.MediaKind)).OnlyID(ctx)
			if err != nil {
				return err
			}
			if err := tx.Catalog.SlotProfile.Update().Where(slotprofile.QualityProfileID(from.ID)).SetQualityProfileID(next).Exec(ctx); err != nil {
				return err
			}
			if err := tx.Catalog.TitleSlot.Update().Where(titleslot.QualityProfileID(from.ID)).SetQualityProfileID(next).Exec(ctx); err != nil {
				return err
			}
		}
		return nil
	case pcdentity.KindDelayProfile:
		from, err := tx.Catalog.DelayProfile.Query().Where(delayprofile.PcdEntityID(row.ID)).OnlyID(ctx)
		if err != nil {
			return err
		}
		next, err := tx.Catalog.DelayProfile.Query().Where(delayprofile.PcdEntityID(to)).OnlyID(ctx)
		if err != nil {
			return err
		}
		if err := tx.Catalog.DelaySlot.Update().Where(delayslot.DelayProfileID(from)).SetDelayProfileID(next).Exec(ctx); err != nil {
			return err
		}
		if err := tx.Catalog.TitleSlot.Update().Where(titleslot.DelayProfileOverrideID(from)).SetDelayProfileOverrideID(next).Exec(ctx); err != nil {
			return err
		}
		return tx.Catalog.QualityProfile.Update().Where(qualityprofile.DelayProfileID(from)).
			SetDelayProfileID(next).AddVersion(1).Exec(ctx)
	case pcdentity.KindCustomFormat:
		from, err := tx.Catalog.CustomFormat.Query().Where(customformat.PcdEntityID(row.ID)).OnlyID(ctx)
		if err != nil {
			return err
		}
		next, err := tx.Catalog.CustomFormat.Query().Where(customformat.PcdEntityID(to)).OnlyID(ctx)
		if err != nil {
			return err
		}
		return tx.Catalog.ProfileScore.Update().Where(profilescore.CustomFormatID(from),
			profilescore.HasQualityProfileWith(qualityprofile.PcdEntityIDIsNil())).SetCustomFormatID(next).Exec(ctx)
	}
	return nil
}

var scorePathRef = regexp.MustCompile(`^scores\[(\d+)\]`)

// docRefs lists the entity ids a doc references.
func docRefs(doc map[string]merge.Value) []int64 {
	var out []int64
	for path, v := range doc {
		if m := scorePathRef.FindStringSubmatch(path); m != nil {
			n, _ := strconv.ParseInt(m[1], 10, 64)
			out = append(out, n)
		}
		if path == "delay_profile" {
			var n int64
			if json.Unmarshal(v.JSON(), &n) == nil && n > 0 {
				out = append(out, n)
			}
		}
		var obj map[string]any
		if json.Unmarshal(v.JSON(), &obj) == nil {
			if f, ok := obj["regex"].(float64); ok {
				out = append(out, int64(f))
			}
		}
	}
	return out
}

// remapDoc rewrites a doc's entity references through mapping; a reference
// outside mapping is kept (it becomes an inert reference in Local).
func remapDoc(doc map[string]merge.Value, mapping map[int64]int64) map[string]merge.Value {
	out := make(map[string]merge.Value, len(doc))
	for path, v := range doc {
		if m := scorePathRef.FindStringSubmatch(path); m != nil {
			n, _ := strconv.ParseInt(m[1], 10, 64)
			if to, ok := mapping[n]; ok {
				path = "scores[" + strconv.FormatInt(to, 10) + "]" + path[len(m[0]):]
			}
		}
		if path == "delay_profile" {
			var n int64
			if json.Unmarshal(v.JSON(), &n) == nil {
				if to, ok := mapping[n]; ok {
					v, _ = merge.ValueOf(to)
				}
			}
		}
		var obj map[string]any
		if json.Unmarshal(v.JSON(), &obj) == nil {
			if f, ok := obj["regex"].(float64); ok {
				if to, ok := mapping[int64(f)]; ok {
					obj["regex"] = to
					v, _ = merge.ValueOf(obj)
				}
			}
		}
		out[path] = v
	}
	return out
}
