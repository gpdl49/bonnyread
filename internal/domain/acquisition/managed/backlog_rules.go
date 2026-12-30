package managed

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/backlog"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/backlogrule"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/searchintent"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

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

func (app *Service) backlogSpec(ctx context.Context, client *ent.Client, in BacklogRuleInput) (backlogRuleSpec, error) {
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
		spec.filter = &model.FilterNode{}
		if err := json.Unmarshal(in.Filter, spec.filter); err != nil {
			return spec, backlogInvalid("filter is not a filter node.")
		}
		if err := backlog.Validate(spec.filter); err != nil {
			return spec, err
		}
	}
	return spec, nil
}

// ListBacklogRules lists every backlog rule by id.
func (app *Service) ListBacklogRules(ctx context.Context) ([]*ent.BacklogRule, error) {
	return app.store.Catalog.BacklogRule.Query().Order(ent.Asc(backlogrule.FieldID)).All(ctx)
}

// GetBacklogRule reads one rule.
func (app *Service) GetBacklogRule(ctx context.Context, id int64) (*ent.BacklogRule, error) {
	row, err := app.store.Catalog.BacklogRule.Get(ctx, id)
	if err != nil {
		return nil, notFound(err, "Backlog rule not found.")
	}
	return row, nil
}

// CreateBacklogRule stores a rule and its schedule.
func (app *Service) CreateBacklogRule(ctx context.Context, in BacklogRuleInput) (*ent.BacklogRule, error) {
	var body *ent.BacklogRule
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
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
		body = row
		return app.backlogAudit(ctx, tx, audit, row, "created")
	})
	return body, err
}

// ReplaceBacklogRule replaces a rule's settings, keeping its cycle.
func (app *Service) ReplaceBacklogRule(ctx context.Context, id int64, ifMatch string, in BacklogRuleInput) (*ent.BacklogRule, error) {
	var body *ent.BacklogRule
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := tx.Catalog.BacklogRule.Get(ctx, id)
		if err != nil {
			return notFound(err, "Backlog rule not found.")
		}
		if ifMatch != versionTag(int(row.Version)) {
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
		body = row
		return app.backlogAudit(ctx, tx, audit, row, "updated")
	})
	return body, err
}

// DeleteBacklogRule deletes a rule with its schedule and drops its queued
// intents.
func (app *Service) DeleteBacklogRule(ctx context.Context, id int64, ifMatch string) error {
	return app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := tx.Catalog.BacklogRule.Get(ctx, id)
		if err != nil {
			return notFound(err, "Backlog rule not found.")
		}
		if ifMatch != versionTag(int(row.Version)) {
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
		return app.backlogAudit(ctx, tx, audit, row, "deleted")
	})
}

func (app *Service) backlogAudit(ctx context.Context, tx *store.Tx, audit *identity.AuditSink, row *ent.BacklogRule, action string) error {
	return app.backlogChanged(ctx, tx, audit, row.ID, row.Name, action)
}

// PreviewBacklogRule builds an unsaved rule's candidate set with the
// scheduler's evaluator (DLD-114).
func (app *Service) PreviewBacklogRule(ctx context.Context, in BacklogRuleInput, limit int) (BacklogPreview, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	client := app.store.Catalog
	spec, err := app.backlogSpec(ctx, client, in)
	if err != nil {
		return BacklogPreview{}, err
	}
	now := app.clock()
	rule := backlog.Rule{Reasons: spec.reasons, Filter: spec.filter, PostReleaseGrace: secondsDuration(spec.grace), CycleStartedAt: now}
	if spec.mediaKind != nil {
		rule.MediaKind = string(*spec.mediaKind)
	}
	if spec.slot != nil {
		rule.SlotDefinitionID = *spec.slot
	}
	set, err := app.backlogCandidates(ctx, client, rule, now)
	if err != nil {
		return BacklogPreview{}, err
	}
	body := BacklogPreview{Excluded: set.Excluded, Total: len(set.Candidates)}
	for _, c := range set.Candidates {
		if c.Eligible {
			body.Eligible++
		}
		if len(body.Candidates) < limit {
			body.Candidates = append(body.Candidates, c)
		}
	}
	return body, nil
}

func secondsDuration(s int) time.Duration { return time.Duration(s) * time.Second }

type BacklogRuleInput struct {
	Name                                                                                string
	Enabled                                                                             *bool
	Reasons                                                                             *[]string
	Filter                                                                              json.RawMessage
	MediaKind, Selector, Slot                                                           *string
	Batch, IntervalSeconds, MinCycleSeconds, PostReleaseGraceSeconds, ActiveDownloadCap *int
}

type BacklogPreview struct {
	Candidates      []backlog.Candidate
	Excluded        backlog.Exclusion
	Total, Eligible int
}
