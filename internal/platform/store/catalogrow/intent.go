package catalogrow

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// IntentInput is one add path's reason for a catalog node to be in the
// library for one slot (DOM-065, DOM-066).
type IntentInput struct {
	Origin model.Origin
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
func EnsureIntent(ctx context.Context, catalog *ent.Client, in IntentInput) (row *ent.Intent, created bool, err error) {
	if in.Origin == model.OriginUserRequest {
		return nil, false, errors.New("user_request intents are created by CreateUserRequest")
	}
	key, err := model.TargetKey(in.EntityID, in.ItemID)
	if err != nil {
		return nil, false, err
	}
	if in.SlotDefinitionID == "" {
		return nil, false, errors.New("intent slot is required")
	}
	list := in.Origin == model.OriginImportList || in.Origin == model.OriginWatchlist
	if list != (in.ImportListID > 0) || list != (in.ListEntryRef != "") {
		return nil, false, errors.New("list intents, and only they, need a list and an entry reference")
	}
	initial, err := model.InitialStatus(in.Origin, in.ManualApproval, in.AutoApproved)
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
		existing, err = catalog.Intent.Query().Where(intent.ImportListIDEQ(in.ImportListID), intent.TargetKeyEQ(key),
			intent.SlotDefinitionIDEQ(in.SlotDefinitionID)).Only(ctx)
	} else {
		existing, err = catalog.Intent.Query().Where(intent.OriginEQ(intent.Origin(in.Origin)), intent.TargetKeyEQ(key),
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
			next := model.Reactivate(model.Status(existing.Status), initial)
			if next != model.Status(existing.Status) {
				update.SetStatus(intent.Status(next)).ClearWithdrawnAt().ClearFulfilledAt()
				if next == model.StatusApproved {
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

	if err := checkIntentSlot(ctx, catalog, in); err != nil {
		return nil, false, err
	}
	create := catalog.Intent.Create().SetCreatedAt(now).SetUpdatedAt(now).SetOrigin(intent.Origin(in.Origin)).
		SetStatus(intent.Status(initial)).SetTargetKey(key).SetSlotDefinitionID(in.SlotDefinitionID).
		SetNillablePreset(in.Preset).SetIncludeSpecials(in.IncludeSpecials).SetSearchOnFulfil(in.SearchOnFulfil).
		SetOverrides(in.Overrides).SetIsAuto(in.Origin == model.OriginWatchlist)
	if in.EntityID > 0 {
		create.SetEntityID(in.EntityID)
	} else {
		create.SetItemID(in.ItemID)
	}
	if initial == model.StatusApproved {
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
		if err := catalog.IntentScope.Create().SetIntentID(row.ID).SetEntityID(id).Exec(ctx); err != nil {
			return nil, false, err
		}
	}
	return row, true, nil
}

func checkIntentSlot(ctx context.Context, catalog *ent.Client, in IntentInput) error {
	slot, err := catalog.SlotDefinition.Get(ctx, in.SlotDefinitionID)
	if err != nil {
		return err
	}
	if in.TitleID > 0 {
		owner, err := catalog.Title.Get(ctx, in.TitleID)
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
func EnsureTitleIntent(ctx context.Context, catalog *ent.Client, owner *ent.Title, origin model.Origin, slotID, requestedBy string) (*ent.Intent, error) {
	if slotID == "" {
		slot, err := catalog.SlotDefinition.Query().Where(slotdefinition.MediaKindEQ(slotdefinition.MediaKind(owner.MediaKind))).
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
	row, _, err := EnsureIntent(ctx, catalog, in)
	return row, err
}
