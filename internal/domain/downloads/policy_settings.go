package downloads

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent/filecontentpolicy"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/policy"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadpolicy"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadpolicysettings"
)

const PolicySettingsID = "global"

// loadDownloadPolicies reads every policy in evaluation order and the
// global simulate switch. A stored row that no longer decodes is skipped
// rather than applied with a zero scope.
func LoadPolicies(ctx context.Context, catalog *ent.Client) ([]policy.Policy, bool, error) {
	rows, err := catalog.DownloadPolicy.Query().Order(downloadpolicy.ByPosition(), downloadpolicy.ByID()).All(ctx)
	if err != nil {
		return nil, false, err
	}
	out := make([]policy.Policy, 0, len(rows))
	for _, row := range rows {
		p, err := policyFromRow(row)
		if err != nil {
			continue
		}
		out = append(out, p)
	}
	settings, err := catalog.DownloadPolicySettings.Get(ctx, PolicySettingsID)
	if ent.IsNotFound(err) {
		return out, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return out, settings.Simulate, nil
}

func policyFromRow(row *ent.DownloadPolicy) (policy.Policy, error) {
	p := policy.Policy{ID: row.ID, Name: row.Name, Enabled: row.Enabled, Priority: row.Priority,
		Condition: policy.Condition(row.Condition), AfterSeconds: row.AfterSeconds, Action: policy.Action(row.Action), Simulate: row.Simulate}
	for _, part := range []struct {
		raw  json.RawMessage
		into any
	}{{row.Scope, &p.Scope}, {row.Params, &p.Params}, {row.ActionParams, &p.ActionParams}} {
		if len(part.raw) == 0 || string(part.raw) == "null" {
			continue
		}
		if err := json.Unmarshal(part.raw, part.into); err != nil {
			return policy.Policy{}, err
		}
	}
	return p, nil
}

// validatePolicy checks what the schema cannot: cross-field rules.
func ValidatePolicy(p policy.Policy) string {
	switch {
	case !slices.Contains(policy.Conditions, p.Condition) || !slices.Contains(policy.Actions, p.Action):
		return "Choose a known condition and action."
	case p.Scope.CompletionMin != nil && p.Scope.CompletionMax != nil && *p.Scope.CompletionMin >= *p.Scope.CompletionMax:
		return "The completion band's lower bound must be below its upper bound."
	case p.Scope.MinSize != nil && p.Scope.MaxSize != nil && *p.Scope.MinSize > *p.Scope.MaxSize:
		return "The minimum size must not exceed the maximum size."
	case p.Action == policy.Relabel && p.ActionParams.Label == "":
		return "A relabel policy needs a label."
	case p.Condition == policy.SlowSpeed && p.Enabled && p.Params.MinSpeed <= 0:
		return "An enabled slow_speed policy needs a minimum speed."
	case p.Condition == policy.SlowETA && p.Enabled && p.Params.MaxETA <= 0:
		return "An enabled slow_eta policy needs a maximum ETA."
	case p.AfterSeconds == 0 && p.Condition != policy.ImportBlocked && p.Condition != policy.ExtractFailed:
		return "Only import_blocked and extract_failed policies may fire at once."
	}
	return ""
}

// loadContentPolicy reads the file-content policy of a media kind, or the
// default denylist when none is stored.
func LoadContentPolicy(ctx context.Context, catalog *ent.Client, kind string) (policy.ContentPolicy, error) {
	row, err := catalog.FileContentPolicy.Get(ctx, kind)
	if ent.IsNotFound(err) {
		return policy.DefaultContentPolicies(kind)[0], nil
	}
	if err != nil {
		return policy.ContentPolicy{}, err
	}
	out := policy.ContentPolicy{MediaKind: row.ID, Mode: policy.ContentMode(row.Mode), Rules: row.Rules,
		OnBlocked: policy.OnBlocked(row.OnBlocked), PushToClient: row.PushToClient}
	if row.SourceURL != nil {
		out.SourceURL = *row.SourceURL
	}
	return out, nil
}

// syncStallPolicies applies the torrent client's legacy stall settings to
// the default no-progress policies, which now carry those thresholds
// (DLD-059). A user who deleted a default policy keeps it deleted.
func SyncStallPolicies(ctx context.Context, tx *store.Tx, public, private int64) error {
	for id, seconds := range map[string]int64{policy.DefaultStallPublicID: public, policy.DefaultStallPrivateID: private} {
		if _, err := tx.Catalog.DownloadPolicy.Update().Where(downloadpolicy.IDEQ(id)).SetAfterSeconds(seconds).Save(ctx); err != nil {
			return err
		}
	}
	return nil
}

func ReplacePolicies(ctx context.Context, tx *store.Tx, policies []policy.Policy, simulate bool) error {

	if _, err := tx.Catalog.DownloadPolicy.Delete().Exec(ctx); err != nil {
		return err
	}
	for position, p := range policies {
		scope, err := json.Marshal(p.Scope)
		if err != nil {
			return err
		}
		params, err := json.Marshal(p.Params)
		if err != nil {
			return err
		}
		action, err := json.Marshal(p.ActionParams)
		if err != nil {
			return err
		}
		if err := tx.Catalog.DownloadPolicy.Create().SetID(p.ID).SetName(p.Name).SetEnabled(p.Enabled).SetPriority(p.Priority).
			SetCondition(downloadpolicy.Condition(p.Condition)).SetScope(scope).SetAfterSeconds(p.AfterSeconds).SetParams(params).
			SetAction(downloadpolicy.Action(p.Action)).SetActionParams(action).SetSimulate(p.Simulate).SetPosition(position).Exec(ctx); err != nil {
			return err
		}
	}
	if _, err := tx.Catalog.DownloadPolicySettings.Delete().Where(downloadpolicysettings.IDEQ(PolicySettingsID)).Exec(ctx); err != nil {
		return err
	}
	if err := tx.Catalog.DownloadPolicySettings.Create().SetID(PolicySettingsID).SetSimulate(simulate).Exec(ctx); err != nil {
		return err
	}
	return nil
}

type FileContentSettings struct {
	MediaKind      string
	Mode           string
	Rules          []string
	OnBlocked      string
	PushToClient   bool
	SourceURL      string
	RefreshSeconds int64
}

func ReplaceFileContentPolicies(ctx context.Context, tx *store.Tx, items []FileContentSettings) error {

	for _, item := range items {
		create := tx.Catalog.FileContentPolicy.Create().SetID(item.MediaKind).SetMode(filecontentpolicy.Mode(item.Mode)).
			SetRules(item.Rules).SetOnBlocked(filecontentpolicy.OnBlocked(item.OnBlocked)).SetPushToClient(item.PushToClient).
			SetRefreshSeconds(item.RefreshSeconds)
		if item.SourceURL != "" {
			create.SetSourceURL(item.SourceURL)
		}
		// Replace the row so that a cleared source URL is cleared.
		if _, err := tx.Catalog.FileContentPolicy.Delete().Where(filecontentpolicy.IDEQ(item.MediaKind)).Exec(ctx); err != nil {
			return err
		}
		if err := create.Exec(ctx); err != nil {
			return err
		}
	}
	return nil
}
