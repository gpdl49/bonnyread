package repo

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"

	"github.com/gpdl49/bonnyread/internal/domain/library"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/importlist"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
)

// RetractionOutcome is the effect retraction had on one Title (DOM-094).
type RetractionOutcome struct {
	TitleID int64
	Lists   []int64
	Effect  library.Retraction
	// Blocked explains a removal that fell back to unmonitor.
	Blocked string
}

// RetractImportLists withdraws the list intents whose entries are gone and
// applies each list's retraction policy to the Titles they leave without an
// active intent (DOM-094, Flow 4.6 steps 2–3). present maps every enabled
// list to the list_entry_ref values of its successful fetch in this run; the
// caller must not call it when any enabled list failed to fetch.
func RetractImportLists(ctx context.Context, tx *store.Tx, present map[int64]map[string]bool, now time.Time) ([]RetractionOutcome, error) {
	now = now.UTC().Truncate(time.Microsecond)
	type affected struct {
		policies map[int64]library.Retraction
		intents  []*ent.Intent
	}
	byTitle := map[int64]*affected{}
	var order []int64
	listIDs := make([]int64, 0, len(present))
	for id := range present {
		listIDs = append(listIDs, id)
	}
	slices.Sort(listIDs)
	for _, listID := range listIDs {
		list, err := tx.Catalog.ImportList.Get(ctx, listID)
		if err != nil {
			return nil, err
		}
		rows, err := tx.Catalog.Intent.Query().Where(intent.ImportListIDEQ(listID),
			intent.StatusIn(intent.StatusPending, intent.StatusApproved)).Order(ent.Asc(intent.FieldID)).All(ctx)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			if row.ListEntryRef != nil && present[listID][*row.ListEntryRef] {
				continue
			}
			if err := TransitionIntent(ctx, tx, row.ID, model.Status(row.Status), model.StatusWithdrawn, "", "", now); err != nil {
				return nil, err
			}
			titleID := int64(0)
			if row.TitleID != nil {
				titleID = *row.TitleID
			} else {
				var eID, iID int64
				if row.EntityID != nil {
					eID = *row.EntityID
				}
				if row.ItemID != nil {
					iID = *row.ItemID
				}
				owned, err := titleOf(ctx, tx, eID, iID)
				if err != nil {
					return nil, err
				}
				if owned != nil {
					titleID = owned.ID
				}
			}
			if titleID == 0 {
				continue // never fulfilled: nothing to retract
			}
			a := byTitle[titleID]
			if a == nil {
				a = &affected{policies: map[int64]library.Retraction{}}
				byTitle[titleID] = a
				order = append(order, titleID)
			}
			a.policies[listID] = library.Retraction(list.Retraction)
			a.intents = append(a.intents, row)
		}
	}
	var outcomes []RetractionOutcome
	for _, titleID := range order {
		a := byTitle[titleID]
		owner, err := tx.Catalog.Title.Get(ctx, titleID)
		if err != nil {
			return nil, err
		}
		states, err := titleIntentStates(ctx, tx, owner)
		if err != nil {
			return nil, err
		}
		out := RetractionOutcome{TitleID: titleID, Effect: library.RetractionFor(states, a.policies)}
		for id := range a.policies {
			out.Lists = append(out.Lists, id)
		}
		slices.Sort(out.Lists)
		switch out.Effect {
		case library.RetractionRemoveKeepFiles, library.RetractionRemoveDeleteFiles:
			// remove_delete_files cannot be configured yet; keep files.
			err = RemoveTitle(ctx, tx, titleID, RemoveTitleOptions{KeepFiles: true, Now: now})
			if errors.Is(err, ErrTitleInUse) {
				out.Effect, out.Blocked = library.RetractionUnmonitor, "title_in_use"
				err = unmonitorRetracted(ctx, tx, owner, a.intents)
			}
		case library.RetractionUnmonitor:
			err = unmonitorRetracted(ctx, tx, owner, a.intents)
		}
		if err != nil {
			return nil, err
		}
		if out.Effect != library.RetractionNone {
			if err := tx.Publish(ctx, "library", "title.retracted", map[string]any{
				"type": "title.retracted", "title": titleID, "lists": out.Lists, "effect": out.Effect, "blocked": out.Blocked,
			}); err != nil {
				return nil, err
			}
		}
		outcomes = append(outcomes, out)
	}
	return outcomes, nil
}

// titleIntentStates lists every intent on a Title for RetractionFor,
// including its active user requests on the Title, its seasons or episodes.
func titleIntentStates(ctx context.Context, tx *store.Tx, owner *ent.Title) ([]library.IntentState, error) {
	rows, err := TitleIntents(ctx, tx, owner)
	if err != nil {
		return nil, err
	}
	states := make([]library.IntentState, 0, len(rows))
	for _, row := range rows {
		s := library.IntentState{Origin: model.Origin(row.Origin), Status: model.Status(row.Status)}
		if row.ImportListID != nil {
			s.ImportListID = *row.ImportListID
		}
		states = append(states, s)
	}
	requests, err := activeTitleRequests(ctx, tx, owner)
	if err != nil {
		return nil, err
	}
	for range requests {
		states = append(states, library.IntentState{Origin: model.OriginUserRequest, Status: model.StatusApproved})
	}
	return states, nil
}

// unmonitorRetracted sets monitored=false on the Title's ItemSlots in the
// withdrawn intents' slots and scope (DOM-094, DOM-081 cause retraction).
func unmonitorRetracted(ctx context.Context, tx *store.Tx, owner *ent.Title, withdrawn []*ent.Intent) error {
	for _, in := range withdrawn {
		scope, err := in.QueryScope().All(ctx)
		if err != nil {
			return err
		}
		q := tx.Catalog.ItemSlot.Query().Where(itemslot.SlotDefinitionIDEQ(in.SlotDefinitionID), itemslot.MonitoredEQ(true),
			itemslot.HasTitleSlotWith(titleslot.TitleIDEQ(owner.ID)))
		if len(scope) > 0 {
			seasons := make([]int64, 0, len(scope))
			for _, s := range scope {
				seasons = append(seasons, s.EntityID)
			}
			q.Where(itemslot.HasItemWith(item.ContainerIDIn(seasons...)))
		}
		slots, err := q.All(ctx)
		if err != nil {
			return err
		}
		for _, slot := range slots {
			updated, err := slot.Update().SetMonitored(false).AddVersion(1).Save(ctx)
			if err != nil {
				return err
			}
			if err := tx.Publish(ctx, "library", "item_slot.monitoring_changed", map[string]any{
				"type": "item_slot.monitoring_changed", "item": strconv.FormatInt(slot.ItemID, 10), "slot": slot.SlotDefinitionID,
				"old": true, "new": false, "cause": "retraction", "version": updated.Version,
			}); err != nil {
				return err
			}
		}
	}
	return nil
}

// EnabledImportLists returns the enabled lists, oldest first.
func EnabledImportLists(ctx context.Context, tx *store.Tx) ([]*ent.ImportList, error) {
	return tx.Catalog.ImportList.Query().Where(importlist.EnabledEQ(true)).Order(ent.Asc(importlist.FieldID)).All(ctx)
}
