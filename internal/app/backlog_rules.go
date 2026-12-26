package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/backlog"
	"github.com/gpdl49/bonnyread/internal/httpapi"
	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
	"github.com/gpdl49/bonnyread/internal/store"
	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/backlogrule"
	"github.com/gpdl49/bonnyread/internal/store/ent/searchintent"
	"github.com/gpdl49/bonnyread/internal/store/model"
)

var _ httpapi.BacklogBackend = (*App)(nil)

// backlogRuleSpec is a validated BacklogRuleInput with defaults applied
// (DLD-113–DLD-117).
type backlogRuleSpec struct {
	name                                                string
	enabled                                             bool
	mediaKind                                           *backlogrule.MediaKind
	slot                                                *string
	reasons                                             []string
	filter                                              *model.FilterNode
	selector                                            backlogrule.Selector
	batch, interval, minCycle, grace, activeDownloadCap int
}

func backlogInvalid(detail string) error {
	return problem(http.StatusUnprocessableEntity, "validation_failed", detail)
}

func (app *App) backlogSpec(ctx context.Context, client *ent.Client, in gen.BacklogRuleInput) (backlogRuleSpec, error) {
	spec := backlogRuleSpec{name: strings.TrimSpace(in.Name), enabled: valueOr(in.Enabled, true),
		reasons: slices.Clone(backlog.AllReasons), selector: backlogrule.SelectorBalancedWeighted,
		batch: valueOr(in.Batch, 1), interval: valueOr(in.IntervalSeconds, 600), minCycle: valueOr(in.MinCycleSeconds, 7*24*3600),
		grace: valueOr(in.PostReleaseGraceSeconds, 6*3600), activeDownloadCap: valueOr(in.ActiveDownloadCap, 3)}
	if spec.name == "" {
		return spec, backlogInvalid("name must not be blank.")
	}
	if in.Reasons != nil {
		spec.reasons = spec.reasons[:0]
		for _, r := range *in.Reasons {
			spec.reasons = append(spec.reasons, string(r))
		}
	}
	if in.Selector != nil {
		spec.selector = backlogrule.Selector(*in.Selector)
	}
	if in.MediaKind != nil {
		kind := backlogrule.MediaKind(*in.MediaKind)
		spec.mediaKind = &kind
	}
	if in.Slot != nil {
		slot, err := client.SlotDefinition.Get(ctx, *in.Slot)
		if ent.IsNotFound(err) {
			return spec, backlogInvalid("slot does not name a slot definition.")
		}
		if err != nil {
			return spec, err
		}
		if spec.mediaKind != nil && string(slot.MediaKind) != string(*spec.mediaKind) {
			return spec, backlogInvalid("slot belongs to another media kind.")
		}
		spec.slot = &slot.ID
	}
	if in.Filter != nil {
		raw, err := json.Marshal(in.Filter)
		if err != nil {
			return spec, err
		}
		spec.filter = &model.FilterNode{}
		if err := json.Unmarshal(raw, spec.filter); err != nil {
			return spec, backlogInvalid("filter is not a filter node.")
		}
		if err := backlog.Validate(spec.filter); err != nil {
			var field *backlog.FieldError
			if errors.As(err, &field) {
				return spec, &httpapi.Problem{Status: http.StatusUnprocessableEntity, Code: "invalid_filter", Detail: err.Error(),
					Errors: []httpapi.FieldError{{Code: "invalid_filter", Message: field.Detail, Pointer: field.Path}}}
			}
			return spec, err
		}
	}
	return spec, nil
}

func backlogRuleBody(row *ent.BacklogRule) gen.BacklogRule {
	body := gen.BacklogRule{Id: row.ID, Name: row.Name, Enabled: row.Enabled, Reasons: row.Reasons, Selector: string(row.Selector),
		Batch: row.Batch, IntervalSeconds: row.IntervalS, MinCycleSeconds: row.MinCycleS, PostReleaseGraceSeconds: row.PostReleaseGraceS,
		ActiveDownloadCap: row.ActiveDownloadCap, Cycle: row.Cycle, CycleStartedAt: row.CycleStartedAt, LastRunAt: row.LastRunAt,
		Version: int(row.Version), Slot: row.SlotDefinitionID}
	if body.Reasons == nil {
		body.Reasons = []string{}
	}
	if row.MediaKind != nil {
		kind := string(*row.MediaKind)
		body.MediaKind = &kind
	}
	if row.Filter != nil {
		if raw, err := json.Marshal(row.Filter); err == nil {
			var filter gen.BacklogFilterNode
			if json.Unmarshal(raw, &filter) == nil {
				body.Filter = &filter
			}
		}
	}
	return body
}

// ListBacklogRules lists every backlog rule by id.
func (app *App) ListBacklogRules(ctx context.Context) (gen.BacklogRuleList, error) {
	rows, err := app.store.Catalog.BacklogRule.Query().Order(ent.Asc(backlogrule.FieldID)).All(ctx)
	body := gen.BacklogRuleList{Items: make([]gen.BacklogRule, 0, len(rows))}
	for _, row := range rows {
		body.Items = append(body.Items, backlogRuleBody(row))
	}
	return body, err
}

// GetBacklogRule reads one rule.
func (app *App) GetBacklogRule(ctx context.Context, id int64) (gen.BacklogRule, error) {
	row, err := app.store.Catalog.BacklogRule.Get(ctx, id)
	if err != nil {
		return gen.BacklogRule{}, notFound(err, "Backlog rule not found.")
	}
	return backlogRuleBody(row), nil
}

// CreateBacklogRule stores a rule and its schedule.
func (app *App) CreateBacklogRule(ctx context.Context, in gen.BacklogRuleInput) (gen.BacklogRule, error) {
	var body gen.BacklogRule
	err := app.transact(ctx, func(tx *store.Tx, audit *auditLog) error {
		spec, err := app.backlogSpec(ctx, tx.Catalog, in)
		if err != nil {
			return err
		}
		create := tx.Catalog.BacklogRule.Create().SetName(spec.name).SetEnabled(spec.enabled).SetNillableMediaKind(spec.mediaKind).
			SetNillableSlotDefinitionID(spec.slot).SetReasons(spec.reasons).SetSelector(spec.selector).SetBatch(spec.batch).
			SetIntervalS(spec.interval).SetMinCycleS(spec.minCycle).SetPostReleaseGraceS(spec.grace).
			SetActiveDownloadCap(spec.activeDownloadCap).SetCycleStartedAt(app.clock())
		if spec.filter != nil {
			create.SetFilter(spec.filter)
		}
		row, err := create.Save(ctx)
		if ent.IsConstraintError(err) {
			return problem(http.StatusConflict, "conflict", "A backlog rule with this name already exists.")
		}
		if err != nil {
			return err
		}
		if err := app.backlogRuleChanged(ctx, tx, row); err != nil {
			return err
		}
		body = backlogRuleBody(row)
		return backlogAudit(ctx, tx, audit, row, "created")
	})
	return body, err
}

// ReplaceBacklogRule replaces a rule's settings, keeping its cycle.
func (app *App) ReplaceBacklogRule(ctx context.Context, id int64, ifMatch string, in gen.BacklogRuleInput) (gen.BacklogRule, error) {
	var body gen.BacklogRule
	err := app.transact(ctx, func(tx *store.Tx, audit *auditLog) error {
		row, err := tx.Catalog.BacklogRule.Get(ctx, id)
		if err != nil {
			return notFound(err, "Backlog rule not found.")
		}
		if ifMatch != httpapi.NamingETag(int(row.Version)) {
			return problem(http.StatusPreconditionFailed, "precondition_failed", "If-Match does not match the current backlog rule version.")
		}
		spec, err := app.backlogSpec(ctx, tx.Catalog, in)
		if err != nil {
			return err
		}
		update := row.Update().Where(backlogrule.VersionEQ(row.Version)).SetName(spec.name).SetEnabled(spec.enabled).
			ClearMediaKind().SetNillableMediaKind(spec.mediaKind).ClearSlotDefinitionID().SetNillableSlotDefinitionID(spec.slot).
			SetReasons(spec.reasons).SetSelector(spec.selector).SetBatch(spec.batch).SetIntervalS(spec.interval).
			SetMinCycleS(spec.minCycle).SetPostReleaseGraceS(spec.grace).SetActiveDownloadCap(spec.activeDownloadCap).AddVersion(1)
		if spec.filter != nil {
			update.SetFilter(spec.filter)
		} else {
			update.ClearFilter()
		}
		row, err = update.Save(ctx)
		switch {
		case ent.IsConstraintError(err):
			return problem(http.StatusConflict, "conflict", "A backlog rule with this name already exists.")
		case ent.IsNotFound(err):
			return problem(http.StatusPreconditionFailed, "precondition_failed", "The backlog rule changed. Reload it and try again.")
		case err != nil:
			return err
		}
		if err := app.backlogRuleChanged(ctx, tx, row); err != nil {
			return err
		}
		body = backlogRuleBody(row)
		return backlogAudit(ctx, tx, audit, row, "updated")
	})
	return body, err
}

// DeleteBacklogRule deletes a rule with its schedule and drops its queued
// intents.
func (app *App) DeleteBacklogRule(ctx context.Context, id int64, ifMatch string) error {
	return app.transact(ctx, func(tx *store.Tx, audit *auditLog) error {
		row, err := tx.Catalog.BacklogRule.Get(ctx, id)
		if err != nil {
			return notFound(err, "Backlog rule not found.")
		}
		if ifMatch != httpapi.NamingETag(int(row.Version)) {
			return problem(http.StatusPreconditionFailed, "precondition_failed", "If-Match does not match the current backlog rule version.")
		}
		now := app.clock()
		if err := tx.Catalog.SearchIntent.Update().Where(searchintent.RuleIDEQ(id), searchintent.StateEQ(searchintent.StateQueued)).
			SetState(searchintent.StateDropped).ClearDedupeKey().SetFinishedAt(now).
			SetOutcome(&model.SearchOutcome{Result: "dropped", Reason: "rule_deleted"}).Exec(ctx); err != nil {
			return err
		}
		if err := app.backlogRuleDeleted(ctx, tx, row); err != nil {
			return err
		}
		if err := tx.Catalog.BacklogRule.DeleteOneID(id).Exec(ctx); err != nil {
			return err
		}
		return backlogAudit(ctx, tx, audit, row, "deleted")
	})
}

func backlogAudit(ctx context.Context, tx *store.Tx, audit *auditLog, row *ent.BacklogRule, action string) error {
	return profileChanged(ctx, tx, audit, "backlog_rule", row.ID, row.Name, action)
}

// PreviewBacklogRule builds an unsaved rule's candidate set with the
// scheduler's evaluator (DLD-114).
func (app *App) PreviewBacklogRule(ctx context.Context, in gen.BacklogRuleInput, limit int) (gen.BacklogPreview, error) {
	ctx, cancel := callContext(ctx)
	defer cancel()
	client := app.store.Catalog
	spec, err := app.backlogSpec(ctx, client, in)
	if err != nil {
		return gen.BacklogPreview{}, err
	}
	now := app.clock()
	rule := backlog.Rule{Reasons: spec.reasons, Filter: spec.filter, PostReleaseGrace: secondsDuration(spec.grace), CycleStartedAt: now}
	if spec.mediaKind != nil {
		rule.MediaKind = string(*spec.mediaKind)
	}
	if spec.slot != nil {
		rule.SlotDefinitionID = *spec.slot
	}
	set, err := backlog.Candidates(ctx, client, app.wantedQueries(client), rule, now)
	if err != nil {
		return gen.BacklogPreview{}, err
	}
	body := gen.BacklogPreview{Candidates: []gen.BacklogCandidate{}, Total: len(set.Candidates)}
	ex := set.Excluded
	body.Excluded.Wanted, body.Excluded.Reason, body.Excluded.InFlight = ex.TotalWanted, ex.Reason, ex.InFlight
	body.Excluded.Grace, body.Excluded.Recurrence, body.Excluded.Filter = ex.Grace, ex.Recurrence, ex.Filter
	for _, c := range set.Candidates {
		if c.Eligible {
			body.Eligible++
		}
		if len(body.Candidates) < limit {
			body.Candidates = append(body.Candidates, gen.BacklogCandidate{Item: wantedItemBody(c.Row), LastSearchedAt: c.LastSearchedAt,
				Eligible: c.Eligible})
		}
	}
	return body, nil
}

func secondsDuration(s int) time.Duration { return time.Duration(s) * time.Second }

// backlogRuleChanged keeps a rule's schedule in step with it. The backlog
// scheduler registers its job kind in the next change; until then rules are
// stored and previewed only.
func (app *App) backlogRuleChanged(context.Context, *store.Tx, *ent.BacklogRule) error { return nil }

// backlogRuleDeleted removes a rule's schedule.
func (app *App) backlogRuleDeleted(context.Context, *store.Tx, *ent.BacklogRule) error { return nil }
