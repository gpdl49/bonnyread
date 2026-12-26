// Package definitions stores runtime-fetched definition feeds in the catalog
// (03-acquisition §4, OPN-001, OPN-002): feeds, fetched sets and their
// definition bodies, with atomic activation, retention and pins. Cardigann
// feeds are validated here; other kinds (the autobrr IRC feed) bring their
// validator through Updater.Kinds.
package definitions

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/gpdl49/bonnyread/internal/acquisition/cardigann/feed"
	"github.com/gpdl49/bonnyread/internal/httpx"
	"github.com/gpdl49/bonnyread/internal/store"
	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/definition"
	"github.com/gpdl49/bonnyread/internal/store/ent/definitionfeed"
	"github.com/gpdl49/bonnyread/internal/store/ent/definitionset"
)

// ProwlarrFeed is the primary Cardigann feed (ACQ-042, OPN-001).
const ProwlarrFeed = "prowlarr-indexers"

// AutobrrFeed is the IRC announce-definition feed (ACQ-042, OPN-002).
const AutobrrFeed = "autobrr"

// AutobrrPin is the reviewed autobrr revision of internal/indexer/definitions.
// The embedded baseline (internal/acquisition/irc/baseline) was copied from
// the same commit.
var AutobrrPin = Pin{
	Commit: "95d87276de7232208b8741396c04bc9a8dc64eb4",
	Tree:   "c6ab225147adafc58e7eb6301b02a4f28bcb6efd",
}

// BaselinePrefix marks the commit of a set imported from embedded files.
const BaselinePrefix = "embedded:"

// Kind validates the files of a non-Cardigann feed.
type Kind struct {
	IsDefinition func(name string) bool
	Validate     func(name string, data []byte) feed.Result
	// Nested allows one level of subdirectories in the feed path.
	Nested bool
}

// RetainedSets is how many sets per feed are kept, the active one included
// (ACQ-052).
const RetainedSets = 3

// DefaultPin is the reviewed Prowlarr/Indexers revision that the golden
// suite measures (docs/verification/duplication-and-sizing.md). It is a
// commit and tree ID only; no definition content ships with bonnyread.
var DefaultPin = Pin{
	Commit: "223d3b12ee8504ae5175746c6a2ce95a475e5951",
	Tree:   "5bf55e6be5285eddc48cfbaccc5ff4a5c0da8800",
}

type Pin struct{ Commit, Tree string }

var (
	ErrFeedNotFound       = errors.New("definition feed not found")
	ErrFeedDisabled       = errors.New("definition feed is disabled")
	ErrSchemaVersion      = errors.New("definition feed schema version is not supported")
	ErrDefinitionNotFound = errors.New("no valid definition for that id")
	ErrPin                = errors.New("pin needs a full commit and tree ID")
	ErrVersion            = errors.New("definition feed changed")
)

// EnsureDefaultFeeds creates the default feed rows when they are missing. It
// never changes an existing row, so an administrator's pin survives.
func EnsureDefaultFeeds(ctx context.Context, catalog *ent.Client) error {
	for _, create := range []*ent.DefinitionFeedCreate{
		catalog.DefinitionFeed.Create().SetID(ProwlarrFeed).SetKind(definitionfeed.KindCardigann).
			SetRepoURL("https://github.com/Prowlarr/Indexers").SetPath("definitions/v11").SetSchemaVersion(11).
			SetRef("master").SetPrecedence(0).SetPinnedCommit(DefaultPin.Commit).SetPinnedTree(DefaultPin.Tree),
		catalog.DefinitionFeed.Create().SetID(AutobrrFeed).SetKind(definitionfeed.KindIrc).
			SetRepoURL("https://github.com/autobrr/autobrr").SetPath("internal/indexer/definitions").
			SetRef("develop").SetPrecedence(0).SetPinnedCommit(AutobrrPin.Commit).SetPinnedTree(AutobrrPin.Tree),
	} {
		id, _ := create.Mutation().ID()
		exists, err := catalog.DefinitionFeed.Query().Where(definitionfeed.IDEQ(id)).Exist(ctx)
		if err != nil {
			return err
		}
		if exists {
			continue
		}
		if err := create.Exec(ctx); err != nil && !ent.IsConstraintError(err) {
			return err // a constraint error means another node created it
		}
	}
	return nil
}

// ImportBaseline stores embedded files as the first set of a feed and
// activates it, when the feed has no active set yet (ACQ-043). A later
// fetched set always supersedes it. It reports whether it imported.
func ImportBaseline(ctx context.Context, st *store.Store, feedID, sourceCommit string, files []feed.File, kind Kind) (bool, error) {
	imported := false
	err := st.Transact(ctx, func(tx *store.Tx) error {
		row, err := tx.Catalog.DefinitionFeed.Get(ctx, feedID)
		if err != nil || row.ActiveSetID != nil {
			return err
		}
		commit := BaselinePrefix + sourceCommit
		if exists, err := tx.Catalog.DefinitionSet.Query().Where(definitionset.FeedIDEQ(feedID), definitionset.CommitEQ(commit)).Exist(ctx); err != nil || exists {
			return err
		}
		set, err := storeSetFiles(ctx, tx.Catalog, row.ID, commit, feed.TreeID(files), files, time.Now().UTC(), kind, &feed.Report{})
		if err != nil {
			return err
		}
		imported = true
		return activate(ctx, tx.Catalog, row, set.ID, time.Now().UTC())
	})
	if ent.IsConstraintError(err) {
		return false, nil // imported concurrently by another node
	}
	return imported, err
}

// SetPin changes a feed's pin when version matches. The next update fetches
// and activates the new commit.
func SetPin(ctx context.Context, catalog *ent.Client, feedID string, version int, pin Pin) (*ent.DefinitionFeed, error) {
	if (feed.Source{RepoURL: "https://github.com/a/b", Path: "p", Commit: pin.Commit, Tree: pin.Tree}).Validate() != nil {
		return nil, ErrPin
	}
	n, err := catalog.DefinitionFeed.Update().
		Where(definitionfeed.IDEQ(feedID), definitionfeed.VersionEQ(version)).
		SetPinnedCommit(pin.Commit).SetPinnedTree(pin.Tree).SetLastError("").AddVersion(1).Save(ctx)
	if err != nil {
		return nil, err
	}
	if n == 0 {
		if exists, err := catalog.DefinitionFeed.Query().Where(definitionfeed.IDEQ(feedID)).Exist(ctx); err != nil || !exists {
			return nil, errors.Join(ErrFeedNotFound, err)
		}
		return nil, ErrVersion
	}
	return catalog.DefinitionFeed.Get(ctx, feedID)
}

// Updater runs the update job for one feed (ACQ-045).
type Updater struct {
	Store *store.Store
	// Client returns the HTTP client for the archive host, built through the
	// shared egress (default proxy) by the caller.
	Client func(context.Context) (*httpx.Client, error)
	Origin string // archive origin, feed.DefaultOrigin in production
	Now    func() time.Time
	// Kinds validates feeds of other kinds than cardigann, by kind name.
	Kinds map[string]Kind
}

// Outcome reports one update.
type Outcome struct {
	Feed     string      `json:"feed"`
	Commit   string      `json:"commit"`
	Changed  bool        `json:"changed"`
	Fetched  bool        `json:"fetched"`
	Added    int         `json:"added"`
	Modified int         `json:"changedDefinitions"`
	Removed  int         `json:"removed"`
	Report   feed.Report `json:"report"`
}

func (u *Updater) now() time.Time {
	if u.Now != nil {
		return u.Now().UTC()
	}
	return time.Now().UTC()
}

// Update makes the feed's pinned commit the active set. It returns quickly
// when that commit is already active, re-activates a retained set without a
// download, and otherwise fetches, verifies, validates, stores and activates
// the commit in one transaction.
func (u *Updater) Update(ctx context.Context, feedID string) (Outcome, error) {
	out := Outcome{Feed: feedID}
	row, err := u.Store.Catalog.DefinitionFeed.Query().Where(definitionfeed.IDEQ(feedID)).WithActiveSet().Only(ctx)
	if ent.IsNotFound(err) {
		return out, ErrFeedNotFound
	}
	if err != nil {
		return out, err
	}
	if !row.Enabled {
		return out, ErrFeedDisabled
	}
	out.Commit = row.PinnedCommit
	if active := row.Edges.ActiveSet; active != nil && active.Commit == row.PinnedCommit {
		out.Report = active.Report
		return out, u.Store.Catalog.DefinitionFeed.UpdateOneID(feedID).SetLastChecked(u.now()).Exec(ctx)
	}
	kind := cardigannKind
	if row.Kind != definitionfeed.KindCardigann {
		var ok bool
		if kind, ok = u.Kinds[string(row.Kind)]; !ok {
			return out, u.fail(ctx, feedID, ErrKind)
		}
	} else if row.SchemaVersion == nil || !slices.Contains(feed.SupportedSchemaVersions, *row.SchemaVersion) {
		return out, u.fail(ctx, feedID, ErrSchemaVersion)
	}
	retained, err := u.Store.Catalog.DefinitionSet.Query().
		Where(definitionset.FeedIDEQ(feedID), definitionset.CommitEQ(row.PinnedCommit)).Only(ctx)
	if err != nil && !ent.IsNotFound(err) {
		return out, err
	}
	if retained != nil && retained.Tree != row.PinnedTree {
		return out, u.fail(ctx, feedID, feed.ErrTree)
	}
	var files []feed.File
	if retained == nil {
		client, err := u.Client(ctx)
		if err != nil {
			return out, u.fail(ctx, feedID, err)
		}
		defer client.CloseIdleConnections()
		files, err = feed.Fetch(ctx, client, u.Origin, feed.Source{
			RepoURL: row.RepoURL, Path: row.Path, Commit: row.PinnedCommit, Tree: row.PinnedTree, Nested: kind.Nested})
		if err != nil {
			return out, u.fail(ctx, feedID, err)
		}
		out.Fetched = true
	}
	err = u.Store.Transact(ctx, func(tx *store.Tx) error {
		current, err := tx.Catalog.DefinitionFeed.Get(ctx, feedID)
		if err != nil {
			return err
		}
		if current.Version != row.Version {
			return ErrVersion // the pin moved while we fetched; the next run picks it up
		}
		set := retained
		if set == nil {
			if set, err = storeSetFiles(ctx, tx.Catalog, row.ID, row.PinnedCommit, row.PinnedTree, files, u.now(), kind, &out.Report); err != nil {
				return err
			}
		} else {
			out.Report = set.Report
		}
		added, modified, removed, err := diff(ctx, tx.Catalog, row.ActiveSetID, set.ID)
		if err != nil {
			return err
		}
		out.Added, out.Modified, out.Removed = added, modified, removed
		if err := activate(ctx, tx.Catalog, current, set.ID, u.now()); err != nil {
			return err
		}
		out.Changed = true
		return tx.Publish(ctx, "acquisition", "acquisition.definitions_updated", map[string]any{
			"type": "acquisition.definitions_updated", "feed": feedID, "commit": set.Commit,
			"added": added, "changed": modified, "removed": removed,
		})
	})
	return out, err
}

func (u *Updater) fail(ctx context.Context, feedID string, cause error) error {
	// Record a fixed message; errors can carry URLs but never secrets here.
	msg := cause.Error()
	if len(msg) > 500 {
		msg = msg[:500]
	}
	if err := u.Store.Catalog.DefinitionFeed.UpdateOneID(feedID).SetLastChecked(u.now()).SetLastError(msg).Exec(ctx); err != nil {
		return errors.Join(cause, err)
	}
	return cause
}

var cardigannKind = Kind{IsDefinition: feed.IsDefinition, Validate: feed.Validate}

// ErrKind is returned for a feed kind without a validator.
var ErrKind = errors.New("definition feed kind is not supported")

func storeSetFiles(ctx context.Context, catalog *ent.Client, feedID, commit, tree string, files []feed.File, now time.Time, kind Kind, report *feed.Report) (*ent.DefinitionSet, error) {
	builders := make([]*ent.DefinitionCreate, 0, len(files))
	index := map[string]int{}
	results := make([]feed.Result, 0, len(files))
	for _, f := range files {
		if !kind.IsDefinition(f.Name) {
			continue
		}
		result := kind.Validate(f.Name, f.Data)
		sum := sha256.Sum256(f.Data)
		b := catalog.Definition.Create().SetDefID(result.DefID).
			SetSha256(hex.EncodeToString(sum[:])).SetBody(string(f.Data)).SetValid(result.Valid).SetMeta(result.Meta)
		// Ids are unique per set. When two files claim one id (a live
		// definition and a tombstone), a valid live body wins.
		if i, dup := index[result.DefID]; dup {
			if !better(result, results[i]) {
				continue
			}
			builders[i], results[i] = b, result
			continue
		}
		index[result.DefID] = len(builders)
		builders, results = append(builders, b), append(results, result)
	}
	for _, result := range results {
		report.Add(result)
	}
	set, err := catalog.DefinitionSet.Create().SetFeedID(feedID).SetCommit(commit).SetTree(tree).
		SetFetchedAt(now).SetReport(*report).Save(ctx)
	if err != nil {
		return nil, err
	}
	for start := 0; start < len(builders); start += 100 {
		batch := builders[start:min(start+100, len(builders))]
		for _, b := range batch {
			b.SetSetID(set.ID)
		}
		if err := catalog.Definition.CreateBulk(batch...).Exec(ctx); err != nil {
			return nil, fmt.Errorf("store definitions: %w", err)
		}
	}
	return set, nil
}

// activate switches the feed to set in the caller's transaction, retires
// the previous set and prunes retired sets beyond the retention (ACQ-050,
// ACQ-052).
func better(a, b feed.Result) bool {
	if a.Valid != b.Valid {
		return a.Valid
	}
	return a.Meta.Tombstone == nil && b.Meta.Tombstone != nil
}

func activate(ctx context.Context, catalog *ent.Client, row *ent.DefinitionFeed, setID int64, now time.Time) error {
	if err := catalog.DefinitionSet.Update().
		Where(definitionset.FeedIDEQ(row.ID), definitionset.StatusEQ(definitionset.StatusActive), definitionset.IDNEQ(setID)).
		SetStatus(definitionset.StatusRetired).Exec(ctx); err != nil {
		return err
	}
	if err := catalog.DefinitionSet.UpdateOneID(setID).SetStatus(definitionset.StatusActive).Exec(ctx); err != nil {
		return err
	}
	if err := catalog.DefinitionFeed.UpdateOneID(row.ID).SetActiveSetID(setID).SetLastChecked(now).
		SetLastError("").AddVersion(1).Exec(ctx); err != nil {
		return err
	}
	stale, err := catalog.DefinitionSet.Query().
		Where(definitionset.FeedIDEQ(row.ID), definitionset.StatusNEQ(definitionset.StatusActive)).
		Order(ent.Desc(definitionset.FieldFetchedAt), ent.Desc(definitionset.FieldID)).
		Offset(RetainedSets - 1).IDs(ctx)
	if err != nil || len(stale) == 0 {
		return err
	}
	if _, err := catalog.Definition.Delete().Where(definition.SetIDIn(stale...)).Exec(ctx); err != nil {
		return err
	}
	_, err = catalog.DefinitionSet.Delete().Where(definitionset.IDIn(stale...)).Exec(ctx)
	return err
}

func digests(ctx context.Context, catalog *ent.Client, setID int64) (map[string]string, error) {
	rows, err := catalog.Definition.Query().Where(definition.SetIDEQ(setID)).
		Select(definition.FieldDefID, definition.FieldSha256).All(ctx)
	out := make(map[string]string, len(rows))
	for _, r := range rows {
		out[r.DefID] = r.Sha256
	}
	return out, err
}

func diff(ctx context.Context, catalog *ent.Client, previous *int64, next int64) (added, modified, removed int, err error) {
	after, err := digests(ctx, catalog, next)
	if err != nil || previous == nil {
		return len(after), 0, 0, err
	}
	before, err := digests(ctx, catalog, *previous)
	if err != nil {
		return 0, 0, 0, err
	}
	for id, sum := range after {
		switch old, ok := before[id]; {
		case !ok:
			added++
		case old != sum:
			modified++
		}
	}
	for id := range before {
		if _, ok := after[id]; !ok {
			removed++
		}
	}
	return added, modified, removed, nil
}

// Resolved is the body an indexer uses for one definition id.
type Resolved struct {
	Feed   string
	Commit string
	DefID  string
	SHA256 string
	Body   []byte
	Meta   feed.Meta
	// Fallback is set when the active set has no valid body for the id and
	// an older retained set supplied it (ACQ-048).
	Fallback bool
}

// Resolve finds the body for defID across enabled Cardigann feeds in
// precedence order (ACQ-054; custom definitions and native supersession are
// not delivered yet). Within a feed, the active set wins; when its body is
// missing or invalid, the newest retained set with a valid body is used.
func Resolve(ctx context.Context, catalog *ent.Client, defID string) (Resolved, error) {
	return ResolveKind(ctx, catalog, definitionfeed.KindCardigann, defID)
}

// ResolveKind is Resolve for the feeds of one kind.
func ResolveKind(ctx context.Context, catalog *ent.Client, kind definitionfeed.Kind, defID string) (Resolved, error) {
	feeds, err := catalog.DefinitionFeed.Query().
		Where(definitionfeed.EnabledEQ(true), definitionfeed.KindEQ(kind), definitionfeed.ActiveSetIDNotNil()).
		Order(ent.Asc(definitionfeed.FieldPrecedence), ent.Asc(definitionfeed.FieldID)).All(ctx)
	if err != nil {
		return Resolved{}, err
	}
	for _, f := range feeds {
		rows, err := catalog.Definition.Query().
			Where(definition.DefIDEQ(defID), definition.ValidEQ(true), definition.HasSetWith(definitionset.FeedIDEQ(f.ID))).
			WithSet().All(ctx)
		if err != nil {
			return Resolved{}, err
		}
		var best *ent.Definition
		for _, r := range rows {
			if r.SetID == *f.ActiveSetID {
				best = r
				break
			}
			if best == nil || r.Edges.Set.FetchedAt.After(best.Edges.Set.FetchedAt) ||
				(r.Edges.Set.FetchedAt.Equal(best.Edges.Set.FetchedAt) && r.SetID > best.SetID) {
				best = r
			}
		}
		if best != nil {
			return Resolved{Feed: f.ID, Commit: best.Edges.Set.Commit, DefID: defID, SHA256: best.Sha256,
				Body: []byte(best.Body), Meta: best.Meta, Fallback: best.SetID != *f.ActiveSetID}, nil
		}
	}
	return Resolved{}, ErrDefinitionNotFound
}
