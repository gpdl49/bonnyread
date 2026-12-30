package identity

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	"github.com/gpdl49/bonnyread/internal/platform/registry"
	"github.com/gpdl49/bonnyread/internal/platform/schedule"

	"github.com/google/uuid"
	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
)

const (
	defaultAuditRetentionDays = 180
	minAuditRetentionDays     = 7
)

// AuditRetention resolves the configured retention window (IAM-092).
func AuditRetention(days int) (int, error) {
	if days == 0 {
		days = defaultAuditRetentionDays
	}
	if days < minAuditRetentionDays {
		return days, fmt.Errorf("audit retention must be at least %d days", minAuditRetentionDays)
	}
	return days, nil
}

// AuditRecord is one audit event before it is stored. The actor defaults to
// the request principal; ActorUser overrides it (for example the user that
// just signed in).
type AuditRecord struct {
	Action, OperationID  string
	TargetType, TargetID string
	TargetName           string
	Diff                 map[string]any
	Outcome              auditevent.Outcome
	ActorUser            *ent.User
	ActorCredential      string
	ActorCredentialKind  auditevent.ActorCredentialKind
	System               string
}

// AuditSink writes audit rows with the transaction's client and emits the
// matching `log_type=audit` JSON log lines only after the commit (IAM-092).
type AuditSink struct {
	ctx     context.Context
	meta    AuditMeta
	tx      *store.Tx
	written []*ent.AuditEvent
	// committed runs after a successful commit, for effects outside the
	// database such as closing this process's event streams.
	committed []func()
}

// AfterCommit runs fn once the transaction has committed.
func (a *AuditSink) AfterCommit(fn func()) { a.committed = append(a.committed, fn) }

func (a *AuditSink) Record(r AuditRecord) error {
	id, err := uuid.NewV7()
	if err != nil {
		return err
	}
	meta := a.meta
	create := a.tx.Catalog.AuditEvent.Create().SetID(id.String()).SetAt(time.Now().UTC()).SetAction(r.Action).
		SetOutcome(r.Outcome).SetRequestID(meta.RequestID)
	switch {
	case r.System != "":
		create.SetActorSystem(r.System)
	case r.ActorUser != nil:
		create.SetActorUserID(r.ActorUser.ID)
		if r.ActorCredential != "" {
			create.SetActorCredentialID(r.ActorCredential).SetActorCredentialKind(r.ActorCredentialKind)
		}
	case meta.Principal.Authenticated():
		create.SetActorUserID(meta.Principal.UserID).SetActorCredentialID(meta.Principal.CredentialID).
			SetActorCredentialKind(auditevent.ActorCredentialKind(meta.Principal.CredentialKind))
	}
	operation := r.OperationID
	if operation == "" {
		operation = meta.Operation
	}
	for _, field := range []struct {
		value string
		set   func(string) *ent.AuditEventCreate
	}{
		{operation, create.SetOperationID}, {r.TargetType, create.SetTargetType}, {r.TargetID, create.SetTargetID},
		{r.TargetName, create.SetTargetName}, {meta.IP, create.SetIP}, {meta.UserAgent, create.SetUserAgent},
	} {
		if field.value != "" {
			field.set(field.value)
		}
	}
	if r.Diff != nil {
		create.SetDiff(r.Diff)
	}
	row, err := create.Save(a.ctx)
	if err != nil {
		return fmt.Errorf("record audit event: %w", err)
	}
	a.written = append(a.written, row)
	return nil
}

func (a *AuditSink) flush() {
	for _, row := range a.written {
		slog.InfoContext(a.ctx, "Audit event", "log_type", "audit", "audit_id", row.ID, "action", row.Action,
			"outcome", row.Outcome, "actor_user_id", row.ActorUserID, "actor_credential_kind", row.ActorCredentialKind,
			"actor_system", row.ActorSystem, "target_type", row.TargetType, "target_id", row.TargetID,
			"operation_id", row.OperationID, "ip", row.IP, "request_id", row.RequestID)
	}
}

// AuditMeta carries the actor and request facts used when writing an audit row.
type AuditMeta struct {
	RequestID, Operation, IP, UserAgent string
	Principal                           access.Principal
}

// AuditTransaction runs work and its audit writes in the same transaction.
type AuditTransaction func(context.Context, func(*store.Tx, *AuditSink) error) error

// NewAuditTransaction binds the audit sink to each transaction attempt.
func NewAuditTransaction(db *store.Store, metadata func(context.Context) AuditMeta) AuditTransaction {
	return func(ctx context.Context, work func(*store.Tx, *AuditSink) error) error {
		var log *AuditSink
		err := db.Transact(ctx, func(tx *store.Tx) error {
			log = NewAuditSink(ctx, tx, metadata(ctx))
			return work(tx, log)
		})
		if err == nil && log != nil {
			log.Committed()
		}
		return err
	}
}

// NewAuditSink binds writes to a transaction managed by the caller.
// On success the caller must invoke Committed after its transaction returns.
func NewAuditSink(ctx context.Context, tx *store.Tx, meta AuditMeta) *AuditSink {
	return &AuditSink{ctx: ctx, tx: tx, meta: meta}
}

func (a *AuditSink) Context() context.Context { return a.ctx }

func (a *AuditSink) Tx() *store.Tx { return a.tx }

// Committed emits the persisted rows and then runs the registered callbacks.
func (a *AuditSink) Committed() {
	a.flush()
	for _, fn := range a.committed {
		fn()
	}
}

func (transact AuditTransaction) Denied(ctx context.Context, operation, permission string) error {
	return transact(ctx, func(_ *store.Tx, log *AuditSink) error {
		return log.Record(AuditRecord{Action: permission, OperationID: operation, Outcome: auditevent.OutcomeDenied})
	})
}

// pruneAudit deletes audit events older than the retention period (IAM-092).
func PruneAudit(ctx context.Context, transact AuditTransaction, retentionDays int, now time.Time) (int, error) {
	cutoff := now.UTC().AddDate(0, 0, -retentionDays)
	var deleted int
	err := transact(ctx, func(tx *store.Tx, log *AuditSink) error {
		var err error
		deleted, err = tx.Catalog.AuditEvent.Delete().Where(auditevent.AtLT(cutoff)).Exec(ctx)
		if err != nil || deleted == 0 {
			return err
		}
		return log.Record(AuditRecord{
			Action: "audit.pruned", System: "job:audit_prune", Outcome: auditevent.OutcomeOk,
			Diff: map[string]any{"deleted": deleted, "before": cutoff.Format(time.RFC3339), "retentionDays": retentionDays},
		})
	})
	return deleted, err
}

type auditPruneArgs struct{}

func (auditPruneArgs) Kind() string { return "audit_prune" }

// AuditModule registers the audit retention job.
type AuditModule struct {
	river.WorkerDefaults[auditPruneArgs]
	transact      AuditTransaction
	retentionDays int
}

func (w *AuditModule) Work(ctx context.Context, _ *river.Job[auditPruneArgs]) error {
	deleted, err := PruneAudit(ctx, w.transact, w.retentionDays, time.Now())
	if err == nil && deleted > 0 {
		slog.InfoContext(ctx, "Pruned audit events", "deleted", deleted, "retention_days", w.retentionDays)
	}
	return err
}

// NewAuditModule registers audit retention with the platform registrar.
func NewAuditModule(transact AuditTransaction, retentionDays int) *AuditModule {
	return &AuditModule{transact: transact, retentionDays: retentionDays}
}

func (*AuditModule) Name() string { return "identity" }

func (m *AuditModule) Register(r *registry.Registrar) error {
	kind := AuditScheduleKind()
	return registry.Job(r, m, registry.JobOptions{Schedule: &kind})
}

func AuditScheduleKind() schedule.Kind {
	return schedule.Kind{Name: auditPruneArgs{}.Kind(), Priority: schedule.PriorityBackground}
}

func AuditSchedule() schedule.Def {
	return schedule.Def{Key: "system:audit.prune", Kind: auditPruneArgs{}.Kind(),
		SpecKind: schedule.Cron, Spec: "30 3 * * *", TZ: "UTC", Overlap: schedule.Skip}
}
