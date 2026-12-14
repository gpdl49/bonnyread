package health

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/gpdl49/bonnyread/internal/store"
	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/event"
	"github.com/gpdl49/bonnyread/internal/store/ent/healthissue"
)

// CheckFailedCode is raised when a check cannot run at all.
const CheckFailedCode = "platform.check_failed"

// Service owns the registered checks, runs them and lists their results.
type Service struct {
	store    *store.Store
	nodeID   string
	checks   map[string]Check
	ids      []string
	triggers map[string][]string
	scrub    func(string) string
	now      func() time.Time
	cursor   int64
}

// Options configure a Service. NodeID identifies this node for node-scoped
// checks. Scrub, when set, rewrites every string in issue args before they
// are stored (redaction of secret values, PLT-125).
type Options struct {
	NodeID string
	Scrub  func(string) string
	Now    func() time.Time
}

func NewService(db *store.Store, checks []Check, options Options) (*Service, error) {
	if options.NodeID == "" {
		return nil, errors.New("health: node ID is required")
	}
	service := &Service{
		store: db, nodeID: options.NodeID, checks: make(map[string]Check, len(checks)),
		triggers: make(map[string][]string), scrub: options.Scrub, now: options.Now,
	}
	if service.now == nil {
		service.now = time.Now
	}
	for _, check := range checks {
		id := check.ID()
		if id == "" || service.checks[id] != nil {
			return nil, fmt.Errorf("health: duplicate or empty check ID %q", id)
		}
		if check.Interval() <= 0 {
			return nil, fmt.Errorf("health: check %q needs a positive interval", id)
		}
		service.checks[id] = check
		service.ids = append(service.ids, id)
		for _, kind := range check.Triggers() {
			service.triggers[kind] = append(service.triggers[kind], id)
		}
	}
	return service, nil
}

// CheckIDs returns the registered check IDs in registration order.
func (service *Service) CheckIDs() []string { return slices.Clone(service.ids) }

// RunCheck runs one check and records its result. A check that fails to run
// is recorded as a platform.check_failed issue rather than retried, so the
// failure is visible and the next scheduled run replaces it.
func (service *Service) RunCheck(ctx context.Context, id string) error {
	check := service.checks[id]
	if check == nil {
		return fmt.Errorf("health: unknown check %q", id)
	}
	issues, err := check.Run(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		detail := err.Error()
		if service.scrub != nil {
			detail = service.scrub(detail)
		}
		slog.WarnContext(ctx, "Health check failed to run", "check", id, "error", detail)
		issues = []Issue{{Code: CheckFailedCode, Severity: SeverityWarning, Subject: id, Args: map[string]any{"check": id}}}
	}
	for i := range issues {
		issues[i].Args = service.scrubArgs(issues[i].Args)
	}
	nodeID := ""
	if check.Scope() == ScopeNode {
		nodeID = service.nodeID
	}
	now := service.now().UTC()
	return service.store.Transact(ctx, func(tx *store.Tx) error {
		_, err := Apply(ctx, tx, id, nodeID, issues, now)
		return err
	})
}

func (service *Service) scrubArgs(args map[string]any) map[string]any {
	if service.scrub == nil || args == nil {
		return args
	}
	out := make(map[string]any, len(args))
	for key, value := range args {
		out[key] = service.scrubValue(value)
	}
	return out
}

func (service *Service) scrubValue(value any) any {
	switch typed := value.(type) {
	case string:
		return service.scrub(typed)
	case map[string]any:
		return service.scrubArgs(typed)
	case []any:
		out := make([]any, len(typed))
		for i, item := range typed {
			out[i] = service.scrubValue(item)
		}
		return out
	case []string:
		out := make([]string, len(typed))
		for i, item := range typed {
			out[i] = service.scrub(item)
		}
		return out
	}
	return value
}

// ListActive returns unresolved issues, most severe first, then oldest first.
func (service *Service) ListActive(ctx context.Context) ([]*ent.HealthIssue, error) {
	rows, err := service.store.Catalog.HealthIssue.Query().
		Where(healthissue.ResolvedAtIsNil()).
		Order(ent.Asc(healthissue.FieldFirstSeen), ent.Asc(healthissue.FieldID)).
		All(ctx)
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(rows, func(a, b *ent.HealthIssue) int {
		return Severity(b.Severity).rank() - Severity(a.Severity).rank()
	})
	return rows, nil
}

// WatchEvents enqueues triggered checks for durable events published after
// the call (PLT-093). It tails the event log, so it sees events from every
// publisher without hooks in their transactions. It returns when ctx ends.
func (service *Service) WatchEvents(ctx context.Context, interval time.Duration) error {
	if len(service.triggers) == 0 {
		return nil
	}
	if err := service.startCursor(ctx); err != nil {
		return err
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if err := service.PollEvents(ctx); err != nil && ctx.Err() == nil {
				slog.WarnContext(ctx, "Health trigger poll failed", "error", err)
			}
		}
	}
}

func (service *Service) startCursor(ctx context.Context) error {
	last, err := service.store.Catalog.Event.Query().Order(ent.Desc(event.FieldID)).First(ctx)
	if ent.IsNotFound(err) {
		service.cursor = 0
		return nil
	}
	if err != nil {
		return err
	}
	service.cursor = int64(last.ID)
	return nil
}

// PollEvents reads events after the cursor once and enqueues the checks
// they trigger. Callers serialise calls; WatchEvents is the only caller
// outside tests.
func (service *Service) PollEvents(ctx context.Context) error {
	for {
		events, err := service.store.Catalog.Event.Query().
			Where(event.IDGT(int(service.cursor))).
			Order(ent.Asc(event.FieldID)).Limit(200).All(ctx)
		if err != nil {
			return err
		}
		due := map[string]bool{}
		for _, value := range events {
			for _, id := range service.triggers[value.Type] {
				due[id] = true
			}
		}
		for _, id := range service.ids {
			if due[id] {
				if err := EnqueueTriggered(ctx, service.store, id, service.now()); err != nil {
					return err
				}
			}
		}
		if len(events) > 0 {
			service.cursor = int64(events[len(events)-1].ID)
		}
		if len(events) < 200 {
			return nil
		}
	}
}
