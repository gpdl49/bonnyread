package tv

import (
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/registry"
	"github.com/gpdl49/bonnyread/internal/platform/schedule"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/domain/importing"
	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
)

// Workflow details of an import that no further attempt can finish. The row
// keeps its journal and its slot.
const (
	PayloadMissing         = "payload_missing"
	PayloadChanged         = "payload_changed"
	ImportRetriesExhausted = "import_retries_exhausted"
)

// tvPayloadRefusal returns the workflow detail if a failed placement is
// explained by a payload that is gone or no longer matches the journal, or ""
// if another attempt may succeed. It only reads.
func (work *DownloadAttempt) tvPayloadRefusal(ctx context.Context, row *ent.Download, root *ent.RootFolder, cause error) string {
	if ctx.Err() != nil {
		return ""
	}
	// A published file no longer needs its payload, only its catalog record.
	if issue, _ := work.search.inspectRoot(root); issue != "" {
		return ""
	}
	if _, err := os.Lstat(filepath.Join(root.Path, filepath.FromSlash(row.LibraryPath))); !errors.Is(err, fs.ErrNotExist) {
		return ""
	}
	source := filepath.FromSlash(row.SourcePath)
	info, err := os.Lstat(filepath.Join(work.downloadDir, source))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		// Without the category directory, the download root itself may be
		// missing, for example because it is not mounted. The worker's own
		// handle must also agree that the payload is gone.
		// The category is the source's first component: the NZBFast TV
		// category, or the torrent category for a TV torrent.
		top, _, _ := strings.Cut(filepath.ToSlash(source), "/")
		category, err := os.Lstat(filepath.Join(work.downloadDir, top))
		if err != nil || !category.IsDir() {
			return ""
		}
		if _, err := work.files.Inspect(ctx, source); errors.Is(err, fs.ErrNotExist) {
			return PayloadMissing
		}
		return ""
	case err != nil:
		return ""
	case !info.Mode().IsRegular():
		return PayloadChanged
	}
	// Placement reports a mismatch without a path. Do not hash the payload
	// again to explain a failed file operation.
	var operation *fs.PathError
	if errors.As(cause, &operation) {
		return ""
	}
	journaled := placement.Fingerprint{Size: row.SizeBytes, SHA256: row.Sha256}
	if found, err := work.files.Inspect(ctx, source); err == nil && found != journaled {
		return PayloadChanged
	}
	return ""
}

// ImportRecoveryArgs is a separate kind on the TV queue, which older nodes
// that do not know it never work.
type ImportRecoveryArgs struct{}

func (ImportRecoveryArgs) Kind() string { return "tv_import_recovery" }

func (ImportRecoveryArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{Queue: workflow.TVQueue, MaxAttempts: 1, UniqueOpts: managed.IndexerPendingUnique()}
}

// ImportRecoveryWorker blocks imports whose job River discarded. River owns
// finalization and discards a job whose process died on the last attempt
// without running its worker, so the import job cannot do this itself. A
// shutdown is not a failure: River returns the interrupted job unspent.
type ImportRecoveryWorker struct {
	river.WorkerDefaults[ImportRecoveryArgs]
	db *store.Store
}

func ImportRecoveryKind() schedule.Kind {
	return schedule.KindOf(ImportRecoveryArgs{})
}

func ImportRecoverySchedule() schedule.Def {
	return schedule.Def{Key: "system:tv.import_recovery", Kind: ImportRecoveryArgs{}.Kind(), SpecKind: schedule.Interval,
		Spec: time.Minute.String(), Overlap: schedule.Skip, RunOnStart: true}
}

func RegisterImportRecovery(r *registry.Registrar, db *store.Store) error {
	kind := ImportRecoveryKind()
	return registry.Job(r, NewImportRecoveryWorker(db), registry.JobOptions{Schedule: &kind})
}

func NewImportRecoveryWorker(db *store.Store) *ImportRecoveryWorker {
	return &ImportRecoveryWorker{db: db}
}

func (w *ImportRecoveryWorker) Work(ctx context.Context, job *river.Job[ImportRecoveryArgs]) error {
	rows, err := w.db.Catalog.Download.Query().
		Where(download.PhaseEQ(download.PhaseImporting), download.NzbURLNEQ(""), downloadrow.NotTVPack()).All(ctx)
	if err != nil {
		return err
	}
	var failures []error
	for _, row := range rows {
		if err := w.block(ctx, job.JobRow, row.ID); err != nil {
			failures = append(failures, fmt.Errorf("recover TV import %s: %w", row.ID, err))
		}
	}
	return errors.Join(append(failures, recoverPackImports(ctx, w.db, job.JobRow))...)
}

func (w *ImportRecoveryWorker) block(ctx context.Context, job *rivertype.JobRow, id string) error {
	db := w.db
	// Look before claiming: a claim would fence off a running import.
	var stranded *rivertype.JobRow
	err := db.Transact(ctx, func(tx *store.Tx) (err error) {
		stranded, err = w.discarded(ctx, tx, id)
		return err
	})
	if err != nil || stranded == nil {
		return err
	}
	fence, err := db.Claim(ctx, workflow.TVDownloadSubject(id), job)
	if err != nil {
		return err
	}
	return db.Transact(ctx, func(tx *store.Tx) error {
		if err := db.CheckFence(ctx, tx, fence, job); err != nil {
			return err
		}
		stranded, err := w.discarded(ctx, tx, id)
		if err != nil || stranded == nil {
			return err
		}
		var args workflow.Args
		if err := json.Unmarshal(stranded.EncodedArgs, &args); err != nil {
			return err
		}
		row, err := tx.Catalog.Download.Get(ctx, id)
		if err != nil {
			return err
		}
		if row.Phase != download.PhaseImporting || store.CheckTVDownloadResumable(row) != nil {
			return nil
		}
		updated, _, err := tvcatalog.RecordTVObservation(ctx, tx, id, row.Version,
			store.TVObservation{Phase: download.PhaseImportBlocked, Detail: ImportRetriesExhausted})
		if err != nil {
			return err
		}
		if err := PublishDownload(ctx, tx, updated, "updated"); err != nil {
			return err
		}
		return NotifyObservation(ctx, tx, updated, args.Requester)
	})
}

// discarded returns the download's newest import job if River gave up on it
// and no other one is live, or nil. A cancelled job was stopped on purpose.
func (w *ImportRecoveryWorker) discarded(ctx context.Context, tx *store.Tx, id string) (*rivertype.JobRow, error) {
	newest, live, err := ImportJobs(ctx, w.db, tx, id)
	if err != nil || live || newest == nil || newest.State != rivertype.JobStateDiscarded {
		return nil, err
	}
	return newest, nil
}

// ImportJobs returns the download's newest import job and whether any is
// waiting or running. Unlike enqueue, it does not depend on the job's owner.
func ImportJobs(ctx context.Context, db *store.Store, tx *store.Tx, id string) (newest *rivertype.JobRow, live bool, err error) {
	return importJobsForAction(ctx, db, tx, id, workflow.TVImportAction)
}

func importJobsForAction(ctx context.Context, db *store.Store, tx *store.Tx, id, action string) (newest *rivertype.JobRow, live bool, err error) {
	jobs, err := db.Queue.JobListTx(ctx, tx.SQL, river.NewJobListParams().Kinds(workflow.Args{}.Kind()).First(100).
		OrderBy(river.JobListOrderByID, river.SortOrderDesc).Where(
		`args ->> 'action' = @action AND args ->> 'target' = @target`,
		river.NamedArgs{"action": action, "target": id}))
	if err != nil || len(jobs.Jobs) == 0 {
		return nil, false, err
	}
	if action == importing.RetireCleanAction {
		for _, job := range jobs.Jobs {
			if job.State == rivertype.JobStateRunning {
				return job, true, nil
			}
		}
		for _, job := range jobs.Jobs {
			if job.FinalizedAt == nil {
				return job, true, nil
			}
		}
	}
	for _, job := range jobs.Jobs {
		live = live || job.FinalizedAt == nil
	}
	return jobs.Jobs[0], live, nil
}
