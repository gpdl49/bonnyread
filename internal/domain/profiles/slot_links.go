package profiles

import (
	"context"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"
	libraryadoption "github.com/gpdl49/bonnyread/internal/domain/library/adoption"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/delayslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pendinggrab"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/qualityprofile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotprofile"
)

func (app *Service) ReplaceSlotProfile(ctx context.Context, slot string, profileID int64, project func(context.Context, *store.Tx, string) error) (*ent.QualityProfile, error) {
	var body *ent.QualityProfile
	err := app.transact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		if !libraryadoption.ValidSlot(slot) {
			return profileError("not_found", "Movie slot not found")
		}
		profile, err := tx.Catalog.QualityProfile.Get(ctx, profileID)
		if ent.IsNotFound(err) {
			return profileError("invalid_profile", "The quality profile does not exist.")
		}
		if err != nil {
			return err
		}
		if profile.MediaKind != qualityprofile.MediaKindMovie {
			return profileError("invalid_profile", "The profile is not a movie profile.")
		}
		updated, err := tx.Catalog.SlotProfile.Update().Where(slotprofile.MediaKindEQ(slotprofile.MediaKindMovie), slotprofile.SlotEQ(slot)).
			SetQualityProfileID(profile.ID).SetUpdatedAt(time.Now().UTC()).Save(ctx)
		if err != nil {
			return err
		}
		if updated == 0 {
			if err := tx.Catalog.SlotProfile.Create().SetMediaKind(slotprofile.MediaKindMovie).SetSlot(slot).
				SetQualityProfileID(profile.ID).Exec(ctx); err != nil {
				return err
			}
		}
		if err := project(ctx, tx, slot); err != nil {
			return err
		}
		body = profile
		if err := audit.Record(identity.AuditRecord{Action: "slot_profile.updated", TargetType: "slot_profile", TargetID: "movie:" + slot,
			TargetName: slot, Outcome: auditevent.OutcomeOk, Diff: map[string]any{"after": map[string]any{"profileId": profile.ID}}}); err != nil {
			return err
		}
		return tx.Publish(ctx, "profiles", "profiles.changed", map[string]any{"type": "profiles.changed", "slot": slot, "profileIds": []int64{profile.ID}})
	})
	return body, err
}

// ReplaceTVSlotProfile sets a TV slot's default profile and moves the
// slot's series placements to it.
func (app *Service) ReplaceTVSlotProfile(ctx context.Context, slotDefinitionID string, profileID int64, project func(context.Context, *store.Tx, string, int64) error) (TVSlotProfile, error) {
	var body TVSlotProfile
	err := app.transact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		definition, err := tx.Catalog.SlotDefinition.Get(ctx, slotDefinitionID)
		if ent.IsNotFound(err) || (err == nil && definition.MediaKind != slotdefinition.MediaKindTv) {
			return profileError("not_found", "TV slot not found")
		}
		if err != nil {
			return err
		}
		profile, err := tx.Catalog.QualityProfile.Get(ctx, profileID)
		if ent.IsNotFound(err) {
			return profileError("invalid_profile", "The quality profile does not exist.")
		}
		if err != nil {
			return err
		}
		if profile.MediaKind != qualityprofile.MediaKindTv {
			return profileError("invalid_profile", "The profile is not a TV profile.")
		}
		updated, err := tx.Catalog.SlotProfile.Update().Where(slotprofile.MediaKindEQ(slotprofile.MediaKindTv), slotprofile.SlotEQ(slotDefinitionID)).
			SetQualityProfileID(profile.ID).SetUpdatedAt(time.Now().UTC()).Save(ctx)
		if err != nil {
			return err
		}
		if updated == 0 {
			if err := tx.Catalog.SlotProfile.Create().SetMediaKind(slotprofile.MediaKindTv).SetSlot(slotDefinitionID).
				SetQualityProfileID(profile.ID).Exec(ctx); err != nil {
				return err
			}
		}
		if err := project(ctx, tx, slotDefinitionID, profile.ID); err != nil {
			return err
		}
		body = TVSlotProfile{Definition: definition, Profile: profile}
		if err := audit.Record(identity.AuditRecord{Action: "slot_profile.updated", TargetType: "slot_profile", TargetID: "tv:" + slotDefinitionID,
			TargetName: definition.Name, Outcome: auditevent.OutcomeOk, Diff: map[string]any{"after": map[string]any{"profileId": profile.ID}}}); err != nil {
			return err
		}
		return tx.Publish(ctx, "profiles", "profiles.changed", map[string]any{"type": "profiles.changed", "slotDefinitionId": slotDefinitionID, "profileIds": []int64{profile.ID}})
	})
	return body, err
}

// ReplaceDelaySlot sets or clears the slot's delay profile. Holds of the
// slot are re-evaluated with the new policy at their next resolve.
func (app *Service) ReplaceDelaySlot(ctx context.Context, slot string, profileID *int64) (*ent.DelayProfile, error) {
	var body *ent.DelayProfile
	err := app.transact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		if !libraryadoption.ValidSlot(slot) {
			return profileError("not_found", "Movie slot not found")
		}
		current := delayslot.And(delayslot.MediaKindEQ(delayslot.MediaKindMovie), delayslot.SlotEQ(slot))
		var after any
		if profileID == nil {
			if _, err := tx.Catalog.DelaySlot.Delete().Where(current).Exec(ctx); err != nil {
				return err
			}
		} else {
			id := *profileID
			profile, err := tx.Catalog.DelayProfile.Get(ctx, id)
			if ent.IsNotFound(err) {
				return profileError("invalid_profile", "The delay profile does not exist.")
			}
			if err != nil {
				return err
			}
			updated, err := tx.Catalog.DelaySlot.Update().Where(current).SetDelayProfileID(id).SetUpdatedAt(time.Now().UTC()).Save(ctx)
			if err != nil {
				return err
			}
			if updated == 0 {
				if err := tx.Catalog.DelaySlot.Create().SetMediaKind(delayslot.MediaKindMovie).SetSlot(slot).SetDelayProfileID(id).Exec(ctx); err != nil {
					return err
				}
			}
			body = profile
			after = id
		}
		if err := app.holds.Slots(ctx, tx, slot); err != nil {
			return err
		}
		if err := audit.Record(identity.AuditRecord{Action: "delay_slot.updated", TargetType: "delay_slot", TargetID: "movie:" + slot,
			TargetName: slot, Outcome: auditevent.OutcomeOk, Diff: map[string]any{"after": map[string]any{"delayProfileId": after}}}); err != nil {
			return err
		}
		return tx.Publish(ctx, "profiles", "profiles.changed", map[string]any{"type": "profiles.changed", "kind": "delay_slot", "slot": slot})
	})
	return body, err
}

// ReplaceTVDelaySlot sets or clears a TV slot's delay profile. The slot's
// Delay holds are re-evaluated with the new policy (EVL-079).
func (app *Service) ReplaceTVDelaySlot(ctx context.Context, slotDefinitionID string, profileID *int64) (TVDelaySlot, error) {
	var body TVDelaySlot
	err := app.transact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		definition, err := tx.Catalog.SlotDefinition.Get(ctx, slotDefinitionID)
		if ent.IsNotFound(err) || (err == nil && definition.MediaKind != slotdefinition.MediaKindTv) {
			return profileError("not_found", "TV slot not found")
		}
		if err != nil {
			return err
		}
		current := delayslot.And(delayslot.MediaKindEQ(delayslot.MediaKindTv), delayslot.SlotEQ(slotDefinitionID))
		var profile *ent.DelayProfile
		var after any
		if profileID == nil {
			if _, err := tx.Catalog.DelaySlot.Delete().Where(current).Exec(ctx); err != nil {
				return err
			}
		} else {
			id := *profileID
			if profile, err = tx.Catalog.DelayProfile.Get(ctx, id); ent.IsNotFound(err) {
				return profileError("invalid_profile", "The delay profile does not exist.")
			} else if err != nil {
				return err
			}
			updated, err := tx.Catalog.DelaySlot.Update().Where(current).SetDelayProfileID(id).SetUpdatedAt(time.Now().UTC()).Save(ctx)
			if err != nil {
				return err
			}
			if updated == 0 {
				if err := tx.Catalog.DelaySlot.Create().SetMediaKind(delayslot.MediaKindTv).SetSlot(slotDefinitionID).SetDelayProfileID(id).Exec(ctx); err != nil {
					return err
				}
			}
			after = id
		}
		body = TVDelaySlot{Definition: definition, Profile: profile}
		if err := app.holds.TV(ctx, tx, tx.Catalog.PendingGrab.Query().Where(pendinggrab.SlotEQ(slotDefinitionID),
			pendinggrab.ReasonEQ(pendinggrab.ReasonDelay))); err != nil {
			return err
		}
		if err := audit.Record(identity.AuditRecord{Action: "delay_slot.updated", TargetType: "delay_slot", TargetID: "tv:" + slotDefinitionID,
			TargetName: definition.Name, Outcome: auditevent.OutcomeOk, Diff: map[string]any{"after": map[string]any{"delayProfileId": after}}}); err != nil {
			return err
		}
		return tx.Publish(ctx, "profiles", "profiles.changed", map[string]any{"type": "profiles.changed", "kind": "delay_slot", "slotDefinitionId": slotDefinitionID})
	})
	return body, err
}

type TVSlotProfile struct {
	Definition *ent.SlotDefinition
	Profile    *ent.QualityProfile
}

type TVDelaySlot struct {
	Definition *ent.SlotDefinition
	Profile    *ent.DelayProfile
}
