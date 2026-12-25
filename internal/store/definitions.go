package store

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/gpdl49/bonnyread/internal/acquisition/cardigann/feed"
	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/definition"
	"github.com/gpdl49/bonnyread/internal/store/ent/definitionbody"
	"github.com/gpdl49/bonnyread/internal/store/ent/definitionfeed"
	"github.com/gpdl49/bonnyread/internal/store/ent/definitionset"
)

// RetainedDefinitionSets is how many sets per feed are kept, including the
// active one (ACQ-052).
const RetainedDefinitionSets = 3

var (
	ErrDefinitionNotFound = errors.New("definition not found in the active set")
	ErrDefinitionFeedPin  = errors.New("definition feed changed since it was read")
	ErrDefinitionSetGone  = errors.New("definition set is not retained")
)

// EnsureDefaultDefinitionFeed creates the primary Prowlarr feed at the
// built-in pin (ACQ-042, OPN-001) unless it exists. It returns the feed.
func (store *Store) EnsureDefaultDefinitionFeed(ctx context.Context) (*ent.DefinitionFeed, error) {
	var row *ent.DefinitionFeed
	err := store.Transact(ctx, func(tx *Tx) error {
		var err error
		row, err = tx.Catalog.DefinitionFeed.Query().Where(definitionfeed.NameEQ(feed.DefaultName)).Only(ctx)
		if !ent.IsNotFound(err) {
			return err
		}
		row, err = tx.Catalog.DefinitionFeed.Create().SetName(feed.DefaultName).SetKind(definitionfeed.KindCardigann).
			SetRepository(feed.DefaultRepository).SetPath(feed.DefaultPath).SetSchemaVersion(feed.DefaultSchemaVersion).
			SetPinnedCommit(feed.DefaultCommit).SetPinnedTree(feed.DefaultTree).Save(ctx)
		return err
	})
	return row, err
}

// UpdateDefinitionFeedPin sets the feed's pin inside tx when version still
// matches, and returns the updated feed.
func (tx *Tx) UpdateDefinitionFeedPin(ctx context.Context, name string, version int, pin feed.Pin) (*ent.DefinitionFeed, error) {
	if err := pin.Validate(); err != nil {
		return nil, err
	}
	n, err := tx.Catalog.DefinitionFeed.Update().
		Where(definitionfeed.NameEQ(name), definitionfeed.VersionEQ(version)).
		SetPinnedCommit(pin.Commit).SetPinnedTree(pin.Tree).AddVersion(1).Save(ctx)
	if err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, ErrDefinitionFeedPin
	}
	return tx.Catalog.DefinitionFeed.Query().Where(definitionfeed.NameEQ(name)).Only(ctx)
}

// RecordDefinitionFeedCheck stores the outcome of an update attempt as a
// fixed code; an empty code records success.
func (store *Store) RecordDefinitionFeedCheck(ctx context.Context, feedID int64, code string) error {
	return store.Catalog.DefinitionFeed.UpdateOneID(feedID).SetLastCheckedAt(time.Now().UTC()).SetLastError(code).Exec(ctx)
}

// ActiveDefinitionSet returns the feed's active set, or nil.
func ActiveDefinitionSet(ctx context.Context, client *ent.Client, feedID int64) (*ent.DefinitionSet, error) {
	row, err := client.DefinitionSet.Query().
		Where(definitionset.FeedIDEQ(feedID), definitionset.StatusEQ(definitionset.StatusActive)).Only(ctx)
	if ent.IsNotFound(err) {
		return nil, nil
	}
	return row, err
}

// StageDefinitionSet stores validated feed files as a staged set (ACQ-045
// steps 3–5). A file that failed validation never replaces a valid body: if
// the active set has a body for that id, the new set carries it forward
// (ACQ-048); otherwise the id is absent from the set. Staging the same
// commit again returns the existing set.
func (store *Store) StageDefinitionSet(ctx context.Context, feedID int64, pin feed.Pin, defs []feed.Definition) (*ent.DefinitionSet, error) {
	var set *ent.DefinitionSet
	err := store.Transact(ctx, func(tx *Tx) error {
		var err error
		set, err = tx.Catalog.DefinitionSet.Query().Where(definitionset.FeedIDEQ(feedID), definitionset.CommitEQ(pin.Commit)).Only(ctx)
		if !ent.IsNotFound(err) {
			return err
		}
		previous := map[string]*ent.Definition{}
		var previousCommit string
		if active, err := ActiveDefinitionSet(ctx, tx.Catalog, feedID); err != nil {
			return err
		} else if active != nil {
			previousCommit = active.Commit
			rows, err := tx.Catalog.Definition.Query().Where(definition.SetIDEQ(active.ID)).All(ctx)
			if err != nil {
				return err
			}
			for _, row := range rows {
				previous[row.DefID] = row
			}
		}
		report := feed.Report{Definitions: len(defs)}
		type pending struct {
			def     feed.Definition
			carried *ent.Definition
		}
		var rows []pending
		seen := map[string]bool{}
		for _, d := range defs {
			seen[d.ID] = true
			old := previous[d.ID]
			if !d.Valid {
				report.Invalid++
				report.Failures = append(report.Failures, feed.Failure{ID: d.ID, Errors: d.Errors, Issues: d.Issues})
				if old != nil {
					report.Carried++
					rows = append(rows, pending{def: d, carried: old})
				}
				continue
			}
			report.Valid++
			switch {
			case old == nil:
				report.Added = append(report.Added, d.ID)
			case old.Sha256 != d.SHA256:
				report.Changed = append(report.Changed, d.ID)
			}
			rows = append(rows, pending{def: d})
		}
		for id := range previous {
			if !seen[id] {
				report.Removed = append(report.Removed, id)
			}
		}
		slices.Sort(report.Removed)
		set, err = tx.Catalog.DefinitionSet.Create().SetFeedID(feedID).SetCommit(pin.Commit).SetTree(pin.Tree).
			SetReport(report).Save(ctx)
		if err != nil {
			return err
		}
		creates := make([]*ent.DefinitionCreate, 0, len(rows))
		for _, r := range rows {
			c := tx.Catalog.Definition.Create().SetSetID(set.ID).SetDefID(r.def.ID)
			if r.carried != nil {
				from := previousCommit
				if r.carried.CarriedFrom != nil {
					from = *r.carried.CarriedFrom
				}
				c.SetSha256(r.carried.Sha256).SetMeta(r.carried.Meta).SetCarriedFrom(from)
			} else {
				if _, err := tx.SQL.ExecContext(ctx, Bind(tx.IsPostgres(), `INSERT INTO definition_bodies (id, body) VALUES (?, ?)
					ON CONFLICT(id) DO NOTHING`), r.def.SHA256, string(r.def.Body)); err != nil {
					return err
				}
				c.SetSha256(r.def.SHA256).SetMeta(r.def.Meta)
			}
			creates = append(creates, c)
		}
		for chunk := range slices.Chunk(creates, 200) {
			if err := tx.Catalog.Definition.CreateBulk(chunk...).Exec(ctx); err != nil {
				return err
			}
		}
		return nil
	})
	return set, err
}

// ActivateDefinitionSet makes a staged or retained set the feed's active set
// in one transaction, retires the previous one (ACQ-050) and prunes sets
// beyond the retention limit (ACQ-052). Re-activating a retired set is the
// "revert to previous set" action.
func (store *Store) ActivateDefinitionSet(ctx context.Context, feedID int64, commit string) (*ent.DefinitionSet, error) {
	var set *ent.DefinitionSet
	err := store.Transact(ctx, func(tx *Tx) error {
		var err error
		set, err = tx.Catalog.DefinitionSet.Query().Where(definitionset.FeedIDEQ(feedID), definitionset.CommitEQ(commit)).Only(ctx)
		if ent.IsNotFound(err) {
			return ErrDefinitionSetGone
		}
		if err != nil || set.Status == definitionset.StatusActive {
			return err
		}
		now := time.Now().UTC()
		if err := tx.Catalog.DefinitionSet.Update().
			Where(definitionset.FeedIDEQ(feedID), definitionset.StatusEQ(definitionset.StatusActive)).
			SetStatus(definitionset.StatusRetired).Exec(ctx); err != nil {
			return err
		}
		set, err = tx.Catalog.DefinitionSet.UpdateOne(set).SetStatus(definitionset.StatusActive).SetActivatedAt(now).Save(ctx)
		if err != nil {
			return err
		}
		return pruneDefinitionSets(ctx, tx.Catalog, feedID)
	})
	return set, err
}

// pruneDefinitionSets keeps the active set and the most recently activated
// or fetched sets up to the retention limit, then drops unreferenced bodies.
func pruneDefinitionSets(ctx context.Context, client *ent.Client, feedID int64) error {
	sets, err := client.DefinitionSet.Query().Where(definitionset.FeedIDEQ(feedID)).All(ctx)
	if err != nil {
		return err
	}
	recent := func(s *ent.DefinitionSet) time.Time {
		if s.ActivatedAt != nil {
			return *s.ActivatedAt
		}
		return s.FetchedAt
	}
	slices.SortFunc(sets, func(a, b *ent.DefinitionSet) int {
		if a.Status == definitionset.StatusActive {
			return -1
		}
		if b.Status == definitionset.StatusActive {
			return 1
		}
		return recent(b).Compare(recent(a))
	})
	var drop []int64
	for i, s := range sets {
		if i >= RetainedDefinitionSets {
			drop = append(drop, s.ID)
		}
	}
	if len(drop) == 0 {
		return nil
	}
	if _, err := client.Definition.Delete().Where(definition.SetIDIn(drop...)).Exec(ctx); err != nil {
		return err
	}
	if _, err := client.DefinitionSet.Delete().Where(definitionset.IDIn(drop...)).Exec(ctx); err != nil {
		return err
	}
	referenced, err := client.Definition.Query().Unique(true).Select(definition.FieldSha256).Strings(ctx)
	if err != nil {
		return err
	}
	_, err = client.DefinitionBody.Delete().Where(definitionbody.IDNotIn(referenced...)).Exec(ctx)
	return err
}

// ResolvedDefinition is a definition body in use for an id.
type ResolvedDefinition struct {
	ID     string
	SHA256 string
	Commit string // the active set's commit
	Meta   feed.Meta
	Body   []byte
}

// ActiveDefinition resolves an id in the feed's active set (ACQ-054 for a
// single primary feed). Reads see one set: the row and body come from the
// set that is active when the query runs (ACQ-050).
func (store *Store) ActiveDefinition(ctx context.Context, feedName, id string) (ResolvedDefinition, error) {
	row, err := store.Catalog.Definition.Query().Where(definition.DefIDEQ(id), definition.HasSetWith(
		definitionset.StatusEQ(definitionset.StatusActive),
		definitionset.HasFeedWith(definitionfeed.NameEQ(feedName), definitionfeed.EnabledEQ(true)),
	)).WithSet().Only(ctx)
	if ent.IsNotFound(err) {
		return ResolvedDefinition{}, ErrDefinitionNotFound
	}
	if err != nil {
		return ResolvedDefinition{}, err
	}
	body, err := store.Catalog.DefinitionBody.Get(ctx, row.Sha256)
	if err != nil {
		return ResolvedDefinition{}, err
	}
	return ResolvedDefinition{ID: row.DefID, SHA256: row.Sha256, Commit: row.Edges.Set.Commit, Meta: row.Meta, Body: []byte(body.Body)}, nil
}
