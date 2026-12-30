package app

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/oapi-codegen/nullable"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/seeding"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/seedingrule"
)

// Seeding rules (05-downloads §14, DLD-097–DLD-101): stored rows, their
// settings API and their conversion to internal/domain/downloads/seeding.Rule.

var seedingRuleID = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

func loadSeedingRules(ctx context.Context, client *ent.Client) ([]seeding.Rule, error) {
	rows, err := client.SeedingRule.Query().Order(ent.Asc(seedingrule.FieldPosition), ent.Asc(seedingrule.FieldID)).All(ctx)
	if err != nil {
		return nil, err
	}
	rules := make([]seeding.Rule, 0, len(rows))
	for _, row := range rows {
		rule := seeding.Rule{ID: row.ID, Name: row.Name, Enabled: row.Enabled, Priority: row.Priority, MaxRatio: row.MaxRatio,
			MinSeedSeconds: row.MinSeedSeconds, MaxSeedSeconds: row.MaxSeedSeconds, MaxInactiveSeconds: row.MaxInactiveSeconds,
			UnlinkedMode: string(row.UnlinkedMode), WhenUnlinked: string(row.WhenUnlinked), MinSeeders: row.MinSeeders,
			UnregisteredAfter: row.UnregisteredAfterSeconds, Action: string(row.Action)}
		if len(row.Scope) > 0 {
			if err := json.Unmarshal(row.Scope, &rule.Scope); err != nil {
				return nil, err
			}
		}
		rules = append(rules, rule)
	}
	return rules, nil
}

func seedingRuleToGen(rule seeding.Rule) gen.SeedingRule {
	out := gen.SeedingRule{Id: rule.ID, Name: rule.Name, Enabled: rule.Enabled, Priority: rule.Priority,
		MinSeedSeconds: rule.MinSeedSeconds, UnlinkedMode: rule.UnlinkedMode,
		WhenUnlinked: rule.WhenUnlinked, UnregisteredAfterSeconds: rule.UnregisteredAfter,
		Action: gen.SeedingRuleAction(rule.Action), MaxRatio: nullable.NewNullNullable[float64](),
		MaxSeedSeconds: nullable.NewNullNullable[int64](), MaxInactiveSeconds: nullable.NewNullNullable[int64](),
		MinSeeders: nullable.NewNullNullable[int64]()}
	if rule.MaxRatio != nil {
		out.MaxRatio = nullable.NewNullableWithValue(*rule.MaxRatio)
	}
	if rule.MaxSeedSeconds != nil {
		out.MaxSeedSeconds = nullable.NewNullableWithValue(*rule.MaxSeedSeconds)
	}
	if rule.MaxInactiveSeconds != nil {
		out.MaxInactiveSeconds = nullable.NewNullableWithValue(*rule.MaxInactiveSeconds)
	}
	if rule.MinSeeders != nil {
		out.MinSeeders = nullable.NewNullableWithValue(*rule.MinSeeders)
	}
	scope := rule.Scope
	if len(scope.IndexerIDs) > 0 {
		out.Scope.IndexerIds = &scope.IndexerIDs
	}
	if len(scope.ClientIDs) > 0 {
		out.Scope.ClientIds = &scope.ClientIDs
	}
	if scope.Privacy != "" {
		privacy := gen.SeedingRuleScopePrivacy(scope.Privacy)
		out.Scope.Privacy = &privacy
	}
	if len(scope.MediaKinds) > 0 {
		out.Scope.MediaKinds = &scope.MediaKinds
	}
	if len(scope.Phases) > 0 {
		phases := make([]gen.SeedingRuleScopePhases, 0, len(scope.Phases))
		for _, phase := range scope.Phases {
			phases = append(phases, gen.SeedingRuleScopePhases(phase))
		}
		out.Scope.Phases = &phases
	}
	return out
}

func nullableValue[T any](value nullable.Nullable[T]) *T {
	if !value.IsSpecified() || value.IsNull() {
		return nil
	}
	v := value.MustGet()
	return &v
}

func seedingRuleFromGen(in gen.SeedingRule) (seeding.Rule, error) {
	invalid := func(detail string) (seeding.Rule, error) {
		return seeding.Rule{}, problem(http.StatusUnprocessableEntity, "validation_failed", detail)
	}
	rule := seeding.Rule{ID: in.Id, Name: strings.TrimSpace(in.Name), Enabled: in.Enabled, Priority: in.Priority,
		MaxRatio: nullableValue(in.MaxRatio), MinSeedSeconds: in.MinSeedSeconds, MaxSeedSeconds: nullableValue(in.MaxSeedSeconds),
		MaxInactiveSeconds: nullableValue(in.MaxInactiveSeconds), UnlinkedMode: in.UnlinkedMode,
		WhenUnlinked: in.WhenUnlinked, MinSeeders: nullableValue(in.MinSeeders), UnregisteredAfter: in.UnregisteredAfterSeconds,
		Action: string(in.Action)}
	switch {
	case !seedingRuleID.MatchString(rule.ID) || len(rule.ID) > 64:
		return invalid("Rule ids are lower-case letters, digits, '-' and '_'")
	case rule.Name == "":
		return invalid("Each rule needs a name")
	case !seeding.ValidAction(rule.Action) || !seeding.ValidUnlinkedMode(rule.UnlinkedMode) || !seeding.ValidWhenUnlinked(rule.WhenUnlinked):
		return invalid("Unknown action, unlinkedMode or whenUnlinked")
	case rule.MinSeedSeconds < 0 || rule.UnregisteredAfter < 1 || (rule.MaxRatio != nil && *rule.MaxRatio < 0) ||
		(rule.MaxSeedSeconds != nil && *rule.MaxSeedSeconds < 0) || (rule.MaxInactiveSeconds != nil && *rule.MaxInactiveSeconds < 0) ||
		(rule.MinSeeders != nil && *rule.MinSeeders < 0):
		return invalid("Thresholds must not be negative, and unregisteredAfterSeconds must be positive")
	}
	if in.Scope.IndexerIds != nil {
		rule.Scope.IndexerIDs = *in.Scope.IndexerIds
	}
	if in.Scope.ClientIds != nil {
		rule.Scope.ClientIDs = *in.Scope.ClientIds
	}
	if in.Scope.Privacy != nil && *in.Scope.Privacy != gen.SeedingRuleScopePrivacyAny {
		rule.Scope.Privacy = string(*in.Scope.Privacy)
	}
	if in.Scope.MediaKinds != nil {
		rule.Scope.MediaKinds = *in.Scope.MediaKinds
	}
	if in.Scope.Phases != nil {
		for _, phase := range *in.Scope.Phases {
			rule.Scope.Phases = append(rule.Scope.Phases, string(phase))
		}
	}
	return rule, nil
}

// GetSeedingRules serves GET /settings/seeding-rules.
func (app *App) GetSeedingRules(ctx context.Context) (gen.SeedingRules, error) {
	rules, err := loadSeedingRules(ctx, app.store.Catalog)
	if err != nil {
		return gen.SeedingRules{}, err
	}
	out := gen.SeedingRules{Items: make([]gen.SeedingRule, 0, len(rules))}
	for _, rule := range rules {
		out.Items = append(out.Items, seedingRuleToGen(rule))
	}
	return out, nil
}

// ReplaceSeedingRules serves PUT /settings/seeding-rules.
func (app *App) ReplaceSeedingRules(ctx context.Context, input gen.SeedingRules) (gen.SeedingRules, error) {
	rules := make([]seeding.Rule, 0, len(input.Items))
	seen := map[string]bool{}
	for _, item := range input.Items {
		rule, err := seedingRuleFromGen(item)
		if err != nil {
			return gen.SeedingRules{}, err
		}
		if seen[rule.ID] {
			return gen.SeedingRules{}, problem(http.StatusUnprocessableEntity, "validation_failed", "Rule ids must be unique")
		}
		seen[rule.ID] = true
		rules = append(rules, rule)
	}
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		if _, err := tx.Catalog.SeedingRule.Delete().Exec(ctx); err != nil {
			return err
		}
		for position, rule := range rules {
			scope, err := json.Marshal(rule.Scope)
			if err != nil {
				return err
			}
			if err := tx.Catalog.SeedingRule.Create().SetID(rule.ID).SetName(rule.Name).SetEnabled(rule.Enabled).
				SetPriority(rule.Priority).SetScope(scope).SetNillableMaxRatio(rule.MaxRatio).SetMinSeedSeconds(rule.MinSeedSeconds).
				SetNillableMaxSeedSeconds(rule.MaxSeedSeconds).SetNillableMaxInactiveSeconds(rule.MaxInactiveSeconds).
				SetUnlinkedMode(seedingrule.UnlinkedMode(rule.UnlinkedMode)).SetWhenUnlinked(seedingrule.WhenUnlinked(rule.WhenUnlinked)).
				SetNillableMinSeeders(rule.MinSeeders).SetUnregisteredAfterSeconds(rule.UnregisteredAfter).
				SetAction(seedingrule.Action(rule.Action)).SetPosition(position).Exec(ctx); err != nil {
				return err
			}
		}
		return outboundSettingsChange(audit, "seeding_rules", "updated", "seeding_rules")
	})
	if err != nil {
		return gen.SeedingRules{}, err
	}
	return app.GetSeedingRules(ctx)
}
