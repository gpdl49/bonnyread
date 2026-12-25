package health

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

const (
	CodeColocation       = "platform.colocation"
	CodeClockSkew        = "platform.clock_skew"
	CodeListenerDown     = "platform.listener_down"
	CodeNoExternalBackup = "platform.no_external_backup"
	CodeBackupFailed     = "platform.backup_failed"
	CodeSQLiteIntegrity  = "platform.sqlite_integrity"

	// BackupSettingsChanged is the durable event that re-runs the
	// external-backup check.
	BackupSettingsChanged = "backup_settings.changed"

	defaultClockSkew = 2 * time.Second
	// ListenerGrace is how long after start the listener may still be
	// subscribing before listener_down is raised.
	ListenerGrace = 30 * time.Second
)

var errRelativePath = errors.New("path is not absolute")

// SameFilesystem reports whether both absolute paths exist on one filesystem.
// It is false when that cannot be determined, including on Windows.
func SameFilesystem(left, right string) bool {
	same, err := sameDevice(left, right)
	return err == nil && same
}

// ColocationCheck warns about writable roots that the download or extraction
// staging directory cannot hardlink into (ARC-058). Paths it cannot compare
// are skipped; RootsCheck reports missing and inaccessible directories.
type ColocationCheck struct {
	// List returns the root folders.
	List func(context.Context) ([]Root, error)
	// Download and Staging are the directories to compare; empty skips one.
	Download string
	Staging  string
	// Same replaces the device comparison in tests.
	Same func(left, right string) (bool, error)
}

func (ColocationCheck) ID() string   { return "colocation" }
func (ColocationCheck) Scope() Scope { return ScopeNode }
func (ColocationCheck) Triggers() []string {
	return []string{"resource.changed", "root_folder"}
}
func (ColocationCheck) Interval() time.Duration { return 5 * time.Minute }

func (c ColocationCheck) Run(ctx context.Context) ([]Issue, error) {
	roots, err := c.List(ctx)
	if err != nil {
		return nil, err
	}
	same := c.Same
	if same == nil {
		same = sameDevice
	}
	var issues []Issue
	for _, root := range roots {
		if !root.Writable || root.Path == "" {
			continue
		}
		for _, source := range []struct{ kind, path string }{{"download", c.Download}, {"staging", c.Staging}} {
			if source.path == "" {
				continue
			}
			if ok, err := same(source.path, root.Path); err != nil || ok {
				continue
			}
			issues = append(issues, Issue{Code: CodeColocation, Severity: SeverityWarning,
				Subject: root.Name + ":" + source.kind,
				Args:    map[string]any{"root": root.Name, "rootPath": root.Path, "path": source.path, "kind": source.kind}})
		}
	}
	return issues, nil
}

// ClockSkewCheck compares this node's clock with the PostgreSQL server's.
type ClockSkewCheck struct {
	DB *sql.DB
	// Threshold defaults to 2 seconds.
	Threshold time.Duration
	Now       func() time.Time
	// DatabaseNow replaces the database query in tests.
	DatabaseNow func(context.Context) (time.Time, error)
}

func (ClockSkewCheck) ID() string              { return "clock_skew" }
func (ClockSkewCheck) Scope() Scope            { return ScopeNode }
func (ClockSkewCheck) Triggers() []string      { return nil }
func (ClockSkewCheck) Interval() time.Duration { return 5 * time.Minute }

func (c ClockSkewCheck) Run(ctx context.Context) ([]Issue, error) {
	now, databaseNow, threshold := c.Now, c.DatabaseNow, c.Threshold
	if now == nil {
		now = time.Now
	}
	if databaseNow == nil {
		// Acquire first so that waiting for a pooled connection does not
		// widen the measured round trip.
		conn, err := c.DB.Conn(ctx)
		if err != nil {
			return nil, err
		}
		defer conn.Close()
		databaseNow = func(ctx context.Context) (value time.Time, err error) {
			err = conn.QueryRowContext(ctx, "SELECT clock_timestamp()").Scan(&value)
			return value, err
		}
	}
	if threshold == 0 {
		threshold = defaultClockSkew
	}
	before := now()
	remote, err := databaseNow(ctx)
	if err != nil {
		return nil, err
	}
	// Assume the server read its clock halfway through the round trip.
	skew := before.Add(now().Sub(before) / 2).Sub(remote)
	if skew.Abs() <= threshold {
		return nil, nil
	}
	return []Issue{{Code: CodeClockSkew, Severity: SeverityWarning, Subject: "clock",
		Args: map[string]any{"skewMilliseconds": skew.Milliseconds()}}}, nil
}

// ListenerCheck reports a PostgreSQL LISTEN connection that is not subscribed.
// Nothing is reported for ListenerGrace after Since, so a starting node does
// not raise and then resolve the issue.
type ListenerCheck struct {
	Subscribed func() bool
	Since      time.Time
	Now        func() time.Time
}

func (ListenerCheck) ID() string              { return "listener" }
func (ListenerCheck) Scope() Scope            { return ScopeNode }
func (ListenerCheck) Triggers() []string      { return nil }
func (ListenerCheck) Interval() time.Duration { return time.Minute }

func (c ListenerCheck) Run(context.Context) ([]Issue, error) {
	now := time.Now
	if c.Now != nil {
		now = c.Now
	}
	if c.Subscribed() || now().Sub(c.Since) < ListenerGrace {
		return nil, nil
	}
	return []Issue{{Code: CodeListenerDown, Severity: SeverityError, Subject: "listener"}}, nil
}

// ExternalBackupCheck warns until an administrator confirms that PostgreSQL
// is backed up by external tooling (DEP-084).
type ExternalBackupCheck struct {
	Acknowledged func(context.Context) (bool, error)
}

func (ExternalBackupCheck) ID() string              { return "external_backup" }
func (ExternalBackupCheck) Scope() Scope            { return ScopeCluster }
func (ExternalBackupCheck) Triggers() []string      { return []string{BackupSettingsChanged} }
func (ExternalBackupCheck) Interval() time.Duration { return time.Hour }

func (c ExternalBackupCheck) Run(ctx context.Context) ([]Issue, error) {
	acknowledged, err := c.Acknowledged(ctx)
	if err != nil || acknowledged {
		return nil, err
	}
	return []Issue{{Code: CodeNoExternalBackup, Severity: SeverityWarning, Subject: "backup"}}, nil
}

// IntegrityCheck reports the quick_check that startup ran after an unclean
// shutdown. The result holds for the life of the process.
type IntegrityCheck struct {
	Failed   bool
	Database string
}

func (IntegrityCheck) ID() string              { return "sqlite_integrity" }
func (IntegrityCheck) Scope() Scope            { return ScopeNode }
func (IntegrityCheck) Triggers() []string      { return nil }
func (IntegrityCheck) Interval() time.Duration { return time.Hour }

func (c IntegrityCheck) Run(context.Context) ([]Issue, error) {
	if !c.Failed {
		return nil, nil
	}
	return []Issue{{Code: CodeSQLiteIntegrity, Severity: SeverityError, Subject: "sqlite",
		Args: map[string]any{"database": c.Database}}}, nil
}
