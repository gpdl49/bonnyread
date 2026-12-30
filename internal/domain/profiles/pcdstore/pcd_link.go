package pcdstore

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/merge"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcddatabase"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdentity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdpull"
)

// Linked databases and their git settings (07-profiles PRF-010, PRF-012,
// PRF-054).

// PcdLinkSpec describes a git database to link.
type PcdLinkSpec struct {
	Name, ShortName string
	Kind            pcddatabase.Kind
	RepoURL         string
	Branch          string
	Strategy        merge.Strategy
	Policy          pcddatabase.UpdatePolicy
	CheckInterval   int
	// Priority 0 takes one more than the highest priority in use.
	Priority int
	// Token is the access token for a repository that refuses anonymous
	// access (PRF-007); empty for none.
	Token string
	// AuthorName and AuthorEmail are the git identity of published op
	// files (PRF-057); empty for the server default.
	AuthorName, AuthorEmail string
}

// LinkPcdDatabase stores a new git or bundled database.
func (repo *Repository) LinkPcdDatabase(ctx context.Context, spec PcdLinkSpec) (int64, error) {
	var id int64
	err := repo.db.Transact(ctx, func(tx *store.Tx) error {
		var err error
		id, err = repo.LinkPcdDatabaseTx(ctx, tx, spec)
		return err
	})
	return id, err
}

// LinkPcdDatabase stores a new git or bundled database in the caller's
// transaction.
func (repo *Repository) LinkPcdDatabaseTx(ctx context.Context, tx *store.Tx, spec PcdLinkSpec) (int64, error) {
	priority := spec.Priority
	if priority == 0 {
		top, err := tx.Catalog.PcdDatabase.Query().Where(pcddatabase.PriorityNotNil()).
			Order(ent.Desc(pcddatabase.FieldPriority)).First(ctx)
		switch {
		case ent.IsNotFound(err):
			priority = 1
		case err != nil:
			return 0, err
		default:
			priority = *top.Priority + 1
		}
	}
	if err := repo.checkPcdPriority(ctx, tx, 0, priority); err != nil {
		return 0, err
	}
	kind := spec.Kind
	if kind == "" {
		kind = pcddatabase.KindGit
	}
	create := tx.Catalog.PcdDatabase.Create().SetName(spec.Name).SetShortName(spec.ShortName).SetKind(kind).
		SetRepoURL(spec.RepoURL).SetPriority(priority)
	if spec.Branch != "" {
		create.SetBranch(spec.Branch)
	}
	if spec.Strategy != "" {
		create.SetConflictStrategy(pcddatabase.ConflictStrategy(spec.Strategy))
	}
	if spec.Policy != "" {
		create.SetUpdatePolicy(spec.Policy)
	}
	if spec.CheckInterval > 0 {
		create.SetCheckIntervalMin(spec.CheckInterval)
	}
	if spec.Token != "" {
		create.SetAccessToken(spec.Token)
	}
	if spec.AuthorName != "" {
		create.SetGitAuthorName(spec.AuthorName)
	}
	if spec.AuthorEmail != "" {
		create.SetGitAuthorEmail(spec.AuthorEmail)
	}
	row, err := create.Save(ctx)
	if err != nil {
		return 0, err
	}
	return row.ID, nil
}

// SeedPcdDefaults is the first-boot setup: it creates the built-in Local
// database (PRF-016) and links the default database (PRF-014) when no
// profile database exists yet. It returns the default database's id, or 0
// when a database already existed. Two nodes seeding at once collide on the
// unique names; the loser seeds nothing.
func (repo *Repository) SeedPcdDefaults(ctx context.Context, spec PcdLinkSpec) (int64, error) {
	var id int64
	err := repo.db.Transact(ctx, func(tx *store.Tx) error {
		exists, err := tx.Catalog.PcdDatabase.Query().Exist(ctx)
		if err != nil || exists {
			return err
		}
		if err := tx.Catalog.PcdDatabase.Create().SetName("Local").SetShortName("local").SetKind(pcddatabase.KindLocal).
			SetWritable(true).Exec(ctx); err != nil {
			return err
		}
		id, err = repo.LinkPcdDatabaseTx(ctx, tx, spec)
		return err
	})
	if ent.IsConstraintError(err) {
		return 0, nil
	}
	return id, err
}

// PcdSettings changes a database's settings; nil fields are unchanged.
type PcdSettings struct {
	Strategy      *merge.Strategy
	Policy        *pcddatabase.UpdatePolicy
	CheckInterval *int
	Branch        *string
	Priority      *int
	// Token sets the access token; an empty string clears it.
	Token *string
	// AuthorName and AuthorEmail set the publishing identity; an empty
	// string clears it.
	AuthorName, AuthorEmail *string
	// Writable lets a git database take drafts (PRF-036).
	Writable *bool
}

// UpdatePcdSettings applies settings under the database lock (PRF-104).
func (repo *Repository) UpdatePcdSettings(ctx context.Context, id int64, settings PcdSettings) error {
	return repo.db.Transact(ctx, func(tx *store.Tx) error { return repo.UpdatePcdSettingsTx(ctx, tx, id, settings) })
}

// UpdatePcdSettingsTx applies settings in the caller's transaction.
func (repo *Repository) UpdatePcdSettingsTx(ctx context.Context, tx *store.Tx, id int64, settings PcdSettings) error {
	database, err := repo.lockPcdDatabase(ctx, tx, id)
	if err != nil {
		return err
	}
	update := tx.Catalog.PcdDatabase.UpdateOneID(database.ID)
	if settings.Strategy != nil {
		update.SetConflictStrategy(pcddatabase.ConflictStrategy(*settings.Strategy))
	}
	if settings.Policy != nil {
		update.SetUpdatePolicy(*settings.Policy)
	}
	if settings.CheckInterval != nil {
		update.SetCheckIntervalMin(*settings.CheckInterval)
	}
	if settings.Branch != nil {
		if database.Kind == pcddatabase.KindLocal {
			return fmt.Errorf("%w: the local database has no branch", ErrPcdUnsupported)
		}
		update.SetBranch(*settings.Branch)
	}
	if settings.Priority != nil {
		if err := repo.checkPcdPriority(ctx, tx, database.ID, *settings.Priority); err != nil {
			return err
		}
		update.SetPriority(*settings.Priority)
	}
	if settings.Token != nil {
		if database.Kind == pcddatabase.KindLocal && database.RepoURL == nil {
			return fmt.Errorf("%w: the local database has no repository", ErrPcdUnsupported)
		}
		if *settings.Token == "" {
			update.ClearAccessToken()
		} else {
			update.SetAccessToken(*settings.Token)
		}
	}
	if settings.Writable != nil {
		if database.Kind != pcddatabase.KindGit {
			return fmt.Errorf("%w: only a git database can be writable", ErrPcdUnsupported)
		}
		update.SetWritable(*settings.Writable)
	}
	setOrClearText(settings.AuthorName, update.SetGitAuthorName, update.ClearGitAuthorName)
	setOrClearText(settings.AuthorEmail, update.SetGitAuthorEmail, update.ClearGitAuthorEmail)
	return update.Exec(ctx)
}

// ReadPcdDatabase returns one database with its counts.
func (repo *Repository) ReadPcdDatabase(ctx context.Context, id int64) (PcdDatabaseSummary, error) {
	if _, err := repo.db.Catalog.PcdDatabase.Get(ctx, id); err != nil {
		return PcdDatabaseSummary{}, err
	}
	rows, _, err := repo.ListPcdDatabases(ctx, id-1, 1)
	if err != nil {
		return PcdDatabaseSummary{}, err
	}
	if len(rows) == 0 || rows[0].ID != id {
		return PcdDatabaseSummary{}, &ent.NotFoundError{}
	}
	return rows[0], nil
}

// RecordPcdCheck stores the branch head seen by a check (PRF-010).
func (repo *Repository) RecordPcdCheck(ctx context.Context, id int64, head string) error {
	return repo.db.Catalog.PcdDatabase.UpdateOneID(id).SetRemoteHead(head).SetCheckedAt(time.Now().UTC()).Exec(ctx)
}

// PcdDatabasesDue returns the git databases whose update policy checks
// automatically and whose last check is older than their interval.
func (repo *Repository) PcdDatabasesDue(ctx context.Context, now time.Time) ([]*ent.PcdDatabase, error) {
	rows, err := repo.db.Catalog.PcdDatabase.Query().Where(
		pcddatabase.KindIn(pcddatabase.KindGit, pcddatabase.KindBundled),
		pcddatabase.UpdatePolicyIn(pcddatabase.UpdatePolicyAuto, pcddatabase.UpdatePolicyNotify),
		pcddatabase.RepoURLNotNil(),
	).All(ctx)
	if err != nil {
		return nil, err
	}
	var due []*ent.PcdDatabase
	for _, row := range rows {
		if row.CheckedAt == nil || !row.CheckedAt.Add(time.Duration(row.CheckIntervalMin)*time.Minute).After(now) {
			due = append(due, row)
		}
	}
	return due, nil
}

// ListPcdPulls returns up to limit pulls of a database, newest first, with
// ids below before (0 starts).
func (repo *Repository) ListPcdPulls(ctx context.Context, databaseID, before int64, limit int) ([]*ent.PcdPull, int64, error) {
	if _, err := repo.db.Catalog.PcdDatabase.Get(ctx, databaseID); err != nil {
		return nil, 0, err
	}
	query := repo.db.Catalog.PcdPull.Query().Where(pcdpull.DatabaseID(databaseID))
	if before > 0 {
		query.Where(pcdpull.IDLT(before))
	}
	rows, err := query.Order(ent.Desc(pcdpull.FieldID)).Limit(limit + 1).All(ctx)
	if err != nil {
		return nil, 0, err
	}
	more := len(rows) > limit
	if more {
		rows = rows[:limit]
	}
	if len(rows) == 0 {
		return nil, 0, nil
	}
	return rows, nextAfter(more, rows[len(rows)-1].ID), nil
}

// CountPcdEntities counts a database's entities by kind, for tests and the
// first-boot check.
func (repo *Repository) CountPcdEntities(ctx context.Context, databaseID int64) (map[merge.Aggregate]int, error) {
	rows, err := repo.db.Catalog.PcdEntity.Query().Where(pcdentity.DatabaseID(databaseID), pcdentity.UpstreamPresent(true)).All(ctx)
	if err != nil {
		return nil, err
	}
	out := map[merge.Aggregate]int{}
	for _, r := range rows {
		out[merge.Aggregate(r.Kind)]++
	}
	return out, nil
}

// ErrPcdPriorityTaken reports a priority another database holds (PRF-054).
var ErrPcdPriorityTaken = errors.New("the profile database priority is already used")

// checkPcdPriority rejects a priority held by another database. Links and
// settings changes serialise on the PcdDatabase table: SQLite holds the
// writer lock and PostgreSQL takes a table lock in share-row-exclusive
// mode, which conflicts with itself.
func (repo *Repository) checkPcdPriority(ctx context.Context, tx *store.Tx, self int64, priority int) error {
	if tx.IsPostgres() {
		if _, err := tx.SQL.ExecContext(ctx, "LOCK TABLE pcd_databases IN SHARE ROW EXCLUSIVE MODE"); err != nil {
			return err
		}
	}
	taken, err := tx.Catalog.PcdDatabase.Query().Where(pcddatabase.Priority(priority), pcddatabase.IDNEQ(self)).Exist(ctx)
	if err != nil {
		return err
	}
	if taken {
		return fmt.Errorf("%w: %d", ErrPcdPriorityTaken, priority)
	}
	return nil
}

func setOrClearText[U any](v *string, set func(string) U, clear func() U) {
	switch {
	case v == nil:
	case *v == "":
		clear()
	default:
		set(*v)
	}
}
