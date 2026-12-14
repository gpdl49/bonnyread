package health

import (
	"context"
	"encoding/json"
	"errors"
	"golang.org/x/sys/unix"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/backup"
	"github.com/gpdl49/bonnyread/internal/storage"
)

const (
	minStateFreeBytes = 256 << 20
	minRootFreeBytes  = 1 << 30
	maxBackupAge      = 8 * 24 * time.Hour
	riverStuckAfter   = 2 * time.Minute
	riverBacklogWarn  = 25
)

type Deps struct {
	StateDir      string
	AdoptionRoots []string
	DownloadDir   string
	LibraryDir    string
	Downloader    interface {
		Verify(context.Context, string) error
	}
	QueueStats   func(context.Context) (RiverStats, error)
	BackupsDir   string
	BackupExists bool
}

type RiverStats struct {
	Available int
	Scheduled int
	Running   int
	Retryable int
	Failed    int
	OldestRun time.Duration
}

type stateDirCheck struct{ deps Deps }

func (stateDirCheck) ID() string              { return "state_directory" }
func (stateDirCheck) Scope() Scope            { return ScopeNode }
func (stateDirCheck) Triggers() []string      { return nil }
func (stateDirCheck) Interval() time.Duration { return time.Minute }
func (c stateDirCheck) Run(ctx context.Context) ([]Issue, error) {
	_ = ctx
	var issues []Issue
	lockPath := filepath.Join(c.deps.StateDir, ".writer.lock")
	if _, err := os.Stat(lockPath); err != nil {
		issues = append(issues, Issue{
			Code: "platform.writer_unlocked", Severity: SeverityError, Subject: "state",
			Args: mustArgs(map[string]any{"path": lockPath, "error": err.Error()}),
		})
	}
	free, err := dirFreeBytes(c.deps.StateDir)
	if err != nil {
		issues = append(issues, Issue{
			Code: "platform.temp_space", Severity: SeverityWarning, Subject: "state",
			Args: mustArgs(map[string]any{"error": err.Error()}),
		})
	} else if free < minStateFreeBytes {
		issues = append(issues, Issue{
			Code: "platform.temp_space", Severity: SeverityError, Subject: "state",
			Args: mustArgs(map[string]any{"freeBytes": free, "minimumBytes": minStateFreeBytes}),
		})
	}
	dbPath := filepath.Join(c.deps.StateDir, storage.DatabaseName)
	if _, err := os.Stat(dbPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		issues = append(issues, Issue{
			Code: "platform.sqlite_unavailable", Severity: SeverityError, Subject: "sqlite",
			Args: mustArgs(map[string]any{"error": err.Error()}),
		})
	}
	return issues, nil
}

type libraryRootsCheck struct{ deps Deps }

func (libraryRootsCheck) ID() string              { return "library_roots" }
func (libraryRootsCheck) Scope() Scope            { return ScopeNode }
func (libraryRootsCheck) Triggers() []string      { return []string{"resource.changed"} }
func (libraryRootsCheck) Interval() time.Duration { return 5 * time.Minute }

func (c libraryRootsCheck) Run(ctx context.Context) ([]Issue, error) {
	_ = ctx
	var issues []Issue
	type rootSpec struct {
		path     string
		subject  string
		readOnly bool
	}
	roots := []rootSpec{
		{path: c.deps.DownloadDir, subject: "download", readOnly: false},
		{path: c.deps.LibraryDir, subject: "library", readOnly: false},
	}
	for _, path := range c.deps.AdoptionRoots {
		roots = append(roots, rootSpec{path: path, subject: "adoption:" + path, readOnly: true})
	}
	for _, root := range roots {
		if root.path == "" {
			continue
		}
		info, err := os.Stat(root.path)
		if err != nil {
			issues = append(issues, Issue{
				Code: "platform.root_unavailable", Severity: SeverityError, Subject: root.subject,
				Args: mustArgs(map[string]any{"path": root.path, "error": err.Error()}),
			})
			continue
		}
		if !info.IsDir() {
			issues = append(issues, Issue{
				Code: "platform.root_unavailable", Severity: SeverityError, Subject: root.subject,
				Args: mustArgs(map[string]any{"path": root.path, "error": "not a directory"}),
			})
			continue
		}
		if err := accessMode(root.path, root.readOnly); err != nil {
			issues = append(issues, Issue{
				Code: "platform.root_unavailable", Severity: SeverityError, Subject: root.subject,
				Args: mustArgs(map[string]any{"path": root.path, "error": err.Error()}),
			})
		}
		free, err := dirFreeBytes(root.path)
		if err != nil {
			issues = append(issues, Issue{
				Code: "platform.temp_space", Severity: SeverityWarning, Subject: root.subject,
				Args: mustArgs(map[string]any{"path": root.path, "error": err.Error()}),
			})
		} else if free < minRootFreeBytes {
			issues = append(issues, Issue{
				Code: "platform.temp_space", Severity: SeverityWarning, Subject: root.subject,
				Args: mustArgs(map[string]any{"path": root.path, "freeBytes": free, "minimumBytes": minRootFreeBytes}),
			})
		}
	}
	return issues, nil
}

type downloadClientCheck struct{ deps Deps }

func (downloadClientCheck) ID() string              { return "download_client" }
func (downloadClientCheck) Scope() Scope            { return ScopeCluster }
func (downloadClientCheck) Triggers() []string      { return []string{"job", "resource.changed"} }
func (downloadClientCheck) Interval() time.Duration { return 2 * time.Minute }

func (c downloadClientCheck) Run(ctx context.Context) ([]Issue, error) {
	if c.deps.Downloader == nil {
		return nil, nil
	}
	root := c.deps.DownloadDir
	if root == "" {
		root = "."
	}
	if err := c.deps.Downloader.Verify(ctx, root); err != nil {
		return []Issue{{
			Code: "platform.download_client_unreachable", Severity: SeverityError, Subject: "nzbfast",
			Args: mustArgs(map[string]any{"error": err.Error()}),
		}}, nil
	}
	return nil, nil
}

type riverJobsCheck struct{ deps Deps }

func (riverJobsCheck) ID() string              { return "river_jobs" }
func (riverJobsCheck) Scope() Scope            { return ScopeCluster }
func (riverJobsCheck) Triggers() []string      { return []string{"job"} }
func (riverJobsCheck) Interval() time.Duration { return time.Minute }

func (c riverJobsCheck) Run(ctx context.Context) ([]Issue, error) {
	if c.deps.QueueStats == nil {
		return nil, nil
	}
	stats, err := c.deps.QueueStats(ctx)
	if err != nil {
		return nil, err
	}
	var issues []Issue
	backlog := stats.Available + stats.Scheduled + stats.Retryable
	if backlog >= riverBacklogWarn {
		issues = append(issues, Issue{
			Code: "platform.river_backlog", Severity: SeverityWarning, Subject: "river",
			Args: mustArgs(map[string]any{"available": stats.Available, "scheduled": stats.Scheduled, "retryable": stats.Retryable}),
		})
	}
	if stats.Failed > 0 {
		issues = append(issues, Issue{
			Code: "platform.river_failed", Severity: SeverityError, Subject: "river",
			Args: mustArgs(map[string]any{"failed": stats.Failed}),
		})
	}
	if stats.Running > 0 && stats.OldestRun > riverStuckAfter {
		issues = append(issues, Issue{
			Code: "platform.job_abandoned", Severity: SeverityWarning, Subject: "river",
			Args: mustArgs(map[string]any{"running": stats.Running, "oldestSeconds": int(stats.OldestRun.Seconds())}),
		})
	}
	return issues, nil
}

type backupAgeCheck struct{ deps Deps }

func (backupAgeCheck) ID() string              { return "backup_age" }
func (backupAgeCheck) Scope() Scope            { return ScopeCluster }
func (backupAgeCheck) Triggers() []string      { return nil }
func (backupAgeCheck) Interval() time.Duration { return 6 * time.Hour }

func (c backupAgeCheck) Run(ctx context.Context) ([]Issue, error) {
	if !c.deps.BackupExists {
		return nil, nil
	}
	dir := c.deps.BackupsDir
	if dir == "" {
		dir = backup.BackupsDir(c.deps.StateDir)
	}
	info, err := os.Stat(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return []Issue{{
				Code: "platform.backup_stale", Severity: SeverityWarning, Subject: "backup",
				Args: mustArgs(map[string]any{"directory": dir, "error": "missing"}),
			}}, nil
		}
		return nil, err
	}
	if !info.IsDir() {
		return []Issue{{
			Code: "platform.backup_stale", Severity: SeverityWarning, Subject: "backup",
			Args: mustArgs(map[string]any{"directory": dir, "error": "not a directory"}),
		}}, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var newest time.Time
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasSuffix(name, ".tar.zst") && !strings.HasSuffix(name, ".db") {
			continue
		}
		meta, err := entry.Info()
		if err != nil {
			continue
		}
		if meta.ModTime().After(newest) {
			newest = meta.ModTime()
		}
	}
	if newest.IsZero() {
		return []Issue{{
			Code: "platform.backup_stale", Severity: SeverityWarning, Subject: "backup",
			Args: mustArgs(map[string]any{"directory": dir, "error": "empty"}),
		}}, nil
	}
	age := time.Since(newest)
	if age > maxBackupAge {
		return []Issue{{
			Code: "platform.backup_stale", Severity: SeverityWarning, Subject: "backup",
			Args: mustArgs(map[string]any{"directory": dir, "ageSeconds": int(age.Seconds()), "maxAgeSeconds": int(maxBackupAge.Seconds())}),
		}}, nil
	}
	return nil, nil
}

// BuiltIn returns the first-live health checks from package I.
func BuiltIn(deps Deps) []Check {
	return []Check{
		stateDirCheck{deps: deps},
		libraryRootsCheck{deps: deps},
		downloadClientCheck{deps: deps},
		riverJobsCheck{deps: deps},
		backupAgeCheck{deps: deps},
	}
}

func mustArgs(value map[string]any) json.RawMessage {
	raw, _ := json.Marshal(value)
	return raw
}

func dirFreeBytes(path string) (uint64, error) {
	var stat unix.Statfs_t
	if err := unix.Statfs(path, &stat); err != nil {
		return 0, err
	}
	return stat.Bavail * uint64(stat.Bsize), nil
}

func accessMode(path string, readOnly bool) error {
	mode := uint32(unix.R_OK)
	if !readOnly {
		mode |= uint32(unix.W_OK)
	}
	return unix.Access(path, mode)
}
