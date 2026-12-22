package health

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/gpdl49/bonnyread/internal/storage"
	"github.com/gpdl49/bonnyread/internal/store"
)

// Issue codes raised by the built-in checks. platform.temp_space and
// platform.job_abandoned are PLT-094 codes; the root checks deliberately do
// not use platform.root_unavailable, which belongs to the root-marker check.
const (
	CodeStateUnwritable     = "platform.state_unwritable"
	CodeTempSpace           = "platform.temp_space"
	CodeWriterLockLost      = "platform.writer_lock_lost"
	CodeSQLiteUnavailable   = "platform.sqlite_unavailable"
	CodeRootMissing         = "platform.root_missing"
	CodeRootAccess          = "platform.root_access"
	CodeRootSpace           = "platform.root_space"
	CodeRootUnavailable     = "platform.root_unavailable"
	CodeClientUnreachable   = "downloads.client_unreachable"
	CodeClientSettings      = "downloads.client_settings"
	CodeTVClientSettings    = "downloads.tv_client_settings"
	CodeJobBacklog          = "platform.job_backlog"
	CodeJobAbandoned        = "platform.job_abandoned"
	CodeJobFailed           = "platform.job_failed"
	CodeBackupStale         = "platform.backup_stale"
	CodeBackupUnavailable   = "platform.backup_unavailable"
	defaultStateMinFree     = 512 << 20
	defaultRootMinFree      = 1 << 30
	defaultBacklogThreshold = 25
	defaultBacklogAge       = 5 * time.Minute
	// A job counts as abandoned after its timeout plus 30 seconds (PLT-094);
	// the store configures a 30-second timeout for jobs without their own.
	defaultJobTimeout    = 30 * time.Second
	abandonedMargin      = 30 * time.Second
	failedWindow         = 24 * time.Hour
	downloadClientBudget = 20 * time.Second
)

// Root is a configured media root. Writable roots must allow writes and
// keep free space; read-only roots (adoption) only need to be readable.
type Root struct {
	Name     string
	Path     string
	Writable bool
}

// StateCheck covers the state directory and the SQLite writer lock.
type StateCheck struct {
	Dir          string
	MinFreeBytes uint64
	// DB is pinged to show the database answers.
	DB *sql.DB
}

func (StateCheck) ID() string              { return "state" }
func (StateCheck) Scope() Scope            { return ScopeNode }
func (StateCheck) Triggers() []string      { return nil }
func (StateCheck) Interval() time.Duration { return time.Minute }

func (c StateCheck) Run(ctx context.Context) ([]Issue, error) {
	var issues []Issue
	if err := unix.Access(c.Dir, unix.R_OK|unix.W_OK|unix.X_OK); err != nil {
		issues = append(issues, Issue{Code: CodeStateUnwritable, Severity: SeverityError, Subject: "state",
			Args: map[string]any{"path": c.Dir, "reason": reason(err)}})
	}
	minimum := c.MinFreeBytes
	if minimum == 0 {
		minimum = defaultStateMinFree
	}
	if free, err := FreeBytes(c.Dir); err == nil && free < minimum {
		issues = append(issues, Issue{Code: CodeTempSpace, Severity: SeverityError, Subject: "state",
			Args: map[string]any{"path": c.Dir, "freeBytes": free, "minimumBytes": minimum}})
	}
	// This process holds the exclusive flock on .writer.lock. flock locks
	// belong to the open file description, so a second open in this process
	// conflicts while the lock is held. Acquiring it means the lock file was
	// replaced or the lock was lost, and a second writer could start.
	if c.DB != nil && store.IsPostgresDB(c.DB) {
		return issues, nil // PostgreSQL connectivity is checked by readiness.
	}
	lock, err := storage.LockStateDir(c.Dir)
	switch {
	case errors.Is(err, storage.ErrWriterActive):
	case err == nil:
		_ = lock.Close()
		issues = append(issues, Issue{Code: CodeWriterLockLost, Severity: SeverityError, Subject: "state",
			Args: map[string]any{"path": filepath.Join(c.Dir, ".writer.lock")}})
	default:
		issues = append(issues, Issue{Code: CodeWriterLockLost, Severity: SeverityError, Subject: "state",
			Args: map[string]any{"path": filepath.Join(c.Dir, ".writer.lock"), "reason": reason(err)}})
	}
	if c.DB != nil {
		var one int
		if err := c.DB.QueryRowContext(ctx, "SELECT 1").Scan(&one); err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			issues = append(issues, Issue{Code: CodeSQLiteUnavailable, Severity: SeverityError, Subject: "sqlite",
				Args: map[string]any{"database": storage.DatabaseName}})
		}
	}
	return issues, nil
}

// RootsCheck verifies that each configured root exists, has the configured
// access and, when writable, enough free space (DLD-025). It does not read
// the .bonnyread-root marker.
type RootsCheck struct {
	Roots []Root
	// List, when set, adds roots read at run time (the RootFolder catalog).
	List         func(context.Context) ([]Root, error)
	MinFreeBytes uint64
}

func (RootsCheck) ID() string              { return "roots" }
func (RootsCheck) Scope() Scope            { return ScopeNode }
func (RootsCheck) Triggers() []string      { return []string{"resource.changed", "root_folder"} }
func (RootsCheck) Interval() time.Duration { return 5 * time.Minute }

func (c RootsCheck) Run(ctx context.Context) ([]Issue, error) {
	roots := c.Roots
	if c.List != nil {
		listed, err := c.List(ctx)
		if err != nil {
			return nil, err
		}
		roots = append(append([]Root(nil), roots...), listed...)
	}
	minimum := c.MinFreeBytes
	if minimum == 0 {
		minimum = defaultRootMinFree
	}
	var issues []Issue
	for _, root := range roots {
		if root.Path == "" {
			continue
		}
		subject := root.Name
		args := func(extra map[string]any) map[string]any {
			out := map[string]any{"root": root.Name, "path": root.Path}
			for k, v := range extra {
				out[k] = v
			}
			return out
		}
		info, err := os.Stat(root.Path)
		if err != nil || !info.IsDir() {
			why := "not_directory"
			if err != nil {
				why = reason(err)
			}
			issues = append(issues, Issue{Code: CodeRootMissing, Severity: SeverityError, Subject: subject,
				Args: args(map[string]any{"reason": why})})
			continue
		}
		mode, want := uint32(unix.R_OK|unix.X_OK), "read_only"
		if root.Writable {
			mode, want = mode|unix.W_OK, "read_write"
		}
		if err := unix.Access(root.Path, mode); err != nil {
			issues = append(issues, Issue{Code: CodeRootAccess, Severity: SeverityError, Subject: subject,
				Args: args(map[string]any{"access": want, "reason": reason(err)})})
			continue
		}
		if !root.Writable {
			continue
		}
		if free, err := FreeBytes(root.Path); err == nil && free < minimum {
			issues = append(issues, Issue{Code: CodeRootSpace, Severity: SeverityWarning, Subject: subject,
				Args: args(map[string]any{"freeBytes": free, "minimumBytes": minimum})})
		}
	}
	return issues, nil
}

// DownloadClientCheck probes NZBFast through the existing client: Probe
// shows it answers (version check), Settings that its live settings still
// match what the workflow requires.
type DownloadClientCheck struct {
	Name     string
	Probe    func(context.Context) error
	Settings func(context.Context) error
}

func (DownloadClientCheck) ID() string              { return "download_client" }
func (DownloadClientCheck) Scope() Scope            { return ScopeCluster }
func (DownloadClientCheck) Triggers() []string      { return []string{"job"} }
func (DownloadClientCheck) Interval() time.Duration { return 2 * time.Minute }

// The client's errors are generic and never contain the key or URL; the
// issue stores only the client name so nothing secret reaches the API.
func (c DownloadClientCheck) Run(ctx context.Context) ([]Issue, error) {
	if c.Probe == nil {
		return nil, nil
	}
	// Each client request may take 10 seconds; keep the run inside the
	// 30-second job timeout and report a slow client as unreachable.
	parent := ctx
	ctx, cancel := context.WithTimeout(ctx, downloadClientBudget)
	defer cancel()
	if err := c.Probe(ctx); err != nil {
		if parent.Err() != nil {
			return nil, parent.Err()
		}
		return []Issue{{Code: CodeClientUnreachable, Severity: SeverityError, Subject: c.Name,
			Args: map[string]any{"client": c.Name}}}, nil
	}
	if c.Settings != nil {
		if err := c.Settings(ctx); err != nil {
			if parent.Err() != nil {
				return nil, parent.Err()
			}
			if ctx.Err() != nil {
				return []Issue{{Code: CodeClientUnreachable, Severity: SeverityError, Subject: c.Name,
					Args: map[string]any{"client": c.Name}}}, nil
			}
			return []Issue{{Code: CodeClientSettings, Severity: SeverityWarning, Subject: c.Name,
				Args: map[string]any{"client": c.Name}}}, nil
		}
	}
	return nil, nil
}

// JobStats summarises river_job for the jobs check.
type JobStats struct {
	Available       int
	OldestAvailable time.Duration
	Abandoned       int
	OldestRunning   time.Duration
	Discarded       int
}

// River's SQLite driver stores timestamps as text, as RFC 3339 with
// milliseconds and Z from Go or as "YYYY-MM-DD HH:MM:SS" from column
// defaults. julianday() reads both, so comparisons and ages go through it.
const riverTime = "2006-01-02T15:04:05.000Z"

// JobTimeout returns the timeout that a job's worker gives it, as River's
// Worker.Timeout does: zero means the client default and a negative value
// means no limit.
type JobTimeout func(kind string, args []byte) time.Duration

// ReadJobStats reads job backlog, abandoned and recently discarded counts.
// Abandoned means running for longer than the job's timeout and a margin.
// A nil timeout gives every job the default.
func ReadJobStats(ctx context.Context, db *sql.DB, now time.Time, timeout JobTimeout) (JobStats, error) {
	var stats JobStats
	var availableAge, runningAge sql.NullFloat64
	at := func(t time.Time) string { return t.UTC().Format(riverTime) }
	query := `
		SELECT
			coalesce(sum(state = 'available'), 0),
			(julianday(?1) - min(CASE WHEN state = 'available' THEN julianday(scheduled_at) END)) * 86400,
			(julianday(?1) - min(CASE WHEN state = 'running' THEN julianday(attempted_at) END)) * 86400,
			coalesce(sum(state = 'discarded' AND julianday(finalized_at) >= julianday(?2)), 0)
		FROM river_job`
	args := []any{at(now), at(now.Add(-failedWindow))}
	if store.IsPostgresDB(db) {
		query = `SELECT count(*) FILTER (WHERE state = 'available'),
			extract(epoch FROM ($1::timestamptz - min(scheduled_at) FILTER (WHERE state = 'available'))),
			extract(epoch FROM ($1::timestamptz - min(attempted_at) FILTER (WHERE state = 'running'))),
			count(*) FILTER (WHERE state = 'discarded' AND finalized_at >= $2) FROM river_job`
		args = []any{now, now.Add(-failedWindow)}
	}
	err := db.QueryRowContext(ctx, query, args...).Scan(&stats.Available, &availableAge, &runningAge, &stats.Discarded)
	if err != nil {
		return stats, err
	}
	stats.OldestAvailable = seconds(availableAge)
	stats.OldestRunning = seconds(runningAge)
	stats.Abandoned, err = countAbandoned(ctx, db, now, timeout)
	return stats, err
}

// countAbandoned applies the timeouts in Go because they depend on the job's
// arguments. Few jobs run at once, so it reads few rows.
func countAbandoned(ctx context.Context, db *sql.DB, now time.Time, timeout JobTimeout) (int, error) {
	query := `SELECT kind, json(args), (julianday(?1) - julianday(attempted_at)) * 86400 FROM river_job
		WHERE state = 'running' AND julianday(attempted_at) < julianday(?2)`
	args := []any{now.UTC().Format(riverTime), now.Add(-abandonedMargin).UTC().Format(riverTime)}
	if store.IsPostgresDB(db) {
		query = `SELECT kind, args::text, extract(epoch FROM ($1::timestamptz - attempted_at)) FROM river_job
			WHERE state = 'running' AND attempted_at < $2`
		args = []any{now, now.Add(-abandonedMargin)}
	}
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	abandoned := 0
	for rows.Next() {
		var kind string
		var encoded []byte
		var age sql.NullFloat64
		if err := rows.Scan(&kind, &encoded, &age); err != nil {
			return 0, err
		}
		var limit time.Duration
		if timeout != nil {
			limit = timeout(kind, encoded)
		}
		if limit == 0 {
			limit = defaultJobTimeout
		}
		if limit > 0 && seconds(age) > limit+abandonedMargin {
			abandoned++
		}
	}
	return abandoned, rows.Err()
}

func seconds(value sql.NullFloat64) time.Duration {
	if !value.Valid || value.Float64 <= 0 {
		return 0
	}
	return time.Duration(value.Float64 * float64(time.Second)).Round(time.Millisecond)
}

// JobsCheck reports queue backlog, abandoned jobs and recently discarded
// (permanently failed) jobs.
type JobsCheck struct {
	DB *sql.DB
	// Timeout gives jobs their worker's timeout; nil uses the default for all.
	Timeout JobTimeout
	Now     func() time.Time
}

func (JobsCheck) ID() string              { return "jobs" }
func (JobsCheck) Scope() Scope            { return ScopeCluster }
func (JobsCheck) Triggers() []string      { return []string{"job"} }
func (JobsCheck) Interval() time.Duration { return time.Minute }

func (c JobsCheck) Run(ctx context.Context) ([]Issue, error) {
	now := time.Now()
	if c.Now != nil {
		now = c.Now()
	}
	stats, err := ReadJobStats(ctx, c.DB, now, c.Timeout)
	if err != nil {
		return nil, err
	}
	var issues []Issue
	if stats.Available >= defaultBacklogThreshold || stats.OldestAvailable >= defaultBacklogAge {
		issues = append(issues, Issue{Code: CodeJobBacklog, Severity: SeverityWarning, Subject: "queue",
			Args: map[string]any{"available": stats.Available, "oldestAvailableSeconds": int64(stats.OldestAvailable.Seconds())}})
	}
	if stats.Abandoned > 0 {
		issues = append(issues, Issue{Code: CodeJobAbandoned, Severity: SeverityWarning, Subject: "queue",
			Args: map[string]any{"jobs": stats.Abandoned, "oldestRunningSeconds": int64(stats.OldestRunning.Seconds())}})
	}
	if stats.Discarded > 0 {
		issues = append(issues, Issue{Code: CodeJobFailed, Severity: SeverityWarning, Subject: "queue",
			Args: map[string]any{"discarded": stats.Discarded, "windowSeconds": int64(failedWindow.Seconds())}})
	}
	return issues, nil
}

// BackupCheck warns when the newest backup archive in Dir is older than
// MaxAge. It is registered only when a maximum age is configured.
type BackupCheck struct {
	Dir    string
	MaxAge time.Duration
	Now    func() time.Time
}

func (BackupCheck) ID() string              { return "backup" }
func (BackupCheck) Scope() Scope            { return ScopeCluster }
func (BackupCheck) Triggers() []string      { return nil }
func (BackupCheck) Interval() time.Duration { return time.Hour }

func (c BackupCheck) Run(context.Context) ([]Issue, error) {
	now := time.Now()
	if c.Now != nil {
		now = c.Now()
	}
	entries, err := os.ReadDir(c.Dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return []Issue{{Code: CodeBackupUnavailable, Severity: SeverityError, Subject: "backup",
			Args: map[string]any{"directory": c.Dir, "reason": reason(err)}}}, nil
	}
	var newest time.Time
	for _, entry := range entries {
		name := entry.Name()
		if !entry.Type().IsRegular() || !strings.HasPrefix(name, "bonnyread-") || !strings.HasSuffix(name, ".tar.zst") {
			continue
		}
		info, err := entry.Info()
		if err == nil && info.ModTime().After(newest) {
			newest = info.ModTime()
		}
	}
	args := map[string]any{"directory": c.Dir, "maxAgeSeconds": int64(c.MaxAge.Seconds())}
	if newest.IsZero() {
		args["found"] = false
		return []Issue{{Code: CodeBackupStale, Severity: SeverityWarning, Subject: "backup", Args: args}}, nil
	}
	if age := now.Sub(newest); age > c.MaxAge {
		args["found"] = true
		args["ageSeconds"] = int64(age.Seconds())
		return []Issue{{Code: CodeBackupStale, Severity: SeverityWarning, Subject: "backup", Args: args}}, nil
	}
	return nil, nil
}

// FreeBytes returns the bytes available to unprivileged users at path.
func FreeBytes(path string) (uint64, error) {
	var stat unix.Statfs_t
	if err := unix.Statfs(path, &stat); err != nil {
		return 0, err
	}
	return uint64(stat.Bavail) * uint64(stat.Bsize), nil
}

// reason maps an error to a stable code instead of storing its text.
func reason(err error) string {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "not_found"
	case errors.Is(err, fs.ErrPermission):
		return "permission_denied"
	case errors.Is(err, unix.EROFS):
		return "read_only_filesystem"
	default:
		return "unavailable"
	}
}
