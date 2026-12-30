package downloads

import (
	"context"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"

	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/healthissue"
)

const (
	CodeUnresolved     = "downloads.unresolved"
	CodeCleanupBlocked = "downloads.cleanup_blocked"

	defaultUnresolvedAfter = time.Hour
	downloadHealthSubject  = "downloads"
)

// HealthCheck reports on durable workflow state. It does not call a client
// or enqueue workflow actions. Samples carry IDs, never releases or paths.
type HealthCheck struct {
	Store              *store.Store
	UnresolvedAfter    time.Duration
	Now                func() time.Time
	ClientDegraded     func() (usenet, torrent bool)
	NZBFastOrigin      string
	LegacyIndexerRoute func(context.Context) string
}

func (HealthCheck) ID() string              { return "download_workflow" }
func (HealthCheck) Scope() health.Scope     { return health.ScopeCluster }
func (HealthCheck) Triggers() []string      { return nil }
func (HealthCheck) Interval() time.Duration { return time.Minute }

func (c HealthCheck) Run(ctx context.Context) ([]health.Issue, error) {
	now := time.Now().UTC()
	if c.Now != nil {
		now = c.Now().UTC()
	}
	after := c.UnresolvedAfter
	if after <= 0 {
		after = defaultUnresolvedAfter
	}
	active, err := c.Store.Catalog.HealthIssue.Query().Where(healthissue.ResolvedAtIsNil(),
		healthissue.CodeIn(CodeUnresolved, CodeCleanupBlocked, health.CodeClientUnreachable,
			"network_degraded", "torrent_client_disconnected")).All(ctx)
	if err != nil {
		return nil, err
	}
	outage := downloadOutage{routes: make(map[string]bool)}
	if c.ClientDegraded != nil {
		outage.usenet, outage.torrent = c.ClientDegraded()
	}
	open := make(map[string]bool)
	for _, issue := range active {
		switch issue.Code {
		case health.CodeClientUnreachable:
			outage.usenet = outage.usenet || issue.Subject == "nzbfast"
		case "torrent_client_disconnected":
			outage.torrent = true
		case "network_degraded":
			outage.routes[issue.Subject] = true
		default:
			open[issue.Code] = true
		}
	}
	rows, err := c.Store.Catalog.Download.Query().
		Where(download.Or(
			download.PhaseIn(download.PhaseSubmitting, download.PhaseSubmissionUnknown, download.PhaseDownloading,
				download.PhaseDuplicateHeld, download.PhaseExtracting, download.PhaseProcessing,
				download.PhaseImportBlocked, download.PhaseImporting),
			download.And(
				download.RetentionIn(download.RetentionNone, download.RetentionActive, download.RetentionSeeding, download.RetentionStopped),
				download.Or(download.RemovalNotNil(), download.RetentionDetailEQ(DetailClientTargetChanged)),
			),
		)).
		Select(download.FieldID, download.FieldPhase, download.FieldDetail, download.FieldPhaseEnteredAt,
			download.FieldProcessingDeadline, download.FieldRetention, download.FieldRetentionDetail,
			download.FieldRemoval, download.FieldCleanupPendingSince, download.FieldAddIntent,
			download.FieldTorrentTarget, download.FieldClientID, download.FieldIndexerID, download.FieldReleaseID).
		WithEvents(func(q *ent.DownloadEventQuery) {
			q.Where(downloadevent.TypeEQ("client_action_blocked"),
				downloadevent.ReasonEQ(DetailClientTargetChanged), downloadevent.DetailIn("submission", "cleanup")).
				Select(downloadevent.FieldDownloadID, downloadevent.FieldAt, downloadevent.FieldDetail)
		}).Order(download.ByID()).All(ctx)
	if err != nil {
		return nil, err
	}
	if err := c.readOutageRoutes(ctx, &outage, rows); err != nil {
		return nil, err
	}

	var unresolved, cleanup downloadIssue
	var unknownPhase, unknownCleanup []string
	for _, row := range rows {
		usenet := row.TorrentTarget == ""
		if !downloadrow.DownloadTerminal(row.Phase) {
			if row.PhaseEnteredAt == nil {
				unknownPhase = append(unknownPhase, row.ID)
				continue
			}
			if detail := unresolvedDownload(row, now, after); detail != "" &&
				(open[CodeUnresolved] || !outage.blocksWorkflow(row, usenet)) {
				unresolved.add(row.ID, detail)
			}
			continue
		}
		if row.Retention == download.RetentionRemoved || row.Retention == download.RetentionVanished {
			continue
		}
		if row.Removal != nil {
			if row.CleanupPendingSince == nil {
				unknownCleanup = append(unknownCleanup, row.ID)
				continue
			}
			if now.Sub(*row.CleanupPendingSince) <= after {
				continue
			}
		} else {
			// G4 may block reconciling a terminal torrent whose add was
			// in flight. Only a cleanup refusal belongs here.
			blocked := lastTargetRefusal(row, "cleanup")
			if row.RetentionDetail != DetailClientTargetChanged || usenet || !row.AddIntent ||
				row.ClientID != "" || blocked.IsZero() || now.Sub(blocked) <= after {
				continue
			}
		}
		targetChanged := row.RetentionDetail == DetailClientTargetChanged
		if open[CodeCleanupBlocked] || targetChanged || !outage.blocksCleanup(row, usenet) {
			reason := "removal_pending"
			if targetChanged {
				reason = DetailClientTargetChanged
			}
			cleanup.add(row.ID, reason)
		}
	}
	if err := c.initializeClocks(ctx, now, unknownPhase, unknownCleanup); err != nil {
		return nil, err
	}
	var issues []health.Issue
	for _, entry := range []struct {
		code  string
		issue downloadIssue
	}{{CodeUnresolved, unresolved}, {CodeCleanupBlocked, cleanup}} {
		if entry.issue.count > 0 {
			issues = append(issues, health.Issue{Code: entry.code, Subject: downloadHealthSubject, Severity: health.SeverityWarning,
				Args: map[string]any{"count": entry.issue.count, "examples": entry.issue.examples, "reasons": entry.issue.reasons}})
		}
	}
	return issues, nil
}

func lastTargetRefusal(row *ent.Download, action string) time.Time {
	var latest time.Time
	for _, event := range row.Edges.Events {
		if event.Detail != nil && *event.Detail == action && event.At.After(latest) {
			latest = event.At
		}
	}
	return latest
}

func unresolvedDownload(row *ent.Download, now time.Time, after time.Duration) string {
	entered := *row.PhaseEnteredAt
	age := now.Sub(entered)
	switch row.Phase {
	case download.PhaseSubmitting:
		if age > 30*time.Minute {
			return string(row.Phase)
		}
	case download.PhaseExtracting:
		if age > 12*time.Hour {
			return string(row.Phase)
		}
	case download.PhaseImporting:
		if age > 24*time.Hour {
			return string(row.Phase)
		}
	case download.PhaseProcessing:
		if row.ProcessingDeadline != nil && now.Sub(*row.ProcessingDeadline) > time.Hour {
			return string(row.Phase)
		}
	}
	if row.TorrentTarget != "" {
		return ""
	}
	if row.Detail == DetailClientTargetChanged {
		blocked := lastTargetRefusal(row, "submission")
		if blocked.IsZero() {
			blocked = entered
		}
		if now.Sub(blocked) > after {
			return DetailClientTargetChanged
		}
		return ""
	}
	if age <= after {
		return ""
	}
	switch row.Phase {
	case download.PhaseSubmissionUnknown, download.PhaseDuplicateHeld:
		return string(row.Phase)
	case download.PhaseImportBlocked:
		return string(row.Phase)
	default:
		return ""
	}
}

type downloadIssue struct {
	count    int
	examples []string
	reasons  map[string]int
}

func (group *downloadIssue) add(id, reason string) {
	group.count++
	if len(group.examples) < 3 {
		group.examples = append(group.examples, id)
	}
	if group.reasons == nil {
		group.reasons = make(map[string]int)
	}
	group.reasons[reason]++
}

// A binary from before these clocks may still create a row. Give a null clock
// a conservative starting time, conditional on it still being absent. Avoid
// touching updated_at or the optimistic concurrency version.
func (c HealthCheck) initializeClocks(ctx context.Context, now time.Time, phase, cleanup []string) error {
	for _, batch := range []struct {
		field     string
		condition *entsql.Predicate
		ids       []string
	}{
		{download.FieldPhaseEnteredAt, entsql.ExprP("phase NOT IN ('imported', 'failed', 'abandoned')"), phase},
		{download.FieldCleanupPendingSince, entsql.ExprP("removal IS NOT NULL AND retention NOT IN ('removed', 'vanished')"), cleanup},
	} {
		for start := 0; start < len(batch.ids); start += 200 {
			end := min(start+200, len(batch.ids))
			ids := make([]any, 0, end-start)
			for _, id := range batch.ids[start:end] {
				ids = append(ids, id)
			}
			builder := entsql.Dialect(c.dialect()).Update(download.Table).
				Set(batch.field, now).
				Where(entsql.And(entsql.IsNull(batch.field), batch.condition, entsql.In(download.FieldID, ids...)))
			query, args := builder.Query()
			if _, err := c.Store.State.DB.ExecContext(ctx, query, args...); err != nil {
				return err
			}
		}
	}
	return nil
}

func (c HealthCheck) dialect() string {
	if c.Store.IsPostgres() {
		return dialect.Postgres
	}
	return dialect.SQLite
}
