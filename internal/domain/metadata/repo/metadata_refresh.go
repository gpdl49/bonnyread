package repo

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/metadatarefresh"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/metadatasourcestate"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/predicate"
)

// Refresh roots and change-feed cursors of the metadata refresh planner
// (MET-070 to MET-075).

// inChunk bounds the values of one IN list.
const inChunk = 500

// RefreshRootInput creates a refresh root for a catalog entity.
type RefreshRootInput struct {
	Source, Kind, ID string
	ItemID, EntityID int64
	Policy           string
	NextDueAt        time.Time
	Priority         string // empty means due
}

// EnsureRefreshRoot creates the root unless it exists. It reports whether it
// created one; an existing root keeps its schedule.
func (repo *Repository) EnsureRefreshRoot(ctx context.Context, in RefreshRootInput) (bool, error) {
	exists, err := repo.db.Catalog.MetadataRefresh.Query().Where(rootRef(in.Source, in.Kind, in.ID)).Exist(ctx)
	if err != nil || exists {
		return false, err
	}
	create := repo.db.Catalog.MetadataRefresh.Create().SetRootSource(in.Source).SetRootKind(in.Kind).SetRootID(in.ID).
		SetPolicy(metadatarefresh.Policy(in.Policy)).SetNextDueAt(in.NextDueAt.UTC())
	if in.ItemID != 0 {
		create.SetItemID(in.ItemID)
	} else {
		create.SetEntityID(in.EntityID)
	}
	if in.Priority != "" {
		create.SetPriority(metadatarefresh.Priority(in.Priority))
	}
	err = create.Exec(ctx)
	if ent.IsConstraintError(err) { // another node created it
		return false, nil
	}
	return err == nil, err
}

// EnsureTVRefreshRoots creates a tv_continuing root for every active TVDB
// series that has none, with next_due_at spread evenly over spread from now.
// It is the backfill for series added before the planner existed.
func (repo *Repository) EnsureTVRefreshRoots(ctx context.Context, now time.Time, spread time.Duration) (int, error) {
	ids, err := repo.db.Catalog.ExternalID.Query().Where(externalid.ProviderEQ("tvdb"), externalid.NamespaceEQ("series"),
		externalid.StateEQ(externalid.StateActive), externalid.HasEntityWith(entity.KindEQ(entity.KindSeries))).
		Order(ent.Asc(externalid.FieldID)).All(ctx)
	if err != nil || len(ids) == 0 {
		return 0, err
	}
	known, err := repo.db.Catalog.MetadataRefresh.Query().Where(metadatarefresh.RootSourceEQ("tvdb"),
		metadatarefresh.RootKindEQ("series")).Select(metadatarefresh.FieldRootID).Strings(ctx)
	if err != nil {
		return 0, err
	}
	have := make(map[string]bool, len(known))
	for _, id := range known {
		have[id] = true
	}
	missing := slices.DeleteFunc(ids, func(id *ent.ExternalID) bool { return have[id.Value] })
	created := 0
	for i, id := range missing {
		due := now.Add(spread * time.Duration(i) / time.Duration(len(missing)))
		ok, err := repo.EnsureRefreshRoot(ctx, RefreshRootInput{Source: "tvdb", Kind: "series", ID: id.Value,
			EntityID: *id.EntityID, Policy: "tv_continuing", NextDueAt: due})
		if err != nil {
			return created, err
		}
		if ok {
			created++
		}
	}
	return created, nil
}

// RefreshRoot returns the root of a source reference.
func (repo *Repository) RefreshRoot(ctx context.Context, source, kind, id string) (*ent.MetadataRefresh, error) {
	return repo.db.Catalog.MetadataRefresh.Query().Where(rootRef(source, kind, id)).Only(ctx)
}

func rootRef(source, kind, id string) predicate.MetadataRefresh {
	return metadatarefresh.And(metadatarefresh.RootSourceEQ(source), metadatarefresh.RootKindEQ(kind),
		metadatarefresh.RootIDEQ(id))
}

// ownersOf returns the entities that hold one of the active external IDs.
func (repo *Repository) ownersOf(ctx context.Context, provider string, namespaces, values []string) ([]int64, error) {
	var owners []int64
	for chunk := range slices.Chunk(values, inChunk) {
		ids, err := repo.db.Catalog.ExternalID.Query().Where(externalid.ProviderEQ(provider),
			externalid.NamespaceIn(namespaces...), externalid.ValueIn(chunk...), externalid.StateEQ(externalid.StateActive),
			externalid.EntityIDNotNil()).Select(externalid.FieldEntityID).Ints(ctx)
		if err != nil {
			return nil, err
		}
		for _, id := range ids {
			owners = append(owners, int64(id))
		}
	}
	slices.Sort(owners)
	return slices.Compact(owners), nil
}

// MarkRefreshDue marks the roots of the entities that hold one of the
// external IDs due now with priority change (MET-070). A root is not marked
// before its last success plus floors[policy], an interactive root keeps
// its priority, and an earlier next_due_at is kept. It returns how many
// roots it changed.
func (repo *Repository) MarkRefreshDue(ctx context.Context, provider string, namespaces, values []string, now time.Time,
	floors map[string]time.Duration) (int, error) {
	owners, err := repo.ownersOf(ctx, provider, namespaces, values)
	if err != nil || len(owners) == 0 {
		return 0, err
	}
	now = now.UTC()
	changed := 0
	for chunk := range slices.Chunk(owners, inChunk) {
		roots, err := repo.db.Catalog.MetadataRefresh.Query().Where(metadatarefresh.EntityIDIn(chunk...)).All(ctx)
		if err != nil {
			return changed, err
		}
		for _, root := range roots {
			due := now
			if root.LastSuccessAt != nil {
				if floor := root.LastSuccessAt.Add(floors[string(root.Policy)]); floor.After(due) {
					due = floor.UTC()
				}
			}
			if root.NextDueAt != nil && !root.NextDueAt.After(due) &&
				(root.Priority == metadatarefresh.PriorityInteractive || root.Priority == metadatarefresh.PriorityChange) {
				continue
			}
			update := root.Update()
			if root.NextDueAt == nil || root.NextDueAt.After(due) {
				update.SetNextDueAt(due)
			}
			if root.Priority != metadatarefresh.PriorityInteractive {
				update.SetPriority(metadatarefresh.PriorityChange)
			}
			if err := update.Exec(ctx); err != nil {
				return changed, err
			}
			changed++
		}
	}
	return changed, nil
}

// SpreadRefreshDue marks every root whose entity holds an active external ID
// of provider due within window from now, evenly spread, keeping earlier
// due times (MET-071). It returns how many roots it moved.
func (repo *Repository) SpreadRefreshDue(ctx context.Context, provider string, now time.Time, window time.Duration) (int, error) {
	ids, err := repo.db.Catalog.ExternalID.Query().Where(externalid.ProviderEQ(provider),
		externalid.StateEQ(externalid.StateActive), externalid.EntityIDNotNil()).Select(externalid.FieldEntityID).Ints(ctx)
	if err != nil || len(ids) == 0 {
		return 0, err
	}
	owners := make([]int64, len(ids))
	for i, id := range ids {
		owners[i] = int64(id)
	}
	slices.Sort(owners)
	owners = slices.Compact(owners)
	var roots []*ent.MetadataRefresh
	for chunk := range slices.Chunk(owners, inChunk) {
		rows, err := repo.db.Catalog.MetadataRefresh.Query().Where(metadatarefresh.EntityIDIn(chunk...)).All(ctx)
		if err != nil {
			return 0, err
		}
		roots = append(roots, rows...)
	}
	slices.SortFunc(roots, func(a, b *ent.MetadataRefresh) int { return int(a.ID - b.ID) })
	moved := 0
	for i, root := range roots {
		due := now.Add(window * time.Duration(i) / time.Duration(len(roots))).UTC()
		if root.NextDueAt != nil && !root.NextDueAt.After(due) {
			continue
		}
		if err := root.Update().SetNextDueAt(due).Exec(ctx); err != nil {
			return moved, err
		}
		moved++
	}
	return moved, nil
}

// ClaimRefreshRoots picks at most budget due roots of source, minus those
// already enqueued within lease, in priority order then next_due_at
// (MET-074). It sets their enqueued_at and calls enqueue for each in the same
// transaction, so a root is never claimed without its job.
func (repo *Repository) ClaimRefreshRoots(ctx context.Context, source string, priorities []string, now time.Time,
	budget int, lease time.Duration, enqueue func(tx *store.Tx, root *ent.MetadataRefresh) error) ([]*ent.MetadataRefresh, error) {
	now = now.UTC()
	stale := now.Add(-lease)
	var claimed []*ent.MetadataRefresh
	err := repo.db.Transact(ctx, func(tx *store.Tx) error {
		claimed = nil
		inFlight, err := tx.Catalog.MetadataRefresh.Query().Where(metadatarefresh.RootSourceEQ(source),
			metadatarefresh.EnqueuedAtGT(stale)).Count(ctx)
		if err != nil {
			return err
		}
		left := budget - inFlight
		for _, priority := range priorities {
			if left <= 0 {
				break
			}
			rows, err := tx.Catalog.MetadataRefresh.Query().Where(metadatarefresh.RootSourceEQ(source),
				metadatarefresh.PriorityEQ(metadatarefresh.Priority(priority)), metadatarefresh.NextDueAtLTE(now),
				metadatarefresh.Or(metadatarefresh.EnqueuedAtIsNil(), metadatarefresh.EnqueuedAtLTE(stale))).
				Order(ent.Asc(metadatarefresh.FieldNextDueAt), ent.Asc(metadatarefresh.FieldID)).Limit(left).All(ctx)
			if err != nil {
				return err
			}
			for _, row := range rows {
				row, err := row.Update().SetEnqueuedAt(now).Save(ctx)
				if err != nil {
					return err
				}
				if err := enqueue(tx, row); err != nil {
					return err
				}
				claimed = append(claimed, row)
			}
			left -= len(rows)
		}
		return nil
	})
	return claimed, err
}

// RefreshOutcome is the result of one refresh of a root.
type RefreshOutcome struct {
	At time.Time
	// Success clears the failure count and resets the priority to due.
	Success bool
	// Policy, when set, replaces the root's policy.
	Policy    string
	NextDueAt time.Time
}

// FinishRefresh records a refresh and frees the root for the planner. On
// success the terms deadline is recomputed, which may pull next_due_at in
// (MET-065).
func (repo *Repository) FinishRefresh(ctx context.Context, rootID int64, out RefreshOutcome) (*ent.MetadataRefresh, error) {
	return FinishRefresh(ctx, repo.db.Catalog, rootID, out)
}

// FinishRefresh updates a root using the caller's catalog transaction.
func FinishRefresh(ctx context.Context, client *ent.Client, rootID int64, out RefreshOutcome) (*ent.MetadataRefresh, error) {
	update := client.MetadataRefresh.UpdateOneID(rootID).SetLastAttemptAt(out.At.UTC()).
		SetNextDueAt(out.NextDueAt.UTC()).ClearEnqueuedAt()
	if out.Policy != "" {
		update.SetPolicy(metadatarefresh.Policy(out.Policy))
	}
	if out.Success {
		update.SetLastSuccessAt(out.At.UTC()).SetFailures(0).SetPriority(metadatarefresh.PriorityDue)
	} else {
		update.AddFailures(1)
	}
	root, err := update.Save(ctx)
	if err != nil || !out.Success {
		return root, err
	}
	return refreshTermsDeadline(ctx, client, rootID)
}

// ChangeFeedState is a source's change-feed cursor (MET-070).
type ChangeFeedState struct {
	Cursor, LastPolledAt *time.Time
}

// ChangeFeed returns the source-wide change-feed state.
func (repo *Repository) ChangeFeed(ctx context.Context, source string) (ChangeFeedState, error) {
	row, err := repo.db.Catalog.MetadataSourceState.Query().Where(metadatasourcestate.SourceEQ(source),
		metadatasourcestate.CredentialIDEQ(0)).Only(ctx)
	if ent.IsNotFound(err) {
		return ChangeFeedState{}, nil
	}
	if err != nil {
		return ChangeFeedState{}, err
	}
	return ChangeFeedState{Cursor: row.ChangeCursor, LastPolledAt: row.LastPolledAt}, nil
}

// SetChangeFeed records a poll. A nil cursor keeps the stored cursor.
func (repo *Repository) SetChangeFeed(ctx context.Context, source string, cursor *time.Time, polledAt time.Time) error {
	polledAt = polledAt.UTC()
	update := repo.db.Catalog.MetadataSourceState.Update().Where(metadatasourcestate.SourceEQ(source),
		metadatasourcestate.CredentialIDEQ(0)).SetLastPolledAt(polledAt)
	if cursor != nil {
		update.SetChangeCursor(cursor.UTC())
	}
	n, err := update.Save(ctx)
	if err != nil || n > 0 {
		return err
	}
	err = repo.db.Catalog.MetadataSourceState.Create().SetSource(source).SetLastPolledAt(polledAt).
		SetNillableChangeCursor(cursor).Exec(ctx)
	if ent.IsConstraintError(err) {
		return repo.SetChangeFeed(ctx, source, cursor, polledAt)
	}
	return err
}

// SeriesExternalID returns the value of a series' active external ID, or ""
// when it has none.
func (repo *Repository) SeriesExternalID(ctx context.Context, seriesID int64, provider, namespace string) (string, error) {
	row, err := repo.db.Catalog.ExternalID.Query().Where(externalid.EntityIDEQ(seriesID), externalid.ProviderEQ(provider),
		externalid.NamespaceEQ(namespace), externalid.StateEQ(externalid.StateActive)).Only(ctx)
	if ent.IsNotFound(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return row.Value, nil
}

// LinkExternalID records an external ID of a catalog entity unless the entity
// already has one for that provider and namespace, or the ID belongs to
// another row. It reports whether the entity now holds value.
func (repo *Repository) LinkExternalID(ctx context.Context, entityID int64, provider, namespace, value string) (bool, error) {
	var linked bool
	err := repo.db.Transact(ctx, func(tx *store.Tx) error {
		var err error
		var added bool
		linked, added, err = linkExternalID(ctx, tx, entityID, provider, namespace, value)
		if err == nil && added && (provider == "tmdb" || provider == "imdb" || provider == "tvmaze") {
			return tx.Publish(ctx, "tv", "catalog.series_identity_linked", struct {
				SeriesID int64 `json:"seriesId,string"`
			}{entityID})
		}
		return err
	})
	return linked, err
}

func linkExternalID(ctx context.Context, tx *store.Tx, entityID int64, provider, namespace, value string) (linked, added bool, err error) {
	now := time.Now().UTC()
	result, err := tx.SQL.ExecContext(ctx, store.Bind(tx.IsPostgres(), `INSERT INTO external_ids
        (provider, namespace, value, entity_id, created_at, updated_at)
        VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`), provider, namespace, value, entityID, now, now)
	if err != nil {
		return false, false, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return false, false, err
	}
	if n == 1 {
		return true, true, nil
	}
	linked, err = tx.Catalog.ExternalID.Query().Where(externalid.ProviderEQ(provider), externalid.NamespaceEQ(namespace),
		externalid.ValueEQ(value), externalid.EntityIDEQ(entityID), externalid.StateEQ(externalid.StateActive)).Exist(ctx)
	return linked, false, err
}

// AnimeExternalID is one anime id to hold on a series or one of its seasons.
type AnimeExternalID struct {
	EntityID            int64
	Provider, Namespace string
	Value               string
}

// AnimeProviders are the providers ReplaceAnimeIDs manages (MET-027).
var AnimeProviders = []string{"anidb", "mal", "anilist"}

// ReplaceAnimeIDs makes the anime external IDs of a series and its seasons
// equal to ids: stale ones are deleted and new ones inserted. An id that
// belongs to another row is skipped. It returns how many rows it inserted
// and deleted.
func (repo *Repository) ReplaceAnimeIDs(ctx context.Context, seriesID int64, ids []AnimeExternalID) (added, removed int, err error) {
	err = repo.db.Transact(ctx, func(tx *store.Tx) error {
		added, removed = 0, 0
		seasons, err := tx.Catalog.Entity.Query().Where(entity.ParentIDEQ(seriesID), entity.KindEQ(entity.KindSeason)).IDs(ctx)
		if err != nil {
			return err
		}
		owners := append(seasons, seriesID)
		for _, id := range ids {
			if !slices.Contains(owners, id.EntityID) || !slices.Contains(AnimeProviders, id.Provider) {
				return errors.New("anime id for an entity outside the series")
			}
		}
		current, err := tx.Catalog.ExternalID.Query().Where(externalid.EntityIDIn(owners...),
			externalid.ProviderIn(AnimeProviders...)).All(ctx)
		if err != nil {
			return err
		}
		for _, row := range current {
			keep := slices.ContainsFunc(ids, func(id AnimeExternalID) bool {
				return id.EntityID == *row.EntityID && id.Provider == row.Provider && id.Namespace == row.Namespace &&
					id.Value == row.Value
			})
			if keep && row.State == externalid.StateActive {
				continue
			}
			if err := tx.Catalog.ExternalID.DeleteOne(row).Exec(ctx); err != nil {
				return err
			}
			removed++
		}
		for _, id := range ids {
			held := slices.ContainsFunc(current, func(row *ent.ExternalID) bool {
				return *row.EntityID == id.EntityID && row.Provider == id.Provider && row.Namespace == id.Namespace &&
					row.Value == id.Value && row.State == externalid.StateActive
			})
			if held {
				continue
			}
			ok, _, err := linkExternalID(ctx, tx, id.EntityID, id.Provider, id.Namespace, id.Value)
			if err != nil {
				return err
			}
			if ok {
				added++
			}
		}
		return nil
	})
	return added, removed, err
}
