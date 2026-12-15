package app

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"
	openapi_types "github.com/oapi-codegen/runtime/types"
	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/httpapi"
	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
	"github.com/gpdl49/bonnyread/internal/store"
	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/store/ent/predicate"
	"github.com/gpdl49/bonnyread/internal/store/ent/user"
)

const (
	defaultAuditRetentionDays = 180 // IAM-092
	minAuditRetentionDays     = 7
)

// auditRecord is one audit event before it is stored. The actor defaults to
// the request principal; actorUser overrides it (for example the user that
// just signed in).
type auditRecord struct {
	action, operationID  string
	targetType, targetID string
	targetName           string
	diff                 map[string]any
	outcome              auditevent.Outcome
	actorUser            *ent.User
	actorCredential      string
	actorCredentialKind  auditevent.ActorCredentialKind
	system               string
}

// auditLog writes audit rows with the transaction's client and emits the
// matching `log_type=audit` JSON log lines only after the commit (IAM-092).
type auditLog struct {
	ctx     context.Context
	client  *ent.Client
	tx      *store.Tx
	written []*ent.AuditEvent
	// committed runs after a successful commit, for effects outside the
	// database such as closing this process's event streams.
	committed []func()
}

// afterCommit runs fn once the transaction has committed.
func (a *auditLog) afterCommit(fn func()) { a.committed = append(a.committed, fn) }

func (a *auditLog) record(r auditRecord) error {
	id, err := uuid.NewV7()
	if err != nil {
		return err
	}
	meta := httpapi.RequestMetaFrom(a.ctx)
	create := a.client.AuditEvent.Create().SetID(id.String()).SetAt(time.Now().UTC()).SetAction(r.action).
		SetOutcome(r.outcome).SetRequestID(meta.RequestID)
	switch {
	case r.system != "":
		create.SetActorSystem(r.system)
	case r.actorUser != nil:
		create.SetActorUserID(r.actorUser.ID)
		if r.actorCredential != "" {
			create.SetActorCredentialID(r.actorCredential).SetActorCredentialKind(r.actorCredentialKind)
		}
	case meta.Principal.Authenticated():
		create.SetActorUserID(meta.Principal.UserID).SetActorCredentialID(meta.Principal.CredentialID).
			SetActorCredentialKind(auditevent.ActorCredentialKind(meta.Principal.CredentialKind))
	}
	operation := r.operationID
	if operation == "" {
		operation = meta.Operation
	}
	for _, field := range []struct {
		value string
		set   func(string) *ent.AuditEventCreate
	}{
		{operation, create.SetOperationID}, {r.targetType, create.SetTargetType}, {r.targetID, create.SetTargetID},
		{r.targetName, create.SetTargetName}, {meta.IP, create.SetIP}, {meta.UserAgent, create.SetUserAgent},
	} {
		if field.value != "" {
			field.set(field.value)
		}
	}
	if r.diff != nil {
		create.SetDiff(r.diff)
	}
	row, err := create.Save(a.ctx)
	if err != nil {
		return fmt.Errorf("record audit event: %w", err)
	}
	a.written = append(a.written, row)
	return nil
}

func (a *auditLog) flush() {
	for _, row := range a.written {
		slog.InfoContext(a.ctx, "Audit event", "log_type", "audit", "audit_id", row.ID, "action", row.Action,
			"outcome", row.Outcome, "actor_user_id", row.ActorUserID, "actor_credential_kind", row.ActorCredentialKind,
			"actor_system", row.ActorSystem, "target_type", row.TargetType, "target_id", row.TargetID,
			"operation_id", row.OperationID, "ip", row.IP, "request_id", row.RequestID)
	}
}

// transact runs work in one database transaction with an audit log bound to
// it, so the change and its audit rows commit or roll back together.
func (app *App) transact(ctx context.Context, work func(*store.Tx, *auditLog) error) error {
	var log *auditLog
	err := app.store.Transact(ctx, func(tx *store.Tx) error {
		log = &auditLog{ctx: ctx, client: tx.Catalog, tx: tx}
		return work(tx, log)
	})
	if err == nil && log != nil {
		log.flush()
		for _, fn := range log.committed {
			fn()
		}
	}
	return err
}

// AuditDenied records a request the authoriser refused (IAM-091).
func (app *App) AuditDenied(ctx context.Context, operation, permission string) error {
	return app.transact(ctx, func(_ *store.Tx, log *auditLog) error {
		return log.record(auditRecord{action: permission, operationID: operation, outcome: auditevent.OutcomeDenied})
	})
}

type auditCursor struct {
	At     time.Time `json:"at"`
	ID     string    `json:"id"`
	Filter string    `json:"f"`
}

// ListAuditEvents pages audit events newest first (IAM-092). The cursor is
// bound to the filters (API-025).
func (app *App) ListAuditEvents(ctx context.Context, params gen.ListAuditEventsParams) (gen.AuditEvents, error) {
	limit := 50
	if params.Limit != nil {
		limit = *params.Limit
	}
	var filters []predicate.AuditEvent
	if params.Actor != nil {
		filters = append(filters, auditevent.ActorUserIDEQ(params.Actor.String()))
	}
	if params.Action != nil {
		filters = append(filters, auditevent.ActionEQ(*params.Action))
	}
	if params.Target != nil {
		filters = append(filters, auditevent.TargetIDEQ(*params.Target))
	}
	if params.Outcome != nil {
		filters = append(filters, auditevent.OutcomeEQ(auditevent.Outcome(*params.Outcome)))
	}
	if params.After != nil {
		filters = append(filters, auditevent.AtGT(params.After.UTC()))
	}
	if params.Before != nil {
		filters = append(filters, auditevent.AtLT(params.Before.UTC()))
	}
	fingerprint, err := json.Marshal([]any{params.Actor, params.Action, params.Outcome, params.After, params.Before, params.Target})
	if err != nil {
		return gen.AuditEvents{}, err
	}
	sum := sha256.Sum256(fingerprint)
	filter := hex.EncodeToString(sum[:8])
	query := app.store.Catalog.AuditEvent.Query().Where(filters...)
	if params.Cursor != nil {
		var cursor auditCursor
		raw, err := base64.RawURLEncoding.DecodeString(*params.Cursor)
		if err != nil || json.Unmarshal(raw, &cursor) != nil || cursor.ID == "" {
			return gen.AuditEvents{}, problem(400, "cursor_mismatch", "Cursor is not valid for this list.")
		}
		if cursor.Filter != filter {
			return gen.AuditEvents{}, problem(400, "cursor_mismatch", "Cursor does not match these filters.")
		}
		query.Where(auditevent.Or(auditevent.AtLT(cursor.At), auditevent.And(auditevent.AtEQ(cursor.At), auditevent.IDLT(cursor.ID))))
	}
	rows, err := query.Order(ent.Desc(auditevent.FieldAt), ent.Desc(auditevent.FieldID)).Limit(limit + 1).All(ctx)
	if err != nil {
		return gen.AuditEvents{}, err
	}
	page := gen.AuditEvents{Items: []gen.AuditEvent{}, NextCursor: nullable.NewNullNullable[string]()}
	if len(rows) > limit {
		rows = rows[:limit]
		last := rows[limit-1]
		raw, err := json.Marshal(auditCursor{At: last.At, ID: last.ID, Filter: filter})
		if err != nil {
			return gen.AuditEvents{}, err
		}
		page.NextCursor = nullable.NewNullableWithValue(base64.RawURLEncoding.EncodeToString(raw))
	}
	actors := map[string]string{}
	for _, row := range rows {
		if row.ActorUserID != "" {
			actors[row.ActorUserID] = ""
		}
	}
	if len(actors) > 0 {
		ids := make([]string, 0, len(actors))
		for id := range actors {
			ids = append(ids, id)
		}
		users, err := app.store.Catalog.User.Query().Where(user.IDIn(ids...)).All(ctx)
		if err != nil {
			return gen.AuditEvents{}, err
		}
		for _, u := range users {
			actors[u.ID] = u.Username
		}
	}
	for _, row := range rows {
		item, err := auditEventBody(row, actors[row.ActorUserID])
		if err != nil {
			return gen.AuditEvents{}, err
		}
		page.Items = append(page.Items, item)
	}
	return page, nil
}

func auditEventBody(row *ent.AuditEvent, username string) (gen.AuditEvent, error) {
	id, err := uuid.Parse(row.ID)
	if err != nil {
		return gen.AuditEvent{}, err
	}
	item := gen.AuditEvent{
		Id: openapi_types.UUID(id), At: row.At.UTC(), Action: row.Action, Outcome: gen.AuditOutcome(row.Outcome),
		RequestId: row.RequestID, OperationId: optionalString(row.OperationID), Ip: optionalString(row.IP),
		UserAgent: optionalString(row.UserAgent),
	}
	if row.ActorUserID != "" {
		if actor, err := uuid.Parse(row.ActorUserID); err == nil {
			value := openapi_types.UUID(actor)
			item.Actor.UserId = &value
		}
		item.Actor.Username = optionalString(username)
	}
	item.Actor.System = optionalString(row.ActorSystem)
	item.Actor.CredentialId = optionalString(row.ActorCredentialID)
	if row.ActorCredentialKind != "" {
		kind := gen.AuditEventActorCredentialKind(row.ActorCredentialKind)
		item.Actor.CredentialKind = &kind
	}
	if row.TargetType != "" {
		item.Target = &struct {
			Id   *string `json:"id,omitempty"`
			Name *string `json:"name,omitempty"`
			Type string  `json:"type"`
		}{Id: optionalString(row.TargetID), Name: optionalString(row.TargetName), Type: row.TargetType}
	}
	if row.Diff != nil {
		diff := row.Diff
		item.Diff = &diff
	}
	return item, nil
}

func optionalString(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

// pruneAudit deletes audit events older than the retention period (IAM-092).
func (app *App) pruneAudit(ctx context.Context, now time.Time) (int, error) {
	cutoff := now.UTC().AddDate(0, 0, -app.auditRetentionDays)
	var deleted int
	err := app.transact(ctx, func(tx *store.Tx, log *auditLog) error {
		var err error
		deleted, err = tx.Catalog.AuditEvent.Delete().Where(auditevent.AtLT(cutoff)).Exec(ctx)
		if err != nil || deleted == 0 {
			return err
		}
		return log.record(auditRecord{
			action: "audit.pruned", system: "job:audit_prune", outcome: auditevent.OutcomeOk,
			diff: map[string]any{"deleted": deleted, "before": cutoff.Format(time.RFC3339), "retentionDays": app.auditRetentionDays},
		})
	})
	return deleted, err
}

type auditPruneArgs struct{}

func (auditPruneArgs) Kind() string { return "audit_prune" }

type auditPruneWorker struct {
	river.WorkerDefaults[auditPruneArgs]
	app *App
}

func (w *auditPruneWorker) Work(ctx context.Context, _ *river.Job[auditPruneArgs]) error {
	deleted, err := w.app.pruneAudit(ctx, time.Now())
	if err == nil && deleted > 0 {
		slog.InfoContext(ctx, "Pruned audit events", "deleted", deleted, "retention_days", w.app.auditRetentionDays)
	}
	return err
}

// dailyAt is a periodic schedule that fires once a day at a fixed UTC time,
// so process restarts neither skip nor repeat the run.
type dailyAt struct{ hour, minute int }

func (d dailyAt) Next(current time.Time) time.Time {
	current = current.UTC()
	next := time.Date(current.Year(), current.Month(), current.Day(), d.hour, d.minute, 0, 0, time.UTC)
	if !next.After(current) {
		next = next.AddDate(0, 0, 1)
	}
	return next
}

func (app *App) addIdentityWorkers(workers *river.Workers) {
	river.AddWorker(workers, &auditPruneWorker{app: app})
	river.AddWorker(workers, &loginThrottlePruneWorker{app: app})
}

// scheduleIdentityJobs adds the daily audit prune and the hourly login
// throttle prune to the configured queue.
func (app *App) scheduleIdentityJobs() error {
	if app.store.Queue == nil {
		return errors.New("queue is not configured")
	}
	app.store.Queue.PeriodicJobs().Add(river.NewPeriodicJob(dailyAt{hour: 3, minute: 30},
		func() (river.JobArgs, *river.InsertOpts) { return auditPruneArgs{}, nil }, nil))
	app.store.Queue.PeriodicJobs().Add(river.NewPeriodicJob(river.PeriodicInterval(time.Hour),
		func() (river.JobArgs, *river.InsertOpts) { return loginThrottlePruneArgs{}, nil }, nil))
	return nil
}
