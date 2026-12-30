package app

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	"github.com/gpdl49/bonnyread/internal/domain/profiles"

	"github.com/oapi-codegen/nullable"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/delayslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/grabdecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pendinggrab"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// Delay profiles and slot delay links (EVL-073, PRF-073), and the grab
// decisions of a movie (EVL-100).

var _ httpapi.DelayBackend = (*App)(nil)

// loadDelayPolicy resolves the delay in effect for a movie slot (PRF-073):
// the slot override, else the delay profile of the quality profile bound to
// the slot, unless that delay profile is limited to other slots, else no
// delay. profile may be nil. TitleSlot overrides and tag-scoped profiles
// are not resolved yet.
func loadDelayPolicy(ctx context.Context, client *ent.Client, slot string, profile *ent.QualityProfile) (*evaluate.DelayPolicy, error) {
	link, err := client.DelaySlot.Query().Where(delayslot.MediaKindEQ(delayslot.MediaKindMovie), delayslot.SlotEQ(slot)).
		WithDelayProfile().Only(ctx)
	switch {
	case err == nil:
		return profiles.DelayPolicyOf(link.Edges.DelayProfile), nil
	case !ent.IsNotFound(err):
		return nil, err
	case profile == nil || profile.DelayProfileID == nil:
		return nil, nil
	}
	p, err := client.DelayProfile.Get(ctx, *profile.DelayProfileID)
	if ent.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	// A movie slot's name is its discriminator.
	if len(p.Slots) > 0 && !slices.ContainsFunc(p.Slots, func(s string) bool { return strings.EqualFold(s, slot) }) {
		return nil, nil
	}
	return profiles.DelayPolicyOf(p), nil
}

func (app *App) ListDelayProfiles(ctx context.Context) (gen.DelayProfiles, error) {
	rows, err := app.profileService().ListDelayProfiles(ctx)
	if err != nil {
		return gen.DelayProfiles{}, err
	}
	body := gen.DelayProfiles{Items: make([]gen.DelayProfile, 0, len(rows))}
	for _, row := range rows {
		view, err := profiles.ReadDelayProfile(ctx, app.store.Catalog, row)
		if err != nil {
			return gen.DelayProfiles{}, err
		}
		body.Items = append(body.Items, httpapi.DelayProfileBody(view))
	}
	return body, nil
}

func (app *App) GetDelayProfile(ctx context.Context, id int64) (gen.DelayProfile, error) {
	row, err := app.store.Catalog.DelayProfile.Get(ctx, id)
	if err != nil {
		return gen.DelayProfile{}, notFound(err, "Delay profile not found")
	}
	view, err := profiles.ReadDelayProfile(ctx, app.store.Catalog, row)
	if err != nil {
		return gen.DelayProfile{}, err
	}
	return httpapi.DelayProfileBody(view), nil
}

func (app *App) ListDelaySlots(ctx context.Context) (gen.DelaySlots, error) {
	rows, err := app.profileService().ListDelaySlots(ctx)
	if err != nil {
		return gen.DelaySlots{}, err
	}
	body := gen.DelaySlots{Items: make([]gen.DelaySlot, 0, len(rows))}
	for _, row := range rows {
		name := row.Edges.DelayProfile.Name
		body.Items = append(body.Items, gen.DelaySlot{Slot: row.Slot, DelayProfileId: nullable.NewNullableWithValue(row.DelayProfileID), DelayProfileName: &name})
	}
	return body, nil
}

// grabDecisionLimit bounds the decisions listed per movie.
const grabDecisionLimit = 50

// ListGrabDecisions answers "why was this grabbed, held or skipped" for a
// movie from its holds and its latest decision per release (EVL-100).
func (app *App) ListGrabDecisions(ctx context.Context, itemID string) (gen.GrabDecisions, error) {
	body := gen.GrabDecisions{Holds: []gen.GrabHold{}, Decisions: []gen.GrabDecision{}}
	id, err := strconv.ParseInt(itemID, 10, 64)
	if err != nil {
		return body, problem(http.StatusNotFound, "not_found", "Movie not found")
	}
	movie, err := catalogrow.MovieByID(ctx, app.store.Catalog, id)
	if err != nil {
		return body, notFound(err, "Movie not found")
	}
	if err := authorizeMovie(ctx, app.store.Catalog, "library:read", movie); err != nil {
		return body, app.recordScopeDenied(ctx, err)
	}
	holds, err := app.store.Catalog.PendingGrab.Query().Where(pendinggrab.ItemIDEQ(movie.ID)).
		Order(ent.Asc(pendinggrab.FieldReason), ent.Asc(pendinggrab.FieldDueAt), ent.Asc(pendinggrab.FieldID)).All(ctx)
	if err != nil {
		return body, err
	}
	for _, h := range holds {
		hold := gen.GrabHold{ReleaseId: h.ReleaseKey, Title: h.Title, Protocol: gen.GrabHoldProtocol(protocolOf(h.Release.Protocol)),
			Reason: gen.GrabHoldReason(h.Reason), DueAt: h.DueAt.UTC(), WindowStart: h.WindowStart.UTC(),
			CreatedAt: h.CreatedAt.UTC(), ExpiresAt: h.ExpiresAt}
		if len(h.ReasonParams) > 0 {
			params := h.ReasonParams
			hold.Params = &params
		}
		body.Holds = append(body.Holds, hold)
	}
	rows, err := app.store.Catalog.GrabDecision.Query().Where(grabdecision.ItemIDEQ(movie.ID)).
		Order(ent.Desc(grabdecision.FieldCreatedAt), ent.Desc(grabdecision.FieldID)).Limit(500).All(ctx)
	if err != nil {
		return body, err
	}
	seen := map[string]bool{}
	for _, row := range rows {
		if seen[row.ReleaseKey] || len(body.Decisions) >= grabDecisionLimit {
			continue
		}
		seen[row.ReleaseKey] = true
		body.Decisions = append(body.Decisions, httpapi.GrabDecisionBody(row))
	}
	return body, nil
}

// resolveSlotHolds re-evaluates the holds of the slots now (EVL-079): a
// changed delay can release a hold early or keep it longer.
func (app *App) resolveSlotHolds(ctx context.Context, tx *store.Tx, slots ...string) error {
	if len(slots) == 0 {
		return nil
	}
	holds, err := tx.Catalog.PendingGrab.Query().Where(pendinggrab.SlotIn(slots...), pendinggrab.ReasonEQ(pendinggrab.ReasonDelay)).All(ctx)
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

func (app *App) CreateDelayProfile(ctx context.Context, input gen.DelayProfileInput) (gen.DelayProfile, error) {
	view, err := app.profileService().CreateDelayProfile(ctx, httpapi.DelayProfileInput(input))
	if view.Row == nil {
		return gen.DelayProfile{}, httpapi.ProfileProblem(err)
	}
	return httpapi.DelayProfileBody(view), httpapi.ProfileProblem(err)
}

func (app *App) ReplaceDelayProfile(ctx context.Context, id int64, ifMatch string, input gen.DelayProfileInput) (gen.DelayProfile, error) {
	view, err := app.profileService().ReplaceDelayProfile(ctx, id, httpapi.ProfileVersionMatches(ifMatch), httpapi.DelayProfileInput(input))
	if view.Row == nil {
		return gen.DelayProfile{}, httpapi.ProfileProblem(err)
	}
	return httpapi.DelayProfileBody(view), httpapi.ProfileProblem(err)
}

func (app *App) DeleteDelayProfile(ctx context.Context, id int64, ifMatch string) error {
	return httpapi.ProfileProblem(app.profileService().DeleteDelayProfile(ctx, id, httpapi.ProfileVersionMatches(ifMatch)))
}

func protocolOf(protocol model.ReleaseProtocol) string {
	if protocol == model.ProtocolTorrent {
		return string(model.ProtocolTorrent)
	}
	return string(model.ProtocolUsenet)
}

func (app *App) ReplaceDelaySlot(ctx context.Context, slot string, input gen.DelaySlotInput) (gen.DelaySlot, error) {
	row, err := app.profileService().ReplaceDelaySlot(ctx, slot, delaySlotProfileID(input))
	body := gen.DelaySlot{Slot: slot, DelayProfileId: nullable.NewNullNullable[int64]()}
	if row != nil {
		body.DelayProfileId = nullable.NewNullableWithValue(row.ID)
		body.DelayProfileName = &row.Name
	}
	return body, httpapi.ProfileProblem(err)
}

func delaySlotProfileID(input gen.DelaySlotInput) *int64 {
	if !input.DelayProfileId.IsSpecified() || input.DelayProfileId.IsNull() {
		return nil
	}
	id := input.DelayProfileId.MustGet()
	return &id
}
