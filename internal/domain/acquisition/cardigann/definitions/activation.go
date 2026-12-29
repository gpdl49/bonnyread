package definitions

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"strings"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/definition"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/definitionfeed"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/definitionset"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexer"
)

// rewriteIndexers applies the activated set's replaces and legacylinks to the
// configured indexers, in the activation transaction (ACQ-051). A removed
// definition needs no rewrite: Resolve keeps serving its last body.
func rewriteIndexers(ctx context.Context, tx *store.Tx, feedID string, setID int64) error {
	indexers, err := tx.Catalog.Indexer.Query().Where(indexer.DriverEQ(indexer.DriverCardigann)).WithState().All(ctx)
	if err != nil || len(indexers) == 0 {
		return err
	}
	present, err := ActiveIDs(ctx, tx.Catalog)
	if err != nil {
		return err
	}
	defs, err := tx.Catalog.Definition.Query().Where(definition.SetIDEQ(setID), definition.ValidEQ(true)).
		Order(ent.Asc(definition.FieldDefID)).Select(definition.FieldDefID, definition.FieldMeta).All(ctx)
	if err != nil {
		return err
	}
	renamed := map[string]string{}
	for _, d := range defs {
		for _, old := range d.Meta.Replaces {
			// An id some feed still ships is not a rename.
			if _, ok := renamed[old]; !ok && !present[old] {
				renamed[old] = d.DefID
			}
		}
	}
	for _, row := range indexers {
		id, base := row.DefinitionID, row.BaseURL
		// A pinned body keeps its id; its site can still move.
		if next, ok := renamed[id]; ok && row.DefinitionPin == "" {
			id = next
		}
		resolved, err := Resolve(ctx, tx.Catalog, id)
		if err != nil && !errors.Is(err, ErrDefinitionNotFound) {
			return err
		}
		if err == nil && resolved.Feed == feedID {
			base = movedLink(base, resolved.Meta.Links, resolved.Meta.LegacyLinks)
		}
		if id == row.DefinitionID && base == row.BaseURL {
			continue
		}
		if err := row.Update().SetDefinitionID(id).SetBaseURL(base).AddVersion(1).Exec(ctx); err != nil {
			return err
		}
		if row.Edges.State != nil {
			if err := row.Edges.State.Update().ClearCaps().ClearCapsFetchedAt().Exec(ctx); err != nil {
				return err
			}
		}
		if err := tx.Publish(ctx, "health", "indexer.changed", map[string]string{"id": row.ID, "action": "definition_moved"}); err != nil {
			return err
		}
	}
	return nil
}

// movedLink returns the definition's current link when base is one of its
// legacy links, else base. It never moves an https site to plain http.
func movedLink(base string, links, legacy []string) string {
	same := func(a string) bool { return normalLink(a) == normalLink(base) }
	if len(links) == 0 || slices.ContainsFunc(links, same) || !slices.ContainsFunc(legacy, same) {
		return base
	}
	next := links[0]
	if _, err := acquisition.NewIndexer(next, ""); err != nil {
		return base
	}
	if strings.HasPrefix(normalLink(base), "https://") && !strings.HasPrefix(normalLink(next), "https://") {
		return base
	}
	return next
}

func normalLink(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return raw
	}
	u.Scheme, u.Host = strings.ToLower(u.Scheme), strings.ToLower(u.Host)
	u.Path, u.RawPath = strings.TrimRight(u.Path, "/"), strings.TrimRight(u.RawPath, "/")
	return u.String()
}

// ActiveIDs lists the definition ids, valid or not, in the active sets of the
// enabled Cardigann feeds.
func ActiveIDs(ctx context.Context, catalog *ent.Client) (map[string]bool, error) {
	feeds, err := catalog.DefinitionFeed.Query().Where(definitionfeed.EnabledEQ(true),
		definitionfeed.KindEQ(definitionfeed.KindCardigann), definitionfeed.ActiveSetIDNotNil()).All(ctx)
	if err != nil || len(feeds) == 0 {
		return map[string]bool{}, err
	}
	sets := make([]int64, 0, len(feeds))
	for _, f := range feeds {
		sets = append(sets, *f.ActiveSetID)
	}
	ids, err := catalog.Definition.Query().Where(definition.SetIDIn(sets...)).Select(definition.FieldDefID).Strings(ctx)
	out := make(map[string]bool, len(ids))
	for _, id := range ids {
		out[id] = true
	}
	return out, err
}

// prune keeps the RetainedSets newest sets (ACQ-052). From older ones only
// the bodies indexers still need survive: pinned bodies (ACQ-053) and the
// last valid body of a definition the retained sets no longer have (ACQ-051).
func prune(ctx context.Context, catalog *ent.Client, feedID string) error {
	recent, err := catalog.DefinitionSet.Query().
		Where(definitionset.FeedIDEQ(feedID), definitionset.StatusIn(definitionset.StatusStaged, definitionset.StatusRetired)).
		Order(ent.Desc(definitionset.FieldFetchedAt), ent.Desc(definitionset.FieldID)).IDs(ctx)
	if err != nil {
		return err
	}
	stale, err := catalog.DefinitionSet.Query().
		Where(definitionset.FeedIDEQ(feedID), definitionset.StatusEQ(definitionset.StatusPruned)).IDs(ctx)
	if err != nil {
		return err
	}
	if len(recent) >= RetainedSets {
		stale = append(stale, recent[RetainedSets-1:]...)
	}
	if len(stale) == 0 {
		return nil
	}
	keep, err := needed(ctx, catalog, feedID, stale)
	if err != nil {
		return err
	}
	if _, err := catalog.Definition.Delete().
		Where(definition.SetIDIn(stale...), definition.IDNotIn(keep...)).Exec(ctx); err != nil {
		return err
	}
	for _, id := range stale {
		left, err := catalog.Definition.Query().Where(definition.SetIDEQ(id)).Exist(ctx)
		if err != nil {
			return err
		}
		if !left {
			err = catalog.DefinitionSet.DeleteOneID(id).Exec(ctx)
		} else {
			err = catalog.DefinitionSet.UpdateOneID(id).SetStatus(definitionset.StatusPruned).Exec(ctx)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// needed returns the definition rows in stale sets that must survive.
func needed(ctx context.Context, catalog *ent.Client, feedID string, stale []int64) ([]int64, error) {
	indexers, err := catalog.Indexer.Query().Where(indexer.DriverEQ(indexer.DriverCardigann)).All(ctx)
	if err != nil {
		return nil, err
	}
	keep := []int64{}
	for _, row := range indexers {
		rows, err := catalog.Definition.Query().
			Where(definition.DefIDEQ(row.DefinitionID), definition.ValidEQ(true),
				definition.HasSetWith(definitionset.FeedIDEQ(feedID))).
			WithSet().All(ctx)
		if err != nil {
			return nil, err
		}
		// Newest first, matching Resolve's fallback order.
		slices.SortFunc(rows, func(a, b *ent.Definition) int {
			if c := b.Edges.Set.FetchedAt.Compare(a.Edges.Set.FetchedAt); c != 0 {
				return c
			}
			return int(b.SetID - a.SetID)
		})
		retained := func(r *ent.Definition) bool { return !slices.Contains(stale, r.SetID) }
		if len(rows) > 0 && !slices.ContainsFunc(rows, retained) {
			keep = append(keep, rows[0].ID)
		}
		pinned := func(r *ent.Definition) bool { return r.Sha256 == row.DefinitionPin }
		if row.DefinitionPin == "" || slices.ContainsFunc(rows, func(r *ent.Definition) bool { return pinned(r) && retained(r) }) {
			continue
		}
		if i := slices.IndexFunc(rows, pinned); i >= 0 {
			keep = append(keep, rows[i].ID)
		}
	}
	return keep, nil
}

func deleteSets(ctx context.Context, catalog *ent.Client, id int64) error {
	if _, err := catalog.Definition.Delete().Where(definition.SetIDEQ(id)).Exec(ctx); err != nil {
		return err
	}
	return catalog.DefinitionSet.DeleteOneID(id).Exec(ctx)
}
