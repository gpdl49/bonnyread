package app

import (
	"context"
	"net/http"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/profiles"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/oapi-codegen/nullable"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/delayslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/mediasettings"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pendinggrab"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
)

// Per-kind media settings (07-profiles MediaSettingsPreset) and TV slot
// delay links (EVL-068, EVL-073, PRF-073).

var _ httpapi.MediaSettingsBackend = (*App)(nil)

var propersByAPI = map[gen.PropersRepacks]mediasettings.PropersRepacks{
	gen.PreferAndUpgrade: mediasettings.PropersRepacksPreferAndUpgrade,
	gen.DoNotUpgrade:     mediasettings.PropersRepacksDoNotUpgrade,
	gen.DoNotPrefer:      mediasettings.PropersRepacksDoNotPrefer,
}

func mediaSettingsBody(kind mediasettings.MediaKind, row *ent.MediaSettings) gen.MediaSettings {
	body := gen.MediaSettings{MediaKind: gen.LibraryMediaKind(kind), PropersRepacks: gen.PreferAndUpgrade}
	if row == nil {
		return body
	}
	for api, stored := range propersByAPI {
		if stored == row.PropersRepacks {
			body.PropersRepacks = api
		}
	}
	body.Version = int(row.Version)
	return body
}

func (app *App) ListMediaSettings(ctx context.Context) (gen.MediaSettingsList, error) {
	rows, err := app.store.Catalog.MediaSettings.Query().All(ctx)
	if err != nil {
		return gen.MediaSettingsList{}, err
	}
	saved := make(map[mediasettings.MediaKind]*ent.MediaSettings, len(rows))
	for _, row := range rows {
		saved[row.MediaKind] = row
	}
	body := gen.MediaSettingsList{Items: []gen.MediaSettings{}}
	for _, kind := range []mediasettings.MediaKind{mediasettings.MediaKindMovie, mediasettings.MediaKindTv} {
		body.Items = append(body.Items, mediaSettingsBody(kind, saved[kind]))
	}
	return body, nil
}

// ReplaceMediaSettings saves a kind's settings. Delay holds of the kind are
// re-evaluated under the new policy (EVL-079).
func (app *App) ReplaceMediaSettings(ctx context.Context, kind gen.LibraryMediaKind, input gen.MediaSettingsInput) (gen.MediaSettings, error) {
	var body gen.MediaSettings
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		stored := mediasettings.MediaKind(kind)
		if mediasettings.MediaKindValidator(stored) != nil {
			return problem(http.StatusNotFound, "not_found", "Media kind not found.")
		}
		propers, ok := propersByAPI[input.PropersRepacks]
		if !ok {
			return problem(http.StatusUnprocessableEntity, "validation_failed", "Unknown propers and repacks policy.")
		}
		row, err := app.profileService().SaveMediaSettings(ctx, tx, stored, propers)
		if err != nil {
			return err
		}
		body = mediaSettingsBody(stored, row)
		return audit.Record(identity.AuditRecord{Action: "media_settings.updated", TargetType: "media_settings", TargetID: string(stored),
			TargetName: string(stored), Outcome: auditevent.OutcomeOk,
			Diff: map[string]any{"after": map[string]any{"propersRepacks": string(input.PropersRepacks)}}})
	})
	return body, err
}

// resolveMovieHolds schedules the movie resolve job of each matching hold.
func (app *App) resolveMovieHolds(ctx context.Context, tx *store.Tx, query *ent.PendingGrabQuery) error {
	holds, err := query.All(ctx)
	if err != nil {
		return err
	}
	now := time.Now()
	for _, hold := range holds {
		if err := app.scheduleResolve(ctx, tx, hold.ItemID, hold.Slot, now); err != nil {
			return err
		}
	}
	return nil
}

// loadTVDelayPolicy resolves the delay of a TV placement (PRF-073): the
// placement's override, else its slot definition's link, else no delay.
func loadTVDelayPolicy(ctx context.Context, client *ent.Client, placement *ent.TitleSlot) (*evaluate.DelayPolicy, error) {
	if id := placement.DelayProfileOverrideID; id != nil {
		profile, err := client.DelayProfile.Get(ctx, *id)
		if err == nil || !ent.IsNotFound(err) {
			return profiles.DelayPolicyOf(profile), err
		}
	}
	link, err := client.DelaySlot.Query().Where(delayslot.MediaKindEQ(delayslot.MediaKindTv), delayslot.SlotEQ(placement.SlotDefinitionID)).
		WithDelayProfile().Only(ctx)
	if ent.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return profiles.DelayPolicyOf(link.Edges.DelayProfile), nil
}

func (app *App) ListTVDelaySlots(ctx context.Context) (gen.TVDelaySlots, error) {
	definitions, err := app.store.Catalog.SlotDefinition.Query().Where(slotdefinition.MediaKindEQ(slotdefinition.MediaKindTv)).
		Order(ent.Asc(slotdefinition.FieldPosition), ent.Asc(slotdefinition.FieldID)).All(ctx)
	if err != nil {
		return gen.TVDelaySlots{}, err
	}
	links, err := app.store.Catalog.DelaySlot.Query().Where(delayslot.MediaKindEQ(delayslot.MediaKindTv)).WithDelayProfile().All(ctx)
	if err != nil {
		return gen.TVDelaySlots{}, err
	}
	linked := make(map[string]*ent.DelayProfile, len(links))
	for _, link := range links {
		linked[link.Slot] = link.Edges.DelayProfile
	}
	body := gen.TVDelaySlots{Items: make([]gen.TVDelaySlot, 0, len(definitions))}
	for _, definition := range definitions {
		body.Items = append(body.Items, tvDelaySlotBody(definition, linked[definition.ID]))
	}
	return body, nil
}

func tvDelaySlotBody(definition *ent.SlotDefinition, profile *ent.DelayProfile) gen.TVDelaySlot {
	item := gen.TVDelaySlot{SlotDefinitionId: definition.ID, Slot: definition.Name,
		DelayProfileId: nullable.NewNullNullable[int64](), DelayProfileName: nullable.NewNullNullable[string]()}
	if profile != nil {
		item.DelayProfileId, item.DelayProfileName = nullable.NewNullableWithValue(profile.ID), nullable.NewNullableWithValue(profile.Name)
	}
	return item
}

// ReplaceTVDelaySlot sets or clears a TV slot's delay profile. The slot's
// Delay holds are re-evaluated with the new policy (EVL-079).
func (app *App) ReplaceTVDelaySlot(ctx context.Context, slotDefinitionID string, input gen.DelaySlotInput) (gen.TVDelaySlot, error) {
	var body gen.TVDelaySlot
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		definition, err := tx.Catalog.SlotDefinition.Get(ctx, slotDefinitionID)
		if ent.IsNotFound(err) || (err == nil && definition.MediaKind != slotdefinition.MediaKindTv) {
			return problem(http.StatusNotFound, "not_found", "TV slot not found")
		}
		if err != nil {
			return err
		}
		current := delayslot.And(delayslot.MediaKindEQ(delayslot.MediaKindTv), delayslot.SlotEQ(slotDefinitionID))
		var profile *ent.DelayProfile
		var after any
		if !input.DelayProfileId.IsSpecified() || input.DelayProfileId.IsNull() {
			if _, err := tx.Catalog.DelaySlot.Delete().Where(current).Exec(ctx); err != nil {
				return err
			}
		} else {
			id := input.DelayProfileId.MustGet()
			if profile, err = tx.Catalog.DelayProfile.Get(ctx, id); ent.IsNotFound(err) {
				return problem(http.StatusUnprocessableEntity, "invalid_profile", "The delay profile does not exist.")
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
		body = tvDelaySlotBody(definition, profile)
		if err := app.resolveTVHolds(ctx, tx, tx.Catalog.PendingGrab.Query().Where(pendinggrab.SlotEQ(slotDefinitionID),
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
