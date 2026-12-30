package roots

import (
	"context"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
)

// HealthCheck verifies the markers of registered library roots. The reserved
// TV root has its own check and keeps its existing issue identity.
type HealthCheck struct {
	Catalog *ent.Client
}

func (HealthCheck) ID() string              { return "library_root_markers" }
func (HealthCheck) Scope() health.Scope     { return health.ScopeNode }
func (HealthCheck) Triggers() []string      { return []string{"root_folder"} }
func (HealthCheck) Interval() time.Duration { return 5 * time.Minute }

func (c HealthCheck) Run(ctx context.Context) ([]health.Issue, error) {
	roots, err := c.Catalog.RootFolder.Query().Where(rootfolder.IDNEQ(TVMonitoringRootID)).All(ctx)
	if err != nil {
		return nil, err
	}
	var issues []health.Issue
	for _, root := range roots {
		if reason, _ := InspectRoot(root, nil); reason != "" {
			issues = append(issues, health.Issue{
				Code: health.CodeRootUnavailable, Severity: health.SeverityError, Subject: "root_folder:" + root.ID,
				Args: map[string]any{"rootId": root.ID, "mediaKind": string(root.MediaKind), "reason": reason},
			})
		}
	}
	return issues, nil
}
