package node

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

// ToolWait is how long capability-routed jobs may wait for a node with
// their tools before platform.tool_missing is raised (ARC-056).
const ToolWait = 5 * time.Minute

// MixedVersionsCheck raises platform.mixed_versions while live nodes run
// more than one binary version (ARC-053, PLT-094).
type MixedVersionsCheck struct{ DB *sql.DB }

func (MixedVersionsCheck) ID() string              { return "mixed_versions" }
func (MixedVersionsCheck) Scope() health.Scope     { return health.ScopeCluster }
func (MixedVersionsCheck) Triggers() []string      { return nil }
func (MixedVersionsCheck) Interval() time.Duration { return time.Minute }
func (check MixedVersionsCheck) Run(ctx context.Context) ([]health.Issue, error) {
	nodes, err := Live(ctx, check.DB)
	if err != nil {
		return nil, err
	}
	byVersion := map[string][]string{}
	for _, info := range nodes {
		byVersion[info.Version] = append(byVersion[info.Version], info.ID)
	}
	if len(byVersion) < 2 {
		return nil, nil
	}
	versions := make([]string, 0, len(byVersion))
	for version := range byVersion {
		versions = append(versions, version)
	}
	slices.Sort(versions)
	nodesByVersion := map[string]any{}
	for _, version := range versions {
		nodesByVersion[version] = byVersion[version]
	}
	return []health.Issue{{
		Code: "platform.mixed_versions", Severity: health.SeverityWarning, Subject: "cluster",
		Args: map[string]any{"versions": versions, "nodes": nodesByVersion},
	}}, nil
}

// WaitingQueue is the age of the oldest available job in one queue.
type WaitingQueue struct {
	Queue string
	Age   time.Duration
}

// WaitingCapabilityJobs reads, on database time, the oldest pending River
// job in each capability queue whose run time has passed. River keeps such
// a job scheduled until a running client's maintenance makes it available.
func WaitingCapabilityJobs(ctx context.Context, db *sql.DB) ([]WaitingQueue, error) {
	// The SQLite queue range uses River's (state, queue, priority, scheduled_at)
	// index. ASCII 96 is the byte after the underscore.
	query := `SELECT queue, (julianday('now') - julianday(min(scheduled_at))) * 86400.0 FROM river_job
		WHERE state IN ('available', 'scheduled', 'retryable') AND julianday(scheduled_at) <= julianday('now')
			AND queue >= 'tool_' AND queue < ('tool' || char(96)) GROUP BY queue`
	if store.IsPostgresDB(db) {
		query = `SELECT queue, extract(epoch FROM now() - min(scheduled_at))::float8 FROM river_job
			WHERE state IN ('available', 'scheduled', 'retryable') AND scheduled_at <= now()
				AND queue LIKE 'tool!_%' ESCAPE '!' GROUP BY queue`
	}
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var waiting []WaitingQueue
	for rows.Next() {
		var queue WaitingQueue
		var seconds float64
		if err := rows.Scan(&queue.Queue, &seconds); err != nil {
			return nil, err
		}
		queue.Age = time.Duration(seconds * float64(time.Second))
		waiting = append(waiting, queue)
	}
	return waiting, rows.Err()
}

// ToolMissingCheck raises platform.tool_missing when jobs in a capability
// queue have waited longer than ToolWait and no live worker advertises the
// queue's tools (ARC-056, PLT-094).
type ToolMissingCheck struct {
	DB *sql.DB
	// Waiting replaces WaitingCapabilityJobs in tests.
	Waiting func(context.Context) ([]WaitingQueue, error)
	// Extra reports work outside River that waits for tools, named by a
	// capability queue (imports waiting for ffprobe, IMP-015).
	Extra func(context.Context) ([]WaitingQueue, error)
}

func (ToolMissingCheck) ID() string              { return "tool_missing" }
func (ToolMissingCheck) Scope() health.Scope     { return health.ScopeCluster }
func (ToolMissingCheck) Triggers() []string      { return nil }
func (ToolMissingCheck) Interval() time.Duration { return time.Minute }
func (check ToolMissingCheck) Run(ctx context.Context) ([]health.Issue, error) {
	read := check.Waiting
	if read == nil {
		read = func(ctx context.Context) ([]WaitingQueue, error) { return WaitingCapabilityJobs(ctx, check.DB) }
	}
	waiting, err := read(ctx)
	if err != nil {
		return nil, err
	}
	if check.Extra != nil {
		extra, err := check.Extra(ctx)
		if err != nil {
			return nil, err
		}
		waiting = append(waiting, extra...)
	}
	if len(waiting) == 0 {
		return nil, nil
	}
	nodes, err := Live(ctx, check.DB)
	if err != nil {
		return nil, err
	}
	missing := map[string][]string{}
	for _, queue := range waiting {
		tools, ok := QueueTools(queue.Queue)
		if !ok || queue.Age <= ToolWait {
			continue
		}
		served := false
		var gaps []string
		for _, info := range nodes {
			if !info.HasRole(RoleWorker) {
				continue
			}
			lacking := Missing(info.Tools, tools)
			if len(lacking) == 0 {
				served = true
				break
			}
			if gaps == nil || len(lacking) < len(gaps) {
				gaps = lacking
			}
		}
		if served {
			continue
		}
		if gaps == nil {
			gaps = tools
		}
		for _, tool := range gaps {
			if !slices.Contains(missing[tool], queue.Queue) {
				missing[tool] = append(missing[tool], queue.Queue)
			}
		}
	}
	var issues []health.Issue
	for tool, queues := range missing {
		slices.Sort(queues)
		issues = append(issues, health.Issue{
			Code: "platform.tool_missing", Severity: health.SeverityError, Subject: tool,
			Args: map[string]any{"tool": tool, "queues": strings.Join(queues, ",")},
		})
	}
	slices.SortFunc(issues, func(a, b health.Issue) int { return strings.Compare(a.Subject, b.Subject) })
	return issues, nil
}
