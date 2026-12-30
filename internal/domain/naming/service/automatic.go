package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"slices"
	"strconv"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/domain/importing"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/platform/jobkey"
	"github.com/gpdl49/bonnyread/internal/platform/registry"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/predicate"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
)

const renameDebounce = 5 * time.Second

type automaticRenameArgs struct {
	TitleID int64 `json:"titleId,string"`
}

func (automaticRenameArgs) Kind() string { return "library.rename_metadata" }
func (automaticRenameArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{Queue: store.IOQueue, MaxAttempts: 25}
}

type automaticRenameWorker struct {
	river.WorkerDefaults[automaticRenameArgs]
	svc *Service
}

func (svc *Service) Name() string { return "naming" }

func (svc *Service) Register(r *registry.Registrar) error {
	return registry.Job(r, automaticRenameWorker{svc: svc}, registry.JobOptions{})
}

// OnPublish renders with the transaction's catalog and schedules only real
// path diffs. The outbox, refresh and River insertion commit together.
func (svc *Service) OnPublish(ctx context.Context, tx *store.Tx, row *ent.Event) error {
	var data struct {
		TitleID       int64 `json:"titleId,string"`
		SeriesID      int64 `json:"seriesId,string"`
		To            int64 `json:"to,string"`
		NamingChanged bool  `json:"namingChanged"`
	}
	switch row.Type {
	case "catalog.movie_refreshed", "catalog.series_refreshed", "catalog.series_identity_linked", "catalog.entity_merged", "catalog.identity_rekeyed":
		if err := json.Unmarshal(row.Data, &data); err != nil {
			return err
		}
	default:
		return nil
	}
	var match []predicate.Title
	switch row.Type {
	case "catalog.movie_refreshed":
		if !data.NamingChanged {
			return nil
		}
		match = append(match, title.IDEQ(data.TitleID))
	case "catalog.series_refreshed", "catalog.series_identity_linked":
		if row.Type == "catalog.series_refreshed" && !data.NamingChanged {
			return nil
		}
		match = append(match, title.MediaKindEQ(title.MediaKindTv), title.EntityIDEQ(data.SeriesID))
	default:
		switch row.Topic {
		case "movie":
			match = append(match, title.MediaKindEQ(title.MediaKindMovie), title.ItemIDEQ(data.To))
		case "tv":
			match = append(match, title.MediaKindEQ(title.MediaKindTv), title.EntityIDEQ(data.To))
		default:
			return nil
		}
	}
	owner, err := tx.Catalog.Title.Query().Where(match...).Only(ctx)
	if ent.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	matchJob := river.NewJobListParams().Kinds((automaticRenameArgs{}).Kind()).Where(
		"args ->> 'titleId' = @title", river.NamedArgs{"title": strconv.FormatInt(owner.ID, 10)},
	).States(rivertype.JobStateAvailable, rivertype.JobStateScheduled, rivertype.JobStateRetryable,
		rivertype.JobStatePending, rivertype.JobStateRunning)
	jobs, err := svc.store.Queue.JobListTx(ctx, tx.SQL, matchJob)
	if err != nil {
		return err
	}
	debounceUntil := time.Now().UTC().Add(renameDebounce)
	var snoozedID int64
	for _, job := range jobs.Jobs {
		switch {
		case job.State == rivertype.JobStateRunning:
			continue
		case job.State == rivertype.JobStateScheduled && job.ScheduledAt.After(debounceUntil):
			if snoozedID == 0 {
				snoozedID = job.ID
			}
		default:
			return nil
		}
	}
	plan, err := svc.automaticEntries(ctx, tx, owner)
	if err != nil {
		return err
	}
	if snoozedID != 0 {
		if !slices.ContainsFunc(plan.Entries, func(entry RenamePlanEntry) bool { return entry.Status == Rename }) {
			return nil
		}
		woken, err := svc.wakeSnoozedRename(ctx, tx, snoozedID, debounceUntil)
		if err != nil || woken {
			return err
		}
		// The job started meanwhile and may have planned from the old
		// names, so it gets a successor below.
	}
	// An in-flight plan may be about to change the current path back out of
	// date. Give it one successor, even if this refresh restores its source.
	changed := len(jobs.Jobs) > 0 && len(plan.Entries) > 0
	for _, entry := range plan.Entries {
		changed = changed || entry.Status == Rename
	}
	if !changed {
		return nil
	}
	opts := automaticRenameArgs{}.InsertOpts()
	opts.ScheduledAt = time.Now().UTC().Add(renameDebounce)
	_, err = svc.store.Queue.InsertTx(ctx, tx.SQL, automaticRenameArgs{TitleID: owner.ID}, &opts)
	return err
}

func (svc *Service) wakeSnoozedRename(ctx context.Context, tx *store.Tx, id int64, debounceUntil time.Time) (bool, error) {
	if tx.IsPostgres() {
		// River can change this row independently of the catalog writer.
		// Keep a concurrent claim, cancellation or retry intact.
		err := tx.SQL.QueryRowContext(ctx, `SELECT id FROM river_job
			WHERE id = $1 AND state = 'scheduled' AND scheduled_at > $2 FOR UPDATE`, id, debounceUntil).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
	}
	// JobRetryTx leaves Attempt alone. At the limit it adds one permitted
	// attempt so the resumed job can be claimed.
	_, err := svc.store.Queue.JobRetryTx(ctx, tx.SQL, id)
	return err == nil, err
}

func (svc *Service) automaticEntries(ctx context.Context, tx *store.Tx, owner *ent.Title) (RenamePlan, error) {
	var plan RenamePlan
	switch owner.MediaKind {
	case title.MediaKindMovie:
		if owner.ItemID != nil {
			var err error
			plan.SchemeId, err = svc.movie.RenameEntries(ctx, tx, &plan, owner)
			return plan, err
		}
	case title.MediaKindTv:
		err := svc.tv.RenameEntries(ctx, tx, &plan, owner)
		return plan, err
	}
	return plan, nil
}

func (w automaticRenameWorker) Work(ctx context.Context, job *river.Job[automaticRenameArgs]) error {
	db := w.svc.store
	keys, ctx := jobkey.NewRing(ctx, db.State.DB, jobkey.Holder(db.NodeID, job.ID, job.Attempt))
	defer keys.Close(ctx)
	taken, err := keys.TryAcquire(ctx, jobkey.Title(job.Args.TitleID), 1)
	if err != nil {
		return err
	}
	if !taken {
		return river.JobSnooze(3 * time.Second)
	}
	fence := func(ctx context.Context, tx *store.Tx) error {
		if err := db.CheckAttempt(ctx, tx, job.JobRow); err != nil {
			return err
		}
		return keys.Check(ctx, tx.SQL)
	}
	return w.svc.renameTitle(ctx, job.Args.TitleID, fence)
}

func (svc *Service) renameTitle(ctx context.Context, titleID int64, fence importing.ImportFence) error {
	svc.rootReadLock.Lock()
	defer svc.rootReadLock.Unlock()

	prefix := importing.AutomaticRenameTitle(titleID)
	owners, err := importing.LibraryMutationOwners(ctx, svc.store.Catalog, prefix)
	if err != nil {
		return err
	}
	for _, owner := range owners {
		op, found, err := importing.LibraryMutation(ctx, svc.store.Catalog, owner)
		if err != nil {
			return err
		}
		if found {
			if err := svc.resumeAutomaticRename(ctx, owner, op, fence); err != nil && !renameConflict(err) {
				return err
			}
		}
	}

	var plan RenamePlan
	if err := svc.store.Transact(ctx, func(tx *store.Tx) error {
		owner, err := tx.Catalog.Title.Get(ctx, titleID)
		if ent.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		plan, err = svc.automaticEntries(ctx, tx, owner)
		return err
	}); err != nil {
		return err
	}
	return svc.applyAutomaticPlan(ctx, titleID, prefix, plan, fence)
}

func renameConflict(err error) bool {
	return errors.Is(err, errRenameChanged) || errors.Is(err, errRenameOccupied) ||
		errors.Is(err, placement.ErrConflict) || errors.Is(err, fs.ErrExist) ||
		errors.Is(err, importing.ErrMutationRejected)
}

func reportRenameSkip(ctx context.Context, titleID int64, entry RenamePlanEntry, reason string) {
	slog.InfoContext(ctx, "Automatic rename skipped", "title", titleID, "file", entry.MediaFileId,
		"root", entry.RootId, "from", entry.CurrentPath, "to", entry.ProposedPath, "reason", reason)
}

func unavailableRenameRoot(root string) error {
	return fmt.Errorf("automatic rename: library root %s is unavailable", root)
}

// A compensated conflict is terminal. An interrupted compensation is still
// pending and must get another attempt under the same title key.
func (svc *Service) resumeAutomaticRename(ctx context.Context, owner string, plan importing.ImportOpPlan, fence importing.ImportFence) error {
	err := svc.executeRenameFenced(ctx, owner, plan, fence)
	if !renameConflict(err) {
		return err
	}
	_, pending, lookupErr := importing.LibraryMutation(ctx, svc.store.Catalog, owner)
	if lookupErr != nil {
		return lookupErr
	}
	if pending {
		return fmt.Errorf("rename %s still requires recovery: %v", owner, err)
	}
	return err
}
