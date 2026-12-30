package scanning

import (
	"context"
	"slices"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	scanrow "github.com/gpdl49/bonnyread/internal/platform/store/ent/libraryscan"
)

// HealthCheck raises library.root_empty while a root's last scan saw
// none of its catalogued files (IMP-079). Unreachable roots are reported by
// the roots check.
type HealthCheck struct{ Store *store.Store }

func (HealthCheck) ID() string              { return "library_scan" }
func (HealthCheck) Scope() health.Scope     { return health.ScopeCluster }
func (HealthCheck) Triggers() []string      { return []string{ScanCompletedEvent} }
func (HealthCheck) Interval() time.Duration { return 15 * time.Minute }
func (check HealthCheck) Run(ctx context.Context) ([]health.Issue, error) {
	rows, err := check.Store.Catalog.LibraryScan.Query().Where(scanrow.StatusEQ(scanrow.StatusRootEmpty)).All(ctx)
	if err != nil {
		return nil, err
	}
	issues := make([]health.Issue, 0, len(rows))
	for _, row := range rows {
		root, err := check.Store.Catalog.RootFolder.Get(ctx, row.ID)
		if ent.IsNotFound(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		issues = append(issues, health.Issue{Code: "library.root_empty", Severity: health.SeverityWarning,
			Subject: "root_folder:" + root.ID, Args: map[string]any{"rootId": root.ID, "path": root.Path}})
	}
	slices.SortFunc(issues, func(a, b health.Issue) int {
		if a.Subject < b.Subject {
			return -1
		}
		return 1
	})
	return issues, nil
}
