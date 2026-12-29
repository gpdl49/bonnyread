package notify

import (
	"context"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/notificationtarget"
)

// scriptCheckID runs PLT-094's platform.script_missing: an enabled script
// target whose file is absent or not executable.
const scriptCheckID = "notification.scripts"

type ScriptCheck struct{ Service *Service }

func (ScriptCheck) ID() string              { return scriptCheckID }
func (ScriptCheck) Scope() health.Scope     { return health.ScopeNode }
func (ScriptCheck) Triggers() []string      { return []string{"notification.changed"} }
func (ScriptCheck) Interval() time.Duration { return time.Minute }

func (check ScriptCheck) Run(ctx context.Context) ([]health.Issue, error) {
	targets, err := check.Service.db.Catalog.NotificationTarget.Query().
		Where(notificationtarget.ImplEQ(notificationtarget.ImplScript), notificationtarget.Enabled(true)).All(ctx)
	if err != nil {
		return nil, err
	}
	var issues []health.Issue
	for _, target := range targets {
		switch {
		case !check.Service.AllowScripts:
			issues = append(issues, health.Issue{Code: "platform.notification_scripts_disabled", Severity: health.SeverityWarning, Subject: target.ID})
		case !executable(target.ScriptPath):
			issues = append(issues, health.Issue{Code: "platform.script_missing", Severity: health.SeverityWarning, Subject: target.ID})
		}
	}
	return issues, nil
}
