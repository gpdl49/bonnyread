package downloads

import (
	"context"
	"encoding/json"
	"regexp"

	"github.com/gpdl49/bonnyread/internal/platform/store"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/seeding"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/seedingrule"
)

// Seeding rules (05-downloads §14, DLD-097–DLD-101): stored rows, their
// settings API and their conversion to internal/domain/downloads/seeding.Rule.

var seedingRuleID = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

func LoadSeedingRules(ctx context.Context, client *ent.Client) ([]seeding.Rule, error) {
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

func ReplaceSeedingRules(ctx context.Context, tx *store.Tx, rules []seeding.Rule) error {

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
	return nil
}
