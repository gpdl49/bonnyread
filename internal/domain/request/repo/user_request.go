package repo

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/model"

	request "github.com/gpdl49/bonnyread/internal/domain/request/model"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
)

var ErrRequestStateConflict = errors.New("request missing or no longer in expected state")

// ErrRequestUnitsUndefined means that DOM-070 units are not implemented for a
// target. Only movies, series and seasons can be accounted.
var ErrRequestUnitsUndefined = errors.New("quota units are undefined for this request target")

// UserRequestInput is one authorized request creation.
type UserRequestInput struct {
	Requester string
	Scope     request.Scope
	// Quota is the resolved limit for the requester and the scope's media kind.
	Quota request.Quota
	// BypassQuota skips and is excluded from quota accounting. The caller must
	// have authorized request:approve in scope, and must audit the bypass
	// (IAM-083). It does not bypass the overlap rule.
	BypassQuota bool
	// Preset and SearchOnFulfil are the requester's explicit fulfilment choices.
	// Nil is stored as NULL, which fulfilment of a series or season refuses.
	Preset         *intent.Preset
	SearchOnFulfil *bool
	// Now comes from the server's clock, never from the client. It becomes the
	// creation time that the rolling window counts from.
	Now time.Time
}

// CreateUserRequest computes the quota units, applies the overlap and quota
// rules and inserts a pending Intent with its child scope. It returns a
// *request.OverlapError or *request.QuotaError if a rule refuses the request;
// both are returned before any write.
//
// Transact admits one writer at a time on both engines, and on PostgreSQL its
// lock precedes the first read, so the checks see every committed request and
// hold until this transaction ends. Look up an idempotent replay earlier in the
// same transaction: a repeated request would otherwise overlap its own first
// attempt. Propagate any error to Transact, so that a refusal stores neither a
// request nor an idempotency record.
func CreateUserRequest(ctx context.Context, tx *store.Tx, input UserRequestInput) (*ent.Intent, error) {
	req, err := request.New(input.Requester, input.Scope)
	if err != nil {
		return nil, err
	}
	if err := input.Quota.Validate(); err != nil {
		return nil, err
	}
	if input.Now.IsZero() {
		return nil, errors.New("request creation time is required")
	}
	// PostgreSQL stores microseconds.
	now := input.Now.UTC().Truncate(time.Microsecond)
	scope := req.Scope()
	slot, err := tx.Catalog.SlotDefinition.Get(ctx, scope.SlotID)
	if err != nil {
		return nil, err
	}
	if slot.MediaKind != scope.Kind {
		return nil, errors.New("request slot media kind mismatch")
	}
	create := tx.Catalog.Intent.Create().SetOrigin(intent.OriginUserRequest).SetCreatedAt(now).SetUpdatedAt(now).SetSlotDefinitionID(scope.SlotID).
		SetRequestedBy(req.RequestedBy()).SetIncludeSpecials(scope.IncludeSpecials).SetAvailabilityNotified(false).
		SetIgnoreQuota(input.BypassQuota).SetNillablePreset(input.Preset).SetNillableSearchOnFulfil(input.SearchOnFulfil).
		SetStatus(intent.Status(req.Status()))
	var units int64
	if scope.ItemID != 0 {
		row, err := tx.Catalog.Item.Get(ctx, scope.ItemID)
		if err != nil {
			return nil, err
		}
		if requestItemMedia[row.Kind] != scope.Kind {
			return nil, errors.New("request item media kind mismatch")
		}
		if row.Kind != item.KindMovie {
			return nil, fmt.Errorf("%w: item kind %q", ErrRequestUnitsUndefined, row.Kind)
		}
		units = 1
		active, err := tx.Catalog.Intent.Query().Where(activeRequest, intent.RequestedByEQ(req.RequestedBy()),
			intent.SlotDefinitionIDEQ(scope.SlotID), intent.ItemIDEQ(row.ID)).Order(intent.ByID()).IDs(ctx)
		if err != nil {
			return nil, err
		}
		if len(active) != 0 {
			return nil, &request.OverlapError{RequestIDs: active}
		}
		create.SetItemID(row.ID).SetTargetKey(model.ItemTargetKey(row.ID))
	} else {
		target, err := requestEntity(ctx, tx, scope)
		if err != nil {
			return nil, err
		}
		if units, err = admitTVScope(ctx, tx, req, target); err != nil {
			return nil, err
		}
		create.SetEntityID(target.ID).SetTargetKey(model.EntityTargetKey(target.ID))
	}
	if !input.BypassQuota {
		usage, err := UserRequestQuota(ctx, tx, req.RequestedBy(), scope.Kind, input.Quota, now)
		if err != nil {
			return nil, err
		}
		if err := usage.Admit(units); err != nil {
			return nil, err
		}
	}
	row, err := create.SetQuotaUnits(int(units)).Save(ctx)
	if err != nil {
		return nil, err
	}
	for _, id := range scope.ChildEntityIDs {
		if err := tx.Catalog.IntentScope.Create().SetIntentID(row.ID).SetEntityID(id).Exec(ctx); err != nil {
			return nil, err
		}
	}
	return row, nil
}

// requestEntity loads an entity target and checks its kind and child scope.
func requestEntity(ctx context.Context, tx *store.Tx, scope request.Scope) (*ent.Entity, error) {
	target, err := tx.Catalog.Entity.Get(ctx, scope.EntityID)
	if err != nil {
		return nil, err
	}
	if err := checkRequestEntity(target, scope.Kind); err != nil {
		return nil, err
	}
	for _, id := range scope.ChildEntityIDs {
		child, err := tx.Catalog.Entity.Get(ctx, id)
		if err != nil {
			return nil, err
		}
		if child.ParentID == nil || *child.ParentID != target.ID {
			return nil, fmt.Errorf("entity %d is outside request target", id)
		}
		if err := checkRequestEntity(child, scope.Kind); err != nil {
			return nil, err
		}
	}
	return target, nil
}

// activeRequest selects the requests that count for quota and overlap.
var activeRequest = intent.And(IsRequest, intent.StatusIn(intent.StatusPending, intent.StatusApproved))

// IsRequest selects Intents with origin user_request: the requests of the
// request API (IAM glossary "Request").
var IsRequest = intent.OriginEQ(intent.OriginUserRequest)

// admitTVScope returns the units of a TV request, or a *request.OverlapError if
// the requester already has an active request for one of its seasons and slot.
func admitTVScope(ctx context.Context, tx *store.Tx, req request.Intent, target *ent.Entity) (int64, error) {
	scope := req.Scope()
	seriesID := target.ID
	switch target.Kind {
	case entity.KindSeries:
	case entity.KindSeason:
		seriesID = *target.ParentID
	default:
		return 0, fmt.Errorf("%w: entity kind %q", ErrRequestUnitsUndefined, target.Kind)
	}
	rows, err := tx.Catalog.Entity.Query().Where(entity.KindEQ(entity.KindSeason), entity.ParentIDEQ(seriesID)).All(ctx)
	if err != nil {
		return 0, err
	}
	seasons := make([]request.Season, len(rows))
	for i, row := range rows {
		seasons[i] = request.Season{ID: row.ID, Number: *row.Number, Tombstoned: row.CatalogState == entity.CatalogStateTombstoned}
	}
	resolve := func(entityID int64, children []int64, includeSpecials bool) (request.SeasonSet, error) {
		if entityID != seriesID {
			children = []int64{entityID} // The target is one season.
		}
		return request.NewSeasonSet(seasons, children, includeSpecials)
	}
	wanted, err := resolve(target.ID, scope.ChildEntityIDs, scope.IncludeSpecials)
	if err != nil {
		return 0, err
	}
	units, err := wanted.Units()
	if err != nil {
		return 0, err
	}
	active, err := tx.Catalog.Intent.Query().Where(activeRequest,
		intent.RequestedByEQ(req.RequestedBy()), intent.SlotDefinitionIDEQ(scope.SlotID),
		intent.HasTargetEntityWith(entity.Or(entity.IDEQ(seriesID), entity.ParentIDEQ(seriesID))),
	).WithScope().Order(intent.ByID()).All(ctx)
	if err != nil {
		return 0, err
	}
	var overlapping []int64
	for _, row := range active {
		children := make([]int64, len(row.Edges.Scope))
		for i, child := range row.Edges.Scope {
			children[i] = child.EntityID
		}
		existing, err := resolve(*row.EntityID, children, row.IncludeSpecials)
		if err != nil {
			return 0, fmt.Errorf("request %d: %w", row.ID, err)
		}
		if wanted.Overlaps(existing) {
			overlapping = append(overlapping, row.ID)
		}
	}
	if len(overlapping) != 0 {
		return 0, &request.OverlapError{RequestIDs: overlapping}
	}
	return units, nil
}

// UserRequestQuota measures a user's quota for one media kind (IAM-082) over
// the pending and approved requests created after now minus the window. It
// excludes bypassed requests.
func UserRequestQuota(ctx context.Context, tx *store.Tx, requester string, kind slotdefinition.MediaKind, quota request.Quota, now time.Time) (request.QuotaUsage, error) {
	if err := quota.Validate(); err != nil {
		return request.QuotaUsage{}, err
	}
	rows, err := tx.Catalog.Intent.Query().Where(activeRequest,
		intent.RequestedByEQ(requester), intent.IgnoreQuotaEQ(false),
		intent.CreatedAtGT(now.UTC().Truncate(time.Microsecond).Add(-quota.Window())),
		intent.HasSlotDefinitionWith(slotdefinition.MediaKindEQ(kind)),
	).All(ctx)
	if err != nil {
		return request.QuotaUsage{}, err
	}
	charges := make([]request.Charge, len(rows))
	for i, row := range rows {
		charges[i] = request.Charge{CreatedAt: row.CreatedAt.UTC(), Units: int64(row.QuotaUnits)}
	}
	return quota.Measure(charges), nil
}

// BypassUserRequestQuota excludes a pending request from quota accounting. The
// caller authorizes and audits it as for UserRequestInput.BypassQuota.
func BypassUserRequestQuota(ctx context.Context, tx *store.Tx, id int64) error {
	n, err := tx.Catalog.Intent.Update().Where(intent.IDEQ(id), IsRequest, intent.StatusEQ(intent.StatusPending)).
		SetIgnoreQuota(true).Save(ctx)
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrRequestStateConflict
	}
	return nil
}

// The catalog kind matrix is DOM-012. Some grouping kinds occur in multiple
// media kinds. The current catalog cannot resolve their membership from kind alone.
var requestEntityMedia = map[entity.Kind]slotdefinition.MediaKind{
	entity.KindSeries: slotdefinition.MediaKindTv, entity.KindSeason: slotdefinition.MediaKindTv,
	entity.KindArtist: slotdefinition.MediaKindMusic, entity.KindLabel: slotdefinition.MediaKindMusic,
	entity.KindAuthor: slotdefinition.MediaKindBook, entity.KindBookSeries: slotdefinition.MediaKindBook,
	entity.KindComicVolume: slotdefinition.MediaKindComic, entity.KindPerson: slotdefinition.MediaKindMovie,
}

// RequestEntityMedia returns the media kind of an entity kind, or false if the
// kind occurs in several media kinds.
func RequestEntityMedia(kind entity.Kind) (slotdefinition.MediaKind, bool) {
	media, ok := requestEntityMedia[kind]
	return media, ok
}

// RequestItemMedia returns the media kind of an item kind.
func RequestItemMedia(kind item.Kind) (slotdefinition.MediaKind, bool) {
	media, ok := requestItemMedia[kind]
	return media, ok
}

func checkRequestEntity(row *ent.Entity, kind slotdefinition.MediaKind) error {
	media, ok := requestEntityMedia[row.Kind]
	if !ok {
		return fmt.Errorf("cannot resolve request media kind for entity kind %q", row.Kind)
	}
	if media != kind {
		return errors.New("request entity media kind mismatch")
	}
	return nil
}

var requestItemMedia = map[item.Kind]slotdefinition.MediaKind{
	item.KindEpisode: slotdefinition.MediaKindTv, item.KindMovie: slotdefinition.MediaKindMovie,
	item.KindAlbum: slotdefinition.MediaKindMusic, item.KindBook: slotdefinition.MediaKindBook,
	item.KindIssue: slotdefinition.MediaKindComic,
}

// TransitionUserRequest updates exactly the expected state. The CAS predicate
// is sufficient because no legal transition can return to an earlier state.
// To decline with a reason, use DeclineUserRequest.
func TransitionUserRequest(ctx context.Context, tx *store.Tx, id int64, expected, next request.Status, actor string) error {
	return transitionUserRequest(ctx, tx, id, expected, next, actor, nil)
}

// DeclineUserRequest declines a pending request and records the optional reason
// in the same compare-and-set update. It trims the reason and stores a blank one
// as absent. An invalid reason returns request.ErrInvalidDeclineReason before any
// write, and a request that is no longer pending returns ErrRequestStateConflict.
func DeclineUserRequest(ctx context.Context, tx *store.Tx, id int64, actor string, reason *string) error {
	reason, err := request.NormalizeDeclineReason(reason)
	if err != nil {
		return err
	}
	return transitionUserRequest(ctx, tx, id, request.Pending, request.Declined, actor, reason)
}

func transitionUserRequest(ctx context.Context, tx *store.Tx, id int64, expected, next request.Status, actor string, declineReason *string) error {
	if err := request.ValidateTransition(expected, next, actor); err != nil {
		return err
	}
	update := tx.Catalog.Intent.Update().Where(intent.IDEQ(id), IsRequest, intent.StatusEQ(intent.Status(expected))).
		SetStatus(intent.Status(next)).SetNillableDeclineReason(declineReason)
	now := time.Now().UTC()
	if next == request.Withdrawn {
		update.SetWithdrawnBy(actor).SetWithdrawnAt(now)
	} else {
		update.SetDecidedBy(actor).SetDecidedAt(now)
	}
	n, err := update.Save(ctx)
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrRequestStateConflict
	}
	return nil
}
