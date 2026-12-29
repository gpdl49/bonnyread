package app

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/oapi-codegen/nullable"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	libraryadoption "github.com/gpdl49/bonnyread/internal/domain/library/adoption"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/delayprofile"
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
		return delayPolicyOf(link.Edges.DelayProfile), nil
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
	return delayPolicyOf(p), nil
}

func (app *App) ListDelayProfiles(ctx context.Context) (gen.DelayProfiles, error) {
	rows, err := app.store.Catalog.DelayProfile.Query().Order(ent.Asc(delayprofile.FieldName)).All(ctx)
	if err != nil {
		return gen.DelayProfiles{}, err
	}
	body := gen.DelayProfiles{Items: make([]gen.DelayProfile, 0, len(rows))}
	for _, row := range rows {
		item, err := delayProfileBody(ctx, app.store.Catalog, row)
		if err != nil {
			return gen.DelayProfiles{}, err
		}
		body.Items = append(body.Items, item)
	}
	return body, nil
}

func (app *App) GetDelayProfile(ctx context.Context, id int64) (gen.DelayProfile, error) {
	row, err := app.store.Catalog.DelayProfile.Get(ctx, id)
	if err != nil {
		return gen.DelayProfile{}, notFound(err, "Delay profile not found")
	}
	return delayProfileBody(ctx, app.store.Catalog, row)
}

func checkDelayInput(input gen.DelayProfileInput) error {
	if strings.TrimSpace(input.Name) == "" {
		return problem(http.StatusUnprocessableEntity, "invalid_profile", "The delay profile needs a name.")
	}
	return nil
}

func (app *App) CreateDelayProfile(ctx context.Context, input gen.DelayProfileInput) (gen.DelayProfile, error) {
	var body gen.DelayProfile
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		if err := checkDelayInput(input); err != nil {
			return err
		}
		row, err := tx.Catalog.DelayProfile.Create().SetName(strings.TrimSpace(input.Name)).
			SetPreferredProtocol(delayprofile.PreferredProtocol(input.PreferredProtocol)).SetOnlyProtocol(valueOf(input.OnlyProtocol)).
			SetUsenetDelaySeconds(input.UsenetDelaySeconds).SetTorrentDelaySeconds(input.TorrentDelaySeconds).
			SetBypassIfHighestQuality(input.BypassIfHighestQuality).SetBypassIfAboveScore(input.BypassIfAboveScore).
			SetBypassMinScore(input.BypassMinScore).Save(ctx)
		if ent.IsConstraintError(err) {
			return problem(http.StatusConflict, "conflict", "A delay profile with this name already exists.")
		}
		if err != nil {
			return err
		}
		if body, err = delayProfileBody(ctx, tx.Catalog, row); err != nil {
			return err
		}
		return profileChanged(ctx, tx, audit, "delay_profile", row.ID, row.Name, "created")
	})
	return body, err
}

func (app *App) ReplaceDelayProfile(ctx context.Context, id int64, ifMatch string, input gen.DelayProfileInput) (gen.DelayProfile, error) {
	var body gen.DelayProfile
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := tx.Catalog.DelayProfile.Get(ctx, id)
		if err != nil {
			return notFound(err, "Delay profile not found")
		}
		if ifMatch != httpapi.NamingETag(int(row.Version)) {
			return problem(http.StatusPreconditionFailed, "precondition_failed", "If-Match does not match the current delay profile version.")
		}
		if err := materialisedRow(row.PcdEntityID, "delay profile"); err != nil {
			return err
		}
		if err := checkDelayInput(input); err != nil {
			return err
		}
		row, err = row.Update().Where(delayprofile.VersionEQ(row.Version)).SetName(strings.TrimSpace(input.Name)).
			SetPreferredProtocol(delayprofile.PreferredProtocol(input.PreferredProtocol)).SetOnlyProtocol(valueOf(input.OnlyProtocol)).
			SetUsenetDelaySeconds(input.UsenetDelaySeconds).SetTorrentDelaySeconds(input.TorrentDelaySeconds).
			SetBypassIfHighestQuality(input.BypassIfHighestQuality).SetBypassIfAboveScore(input.BypassIfAboveScore).
			SetBypassMinScore(input.BypassMinScore).AddVersion(1).Save(ctx)
		switch {
		case ent.IsConstraintError(err):
			return problem(http.StatusConflict, "conflict", "A delay profile with this name already exists.")
		case ent.IsNotFound(err):
			return problem(http.StatusPreconditionFailed, "precondition_failed", "The delay profile changed. Reload it and try again.")
		case err != nil:
			return err
		}
		if body, err = delayProfileBody(ctx, tx.Catalog, row); err != nil {
			return err
		}
		if err := app.resolveSlotHolds(ctx, tx, body.Slots...); err != nil {
			return err
		}
		return profileChanged(ctx, tx, audit, "delay_profile", row.ID, row.Name, "updated")
	})
	return body, err
}

func (app *App) DeleteDelayProfile(ctx context.Context, id int64, ifMatch string) error {
	return app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := tx.Catalog.DelayProfile.Get(ctx, id)
		if err != nil {
			return notFound(err, "Delay profile not found")
		}
		if ifMatch != httpapi.NamingETag(int(row.Version)) {
			return problem(http.StatusPreconditionFailed, "precondition_failed", "If-Match does not match the current delay profile version.")
		}
		if err := materialisedRow(row.PcdEntityID, "delay profile"); err != nil {
			return err
		}
		used, err := tx.Catalog.DelaySlot.Query().Where(delayslot.DelayProfileIDEQ(id)).Exist(ctx)
		if err != nil {
			return err
		}
		if used {
			return problem(http.StatusConflict, "profile_in_use", "A movie slot uses this delay profile. Clear the slot first.")
		}
		if err := tx.Catalog.DelayProfile.DeleteOneID(id).Exec(ctx); err != nil {
			return err
		}
		return profileChanged(ctx, tx, audit, "delay_profile", row.ID, row.Name, "deleted")
	})
}

func (app *App) ListDelaySlots(ctx context.Context) (gen.DelaySlots, error) {
	rows, err := app.store.Catalog.DelaySlot.Query().Where(delayslot.MediaKindEQ(delayslot.MediaKindMovie)).
		WithDelayProfile().Order(ent.Asc(delayslot.FieldSlot)).All(ctx)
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

// ReplaceDelaySlot sets or clears the slot's delay profile. Holds of the
// slot are re-evaluated with the new policy at their next resolve.
func (app *App) ReplaceDelaySlot(ctx context.Context, slot string, input gen.DelaySlotInput) (gen.DelaySlot, error) {
	body := gen.DelaySlot{Slot: slot, DelayProfileId: nullable.NewNullNullable[int64]()}
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		if !libraryadoption.ValidSlot(slot) {
			return problem(http.StatusNotFound, "not_found", "Movie slot not found")
		}
		current := delayslot.And(delayslot.MediaKindEQ(delayslot.MediaKindMovie), delayslot.SlotEQ(slot))
		var after any
		if !input.DelayProfileId.IsSpecified() || input.DelayProfileId.IsNull() {
			if _, err := tx.Catalog.DelaySlot.Delete().Where(current).Exec(ctx); err != nil {
				return err
			}
		} else {
			id := input.DelayProfileId.MustGet()
			profile, err := tx.Catalog.DelayProfile.Get(ctx, id)
			if ent.IsNotFound(err) {
				return problem(http.StatusUnprocessableEntity, "invalid_profile", "The delay profile does not exist.")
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
			body.DelayProfileId = nullable.NewNullableWithValue(id)
			body.DelayProfileName = &profile.Name
			after = id
		}
		if err := app.resolveSlotHolds(ctx, tx, slot); err != nil {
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

func delayProfileBody(ctx context.Context, client *ent.Client, row *ent.DelayProfile) (gen.DelayProfile, error) {
	slots, err := client.DelaySlot.Query().Where(delayslot.DelayProfileIDEQ(row.ID)).Order(ent.Asc(delayslot.FieldSlot)).
		Select(delayslot.FieldSlot).Strings(ctx)
	if err != nil {
		return gen.DelayProfile{}, err
	}
	if slots == nil {
		slots = []string{}
	}
	tags, appliesTo := append([]string{}, row.Tags...), append([]string{}, row.Slots...)
	return gen.DelayProfile{
		DdlDelaySeconds: row.DdlDelaySeconds, Tags: tags, AppliesToSlots: appliesTo,
		Id: row.ID, Name: row.Name, Version: int(row.Version), Slots: slots, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
		PreferredProtocol: gen.DelayProfilePreferredProtocol(row.PreferredProtocol), OnlyProtocol: new(row.OnlyProtocol),
		UsenetDelaySeconds: row.UsenetDelaySeconds, TorrentDelaySeconds: row.TorrentDelaySeconds,
		BypassIfHighestQuality: row.BypassIfHighestQuality, BypassIfAboveScore: row.BypassIfAboveScore,
		BypassMinScore: row.BypassMinScore,
	}, nil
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
	movie, err := store.MovieByID(ctx, app.store.Catalog, id)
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
		body.Decisions = append(body.Decisions, grabDecisionBody(row))
	}
	return body, nil
}

func protocolOf(protocol model.ReleaseProtocol) string {
	if protocol == model.ProtocolTorrent {
		return string(model.ProtocolTorrent)
	}
	return string(model.ProtocolUsenet)
}

func grabDecisionBody(row *ent.GrabDecision) gen.GrabDecision {
	findings := make([]gen.EvaluationFinding, 0, len(row.Findings))
	for _, f := range row.Findings {
		finding := gen.EvaluationFinding{Stage: gen.EvaluationFindingStage(f.Stage), Code: f.Code, Outcome: gen.EvaluationFindingOutcome(f.Outcome)}
		if len(f.Params) > 0 {
			params := f.Params
			finding.Params = &params
		}
		findings = append(findings, finding)
	}
	codes := slices.Clone(row.Codes)
	if codes == nil {
		codes = []string{}
	}
	return gen.GrabDecision{
		Id: row.ID, ReleaseId: row.ReleaseKey, Title: row.Title, Protocol: gen.GrabDecisionProtocol(protocolOf(model.ReleaseProtocol(row.Protocol))),
		Source: gen.GrabDecisionSource(row.Source), Verdict: gen.GrabDecisionVerdict(row.Verdict), Codes: codes,
		Findings: findings, Quality: row.Quality, Score: row.Score, Until: row.Until, DownloadId: row.DownloadID,
		CreatedAt: row.CreatedAt.UTC(),
	}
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
