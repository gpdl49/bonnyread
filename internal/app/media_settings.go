package app

import (
	"context"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/profiles"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/delayslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/mediasettings"
)

// Per-kind media settings (07-profiles MediaSettingsPreset) and TV slot
// delay links (EVL-068, EVL-073, PRF-073).

var _ httpapi.MediaSettingsBackend = (*App)(nil)

func (app *App) ListMediaSettings(ctx context.Context) (gen.MediaSettingsList, error) {
	rows, err := app.profileService().ListMediaSettings(ctx)
	if err != nil {
		return gen.MediaSettingsList{}, err
	}
	saved := make(map[mediasettings.MediaKind]*ent.MediaSettings, len(rows))
	for _, row := range rows {
		saved[row.MediaKind] = row
	}
	body := gen.MediaSettingsList{Items: []gen.MediaSettings{}}
	for _, kind := range []mediasettings.MediaKind{mediasettings.MediaKindMovie, mediasettings.MediaKindTv} {
		body.Items = append(body.Items, httpapi.MediaSettingsBody(kind, saved[kind]))
	}
	return body, nil
}

// resolveMovieHolds schedules the movie resolve job of each matching hold.
func (app *App) resolveMovieHolds(ctx context.Context, tx *store.Tx, query *ent.PendingGrabQuery) error {
	holds, err := query.All(ctx)
	if err != nil {
		return err
	}
	now := time.Now()
	for _, hold := range holds {
		if err := app.movieSearch().ScheduleResolve(ctx, tx, hold.ItemID, hold.Slot, now); err != nil {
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
	definitions, linked, err := app.profileService().ListTVDelaySlots(ctx)
	if err != nil {
		return gen.TVDelaySlots{}, err
	}
	body := gen.TVDelaySlots{Items: make([]gen.TVDelaySlot, 0, len(definitions))}
	for _, definition := range definitions {
		body.Items = append(body.Items, httpapi.TVDelaySlotBody(definition, linked[definition.ID]))
	}
	return body, nil
}

var propersByAPI = map[gen.PropersRepacks]mediasettings.PropersRepacks{
	gen.PreferAndUpgrade: mediasettings.PropersRepacksPreferAndUpgrade,
	gen.DoNotUpgrade:     mediasettings.PropersRepacksDoNotUpgrade,
	gen.DoNotPrefer:      mediasettings.PropersRepacksDoNotPrefer,
}

func (app *App) ReplaceTVDelaySlot(ctx context.Context, slotDefinitionID string, input gen.DelaySlotInput) (gen.TVDelaySlot, error) {
	view, err := app.profileService().ReplaceTVDelaySlot(ctx, slotDefinitionID, delaySlotProfileID(input))
	if view.Definition == nil {
		return gen.TVDelaySlot{}, httpapi.ProfileProblem(err)
	}
	return httpapi.TVDelaySlotBody(view.Definition, view.Profile), httpapi.ProfileProblem(err)
}

func (app *App) ReplaceMediaSettings(ctx context.Context, kind gen.LibraryMediaKind, input gen.MediaSettingsInput) (gen.MediaSettings, error) {
	stored := mediasettings.MediaKind(kind)
	row, err := app.profileService().ReplaceMediaSettings(ctx, stored, propersByAPI[input.PropersRepacks], string(input.PropersRepacks))
	if row == nil {
		return gen.MediaSettings{}, httpapi.ProfileProblem(err)
	}
	return httpapi.MediaSettingsBody(stored, row), httpapi.ProfileProblem(err)
}
