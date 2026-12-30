package request

import (
	"context"
	"errors"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	"github.com/gpdl49/bonnyread/internal/domain/request/model"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intent"
)

type ExternalTarget struct {
	Provider      string
	ID            string
	MediaKind     string
	SeasonNumbers []int
}

// ConfirmTarget applies the result of slow external lookup in the admission
// transaction and fills the local scope before policy and quota checks.
type ConfirmTarget func(context.Context, *store.Tx, *model.Scope) error

type FulfilmentScope struct {
	Intent *ent.Intent
	Root   string
}

type KindActions struct {
	LookupExternal func(context.Context, access.Principal, ExternalTarget) (ConfirmTarget, error)
	CheckSupport   func(context.Context, *store.Tx, string, model.Scope, CreateUserRequest) error
	ApplyPending   func(context.Context, *store.Tx, FulfilmentScope) (string, error)
	CheckRetry     func(context.Context, *store.Tx, FulfilmentScope) (RequestFulfilmentReason, error)
}

type UserChange func(context.Context, string, func(*store.Tx, *identity.AuditSink, *ent.User) error) error

type Service struct {
	store           *store.Store
	auditTransact   identity.AuditTransaction
	userChange      UserChange
	clock           func() time.Time
	kinds           KindActions
	readProgress    func(context.Context, *store.Tx, []*ent.Intent) ([]*RequestFulfilment, error)
	queueFulfilment func(context.Context, *store.Tx, int64, RequestFulfilmentReason, string) (bool, error)
}

func NewService(db *store.Store, audit identity.AuditTransaction, userChange UserChange, clock func() time.Time, kinds KindActions,
	progress func(context.Context, *store.Tx, []*ent.Intent) ([]*RequestFulfilment, error),
	queue func(context.Context, *store.Tx, int64, RequestFulfilmentReason, string) (bool, error),
) *Service {
	return &Service{store: db, auditTransact: audit, userChange: userChange, clock: clock, kinds: kinds, readProgress: progress, queueFulfilment: queue}
}

func problem(status int, code, detail string) error { return NewProblem(status, code, detail) }

func NewProblem(status int, code, detail string) *access.Denial {
	return &access.Denial{Status: status, Code: code, Detail: detail}
}

type Refusal struct {
	*access.Denial
	Quota   *model.QuotaError
	Overlap []string
}

func (e *Refusal) Unwrap() error { return e.Denial }

func withAuthorizedRequestWrite(p access.Principal, write RequestWrite, work func(bool) error) error {
	auto, err := AuthorizeRequestWrite(p, write)
	if err != nil {
		return err
	}
	return work(auto)
}

// deferRequestFulfilment records the authorized root before queueing in the same transaction.
func (app *Service) deferRequestFulfilment(ctx context.Context, tx *store.Tx, id int64, root string, reason RequestFulfilmentReason) error {
	n, err := tx.Catalog.Intent.Update().Where(intent.IDEQ(id), intent.StatusEQ(intent.StatusApproved),
		intent.FulfilledAtIsNil(), intent.FulfilmentRootIDIsNil()).SetFulfilmentRootID(root).Save(ctx)
	if err != nil {
		return err
	}
	if n != 1 {
		return errors.New("could not defer request fulfilment")
	}
	_, err = app.queueFulfilment(ctx, tx, id, reason, "")
	return err
}
