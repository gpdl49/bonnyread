package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/library"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// ErrIntentStateConflict means that an intent is missing or no longer in the
// state a transition expected.
var ErrIntentStateConflict = errors.New("intent missing or no longer in expected state")

// IntentInput is one add path's reason for a catalog node to be in the
// library for one slot (DOM-065, DOM-066).
type IntentInput struct {
	Origin library.Origin
	// Exactly one of EntityID and ItemID is positive.
	EntityID, ItemID int64
	SlotDefinitionID string
	// TitleID is the Title the intent is fulfilled into, when known.
	TitleID     int64
	RequestedBy string
	Preset      *intent.Preset
	// ScopeEntityIDs are requested child entities; empty is the whole target.
	ScopeEntityIDs  []int64
	IncludeSpecials bool
	SearchOnFulfil  bool
	Overrides       model.IntentOverrides
	// ImportListID and ListEntryRef identify a list entry (import_list and
	// watchlist origins only).
	ImportListID int64
	ListEntryRef string
	FollowID     int64
	// ManualApproval is the list's approval=manual (DOM-095); AutoApproved is
	// the watchlist owner's auto-approval for the slot (DOM-041).
	ManualApproval, AutoApproved bool
	// Fulfilled stamps fulfilled_at: the add path applied the preset and
	// monitoring in this transaction.
	Fulfilled bool
	Now       time.Time
}

// EnsureIntent records an Intent for an add path and returns it with
// created=true when it wrote a new row.
//
// manual, disk_import and follow intents are idempotent per (origin, target,
// slot): an active one is reused and gains the Title if it lacked one.
// import_list and watchlist intents are unique per (list, target, slot); a
// re-appearing entry re-activates its withdrawn row (DOM-069). user_request
// intents are written by CreateUserRequest.
func (tx *Tx) EnsureIntent(ctx context.Context, in IntentInput) (row *ent.Intent, created bool, err error) {
	if in.Origin == library.OriginUserRequest {
		return nil, false, errors.New("user_request intents are created by CreateUserRequest")
	}
	key, err := library.TargetKey(in.EntityID, in.ItemID)
	if err != nil {
		return nil, false, err
	}
	if in.SlotDefinitionID == "" {
		return nil, false, errors.New("intent slot is required")
	}
	list := in.Origin == library.OriginImportList || in.Origin == library.OriginWatchlist
	if list != (in.ImportListID > 0) || list != (in.ListEntryRef != "") {
		return nil, false, errors.New("list intents, and only they, need a list and an entry reference")
	}
	initial, err := library.InitialStatus(in.Origin, in.ManualApproval, in.AutoApproved)
	if err != nil {
		return nil, false, err
	}
	now := in.Now
	if now.IsZero() {
		now = time.Now()
	}
	now = now.UTC().Truncate(time.Microsecond)

	var existing *ent.Intent
	if list {
		existing, err = tx.Catalog.Intent.Query().Where(intent.ImportListIDEQ(in.ImportListID), intent.TargetKeyEQ(key),
			intent.SlotDefinitionIDEQ(in.SlotDefinitionID)).Only(ctx)
	} else {
		existing, err = tx.Catalog.Intent.Query().Where(intent.OriginEQ(intent.Origin(in.Origin)), intent.TargetKeyEQ(key),
			intent.SlotDefinitionIDEQ(in.SlotDefinitionID), intent.StatusIn(intent.StatusPending, intent.StatusApproved)).
			Order(ent.Asc(intent.FieldID)).First(ctx)
	}
	if err != nil && !ent.IsNotFound(err) {
		return nil, false, err
	}
	if existing != nil {
		update := existing.Update()
		changed := false
		if in.TitleID > 0 && existing.TitleID == nil {
			update.SetTitleID(in.TitleID)
			changed = true
		}
		if list {
			next := library.Reactivate(library.Status(existing.Status), initial)
			if next != library.Status(existing.Status) {
				update.SetStatus(intent.Status(next)).ClearWithdrawnAt().ClearFulfilledAt()
				if next == library.StatusApproved {
					update.SetDecidedAt(now).ClearDecidedBy()
				} else {
					update.ClearDecidedAt().ClearDecidedBy()
				}
				changed = true
			}
			if existing.ListEntryRef == nil || *existing.ListEntryRef != in.ListEntryRef {
				update.SetListEntryRef(in.ListEntryRef)
				changed = true
			}
		}
		if !changed {
			return existing, false, nil
		}
		row, err = update.SetUpdatedAt(now).Save(ctx)
		return row, false, err
	}

	if err := tx.checkIntentSlot(ctx, in); err != nil {
		return nil, false, err
	}
	create := tx.Catalog.Intent.Create().SetCreatedAt(now).SetUpdatedAt(now).SetOrigin(intent.Origin(in.Origin)).
		SetStatus(intent.Status(initial)).SetTargetKey(key).SetSlotDefinitionID(in.SlotDefinitionID).
		SetNillablePreset(in.Preset).SetIncludeSpecials(in.IncludeSpecials).SetSearchOnFulfil(in.SearchOnFulfil).
		SetOverrides(in.Overrides).SetIsAuto(in.Origin == library.OriginWatchlist)
	if in.EntityID > 0 {
		create.SetEntityID(in.EntityID)
	} else {
		create.SetItemID(in.ItemID)
	}
	if initial == library.StatusApproved {
		create.SetDecidedAt(now)
		if in.Fulfilled {
			create.SetFulfilledAt(now)
		}
	}
	if in.TitleID > 0 {
		create.SetTitleID(in.TitleID)
	}
	if in.RequestedBy != "" {
		create.SetRequestedBy(in.RequestedBy)
	}
	if list {
		create.SetImportListID(in.ImportListID).SetListEntryRef(in.ListEntryRef)
	}
	if in.FollowID > 0 {
		create.SetFollowID(in.FollowID)
	}
	if row, err = create.Save(ctx); err != nil {
		return nil, false, err
	}
	scope := slices.Clone(in.ScopeEntityIDs)
	slices.Sort(scope)
	for _, id := range slices.Compact(scope) {
		if id <= 0 || id == in.EntityID {
			return nil, false, errors.New("intent scope entities must be positive and distinct from the target")
		}
		if err := tx.Catalog.IntentScope.Create().SetIntentID(row.ID).SetEntityID(id).Exec(ctx); err != nil {
			return nil, false, err
		}
	}
	return row, true, nil
}

func (tx *Tx) checkIntentSlot(ctx context.Context, in IntentInput) error {
	slot, err := tx.Catalog.SlotDefinition.Get(ctx, in.SlotDefinitionID)
	if err != nil {
		return err
	}
	if in.TitleID > 0 {
		owner, err := tx.Catalog.Title.Get(ctx, in.TitleID)
		if err != nil {
			return err
		}
		if string(owner.MediaKind) != string(slot.MediaKind) {
			return fmt.Errorf("intent slot %s is not a %s slot", slot.ID, owner.MediaKind)
		}
	}
	return nil
}

// EnsureTitleIntent records an approved, fulfilled intent of origin for a
// Title that an add path has just created or placed in slotID (DOM-052,
// DOM-065). An empty slotID uses the kind's default request slot, for a Title
// that has no TitleSlot yet; with no slot of the kind at all it records
// nothing and returns nil.
func (tx *Tx) EnsureTitleIntent(ctx context.Context, owner *ent.Title, origin library.Origin, slotID, requestedBy string) (*ent.Intent, error) {
	if slotID == "" {
		slot, err := tx.Catalog.SlotDefinition.Query().Where(slotdefinition.MediaKindEQ(slotdefinition.MediaKind(owner.MediaKind))).
			Order(ent.Desc(slotdefinition.FieldDefaultForRequests), ent.Asc(slotdefinition.FieldPosition), ent.Asc(slotdefinition.FieldID)).First(ctx)
		if ent.IsNotFound(err) {
			// No slot of the kind exists yet (DOM-039 creates them at first
			// use). The Title shows in the no-active-intent filter until an
			// add path places it in a slot.
			return nil, nil
		}
		if err != nil {
			return nil, fmt.Errorf("default %s slot for the title's intent: %w", owner.MediaKind, err)
		}
		slotID = slot.ID
	}
	in := IntentInput{Origin: origin, SlotDefinitionID: slotID, TitleID: owner.ID, RequestedBy: requestedBy,
		IncludeSpecials: owner.IncludeSpecials, Fulfilled: true}
	if owner.EntityID != nil {
		in.EntityID = *owner.EntityID
	} else if owner.ItemID != nil {
		in.ItemID = *owner.ItemID
	}
	row, _, err := tx.EnsureIntent(ctx, in)
	return row, err
}

// TransitionIntent applies a DOM-067 status change. actor is recorded as the
// decider of an approval or decline; reason is only stored with a decline.
func (tx *Tx) TransitionIntent(ctx context.Context, id int64, from, to library.Status, actor, reason string, now time.Time) error {
	if err := library.ValidateTransition(from, to); err != nil {
		return err
	}
	if reason != "" && to != library.StatusDeclined {
		return errors.New("only a decline carries a reason")
	}
	now = now.UTC().Truncate(time.Microsecond)
	update := tx.Catalog.Intent.Update().Where(intent.IDEQ(id), intent.StatusEQ(intent.Status(from))).
		SetStatus(intent.Status(to)).SetUpdatedAt(now)
	switch to {
	case library.StatusWithdrawn:
		update.SetWithdrawnAt(now)
	default:
		update.SetDecidedAt(now)
		if actor != "" {
			update.SetDecidedBy(actor)
		}
		if reason != "" {
			update.SetDeclineReason(reason)
		}
	}
	n, err := update.Save(ctx)
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrIntentStateConflict
	}
	return nil
}

// intentTargetsTitle matches an intents row r whose target lies under Title
// t: the Title's node, one of its seasons, or one of their episodes. Requests
// name a season or episode without a title_id.
const intentTargetsTitle = `(r.title_id = t.id OR r.item_id = t.item_id OR r.entity_id = t.entity_id
	OR r.entity_id IN (SELECT e.id FROM entities e WHERE e.parent_id = t.entity_id)
	OR r.item_id IN (SELECT i.id FROM items i JOIN entities season ON season.id = i.container_id WHERE season.parent_id = t.entity_id))`

// titleHasActiveIntent is true for a Title t with a pending or approved
// Intent (DOM-052).
const titleHasActiveIntent = `EXISTS (SELECT 1 FROM intents r WHERE r.status IN ('pending','approved') AND ` + intentTargetsTitle + `)`

// TitlesWithoutActiveIntent returns the IDs of Titles with no pending or
// approved Intent: the derived "no active intent" filter of DOM-052, which
// replaces Sonarr's KeepAndTag.
func TitlesWithoutActiveIntent(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, postgres bool) ([]int64, error) {
	rows, err := db.QueryContext(ctx, Bind(postgres, "SELECT t.id FROM titles t WHERE NOT "+titleHasActiveIntent+" ORDER BY t.id"))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// TitlesWithoutActiveIntent reads the DOM-052 filter outside a transaction.
func (store *Store) TitlesWithoutActiveIntent(ctx context.Context) ([]int64, error) {
	return TitlesWithoutActiveIntent(ctx, store.State.DB, store.IsPostgres())
}

// TitleIntents returns every non-request Intent of a Title, oldest first, including those
// recorded before the Title existed for its target.
func (tx *Tx) TitleIntents(ctx context.Context, owner *ent.Title) ([]*ent.Intent, error) {
	// Requests are listed by activeTitleRequests, which also covers seasons
	// and episodes.
	q := tx.Catalog.Intent.Query().Where(intent.OriginNEQ(intent.OriginUserRequest))
	switch {
	case owner.EntityID != nil:
		q.Where(intent.Or(intent.TitleIDEQ(owner.ID), intent.EntityIDEQ(*owner.EntityID)))
	case owner.ItemID != nil:
		q.Where(intent.Or(intent.TitleIDEQ(owner.ID), intent.ItemIDEQ(*owner.ItemID)))
	default:
		q.Where(intent.TitleIDEQ(owner.ID))
	}
	return q.Order(ent.Asc(intent.FieldID)).All(ctx)
}
