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

type KindActions struct {
	LookupExternal  func(context.Context, model.ExternalTarget, model.CheckExternalReference) (model.ConfirmTarget, error)
	CheckSupport    func(context.Context, *store.Tx, string, model.Scope, model.AdmissionChoices) error
	ResolveApproval func(context.Context, *store.Tx, *ent.Intent) (model.FulfilmentScope, error)
	ApplyPending    func(context.Context, *store.Tx, model.FulfilmentScope) error
	CheckRetry      func(context.Context, *store.Tx, model.FulfilmentScope) (model.RequestFulfilmentReason, error)
	ApplyApproved   func(context.Context, *store.Tx, model.FulfilmentScope) error
	InspectRoot     func(*ent.RootFolder) string
}

type UserChange func(context.Context, string, func(*store.Tx, *identity.AuditSink, *ent.User) error) error

type WireFormat struct {
	Tag          func(*ent.Intent, *model.RequestFulfilmentReason) string
	EncodeCursor func([]byte) string
	DecodeCursor func(string) ([]byte, error)
}

type Service struct {
	wire          WireFormat
	store         *store.Store
	auditTransact identity.AuditTransaction
	userChange    UserChange
	clock         func() time.Time
	kinds         KindActions
	discovery     DiscoverySources
}

func NewService(db *store.Store, audit identity.AuditTransaction, userChange UserChange, clock func() time.Time, kinds KindActions,
	discovery DiscoverySources, wire WireFormat,
) *Service {
	return &Service{store: db, auditTransact: audit, userChange: userChange, clock: clock, kinds: kinds, discovery: discovery, wire: wire}
}

func problem(status int, code, detail string) error { return model.Problem(status, code, detail) }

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
func (app *Service) deferRequestFulfilment(ctx context.Context, tx *store.Tx, id int64, root string, reason model.RequestFulfilmentReason, creator, permission string) error {
	n, err := tx.Catalog.Intent.Update().Where(intent.IDEQ(id), intent.StatusEQ(intent.StatusApproved),
		intent.FulfilledAtIsNil(), intent.FulfilmentRootIDIsNil()).SetFulfilmentRootID(root).Save(ctx)
	if err != nil {
		return err
	}
	if n != 1 {
		return errors.New("could not defer request fulfilment")
	}
	_, err = app.queueFulfilment(ctx, tx, id, reason, creator, permission, "")
	return err
}
