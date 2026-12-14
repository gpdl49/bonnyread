package health

import (
	"context"
	"log/slog"
	"time"

	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/store/ent/healthissue"
)

// Service wires checks, periodic schedules and event triggers.
type Service struct {
	checks   map[string]Check
	triggers map[string][]string
	Runner   *Runner
}

func NewService(runner *Runner, checks []Check) *Service {
	if runner.Checks == nil {
		runner.Checks = make(map[string]Check)
	}
	service := &Service{
		checks:   make(map[string]Check, len(checks)),
		triggers: make(map[string][]string),
		Runner:   runner,
	}
	for _, check := range checks {
		service.checks[check.ID()] = check
		runner.Checks[check.ID()] = check
		for _, eventType := range check.Triggers() {
			service.triggers[eventType] = append(service.triggers[eventType], check.ID())
		}
	}
	return service
}

func (service *Service) PeriodicJobs() []*river.PeriodicJob {
	jobs := make([]*river.PeriodicJob, 0, len(service.checks)+1)
	for _, check := range service.checks {
		id := check.ID()
		interval := check.Interval()
		jobs = append(jobs, river.NewPeriodicJob(
			river.PeriodicInterval(interval),
			func() (river.JobArgs, *river.InsertOpts) {
				return RunArgs{CheckID: id}, nil
			},
			&river.PeriodicJobOpts{RunOnStart: true},
		))
	}
	jobs = append(jobs, river.NewPeriodicJob(
		river.PeriodicInterval(24*time.Hour),
		func() (river.JobArgs, *river.InsertOpts) { return PruneArgs{}, nil },
		&river.PeriodicJobOpts{RunOnStart: false},
	))
	return jobs
}

func (service *Service) OnEvent(ctx context.Context, eventType string) {
	for _, checkID := range service.triggers[eventType] {
		if err := EnqueueTriggered(ctx, service.Runner.Store.Queue, checkID); err != nil {
			slog.ErrorContext(ctx, "enqueue health check", "check", checkID, "error", err)
		}
	}
}

// ListActive returns unresolved issues for the API.
func (service *Service) ListActive(ctx context.Context) ([]IssueView, error) {
	rows, err := service.Runner.Store.Catalog.HealthIssue.Query().
		Where(healthissue.ResolvedAtIsNil()).
		All(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]IssueView, 0, len(rows))
	for _, row := range rows {
		out = append(out, IssueView{
			ID:        row.ID,
			CheckID:   row.CheckID,
			Subject:   row.SubjectKey,
			NodeID:    row.NodeID,
			Severity:  string(row.Severity),
			Code:      row.Code,
			Args:      row.Args,
			DocsURL:   row.DocsURL,
			FirstSeen: row.FirstSeen,
			LastSeen:  row.LastSeen,
		})
	}
	return out, nil
}

type IssueView struct {
	ID        int
	CheckID   string
	Subject   string
	NodeID    *string
	Severity  string
	Code      string
	Args      []byte
	DocsURL   string
	FirstSeen time.Time
	LastSeen  time.Time
}