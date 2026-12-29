package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/oapi-codegen/nullable"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/policy"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadpolicy"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadpolicysettings"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/filecontentpolicy"
)

// Download policy settings (05-downloads §8, §9): the DownloadPolicy rows,
// the global simulate switch and the per-kind FileContentPolicy rows are
// stored in the shared catalog, so every node evaluates the same policies.

const downloadPolicySettingsID = "global"

// contentPolicyKinds are the media kinds with a file-content policy in P1.
var contentPolicyKinds = []string{"movie", "tv"}

// loadDownloadPolicies reads every policy in evaluation order and the
// global simulate switch. A stored row that no longer decodes is skipped
// rather than applied with a zero scope.
func loadDownloadPolicies(ctx context.Context, catalog *ent.Client) ([]policy.Policy, bool, error) {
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
	settings, err := catalog.DownloadPolicySettings.Get(ctx, downloadPolicySettingsID)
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

func policyToGen(p policy.Policy) gen.DownloadPolicy {
	out := gen.DownloadPolicy{Id: p.ID, Name: p.Name, Enabled: p.Enabled, Priority: p.Priority,
		Condition: gen.DownloadPolicyCondition(p.Condition), AfterSeconds: p.AfterSeconds, Action: gen.DownloadPolicyAction(p.Action), Simulate: p.Simulate}
	scope := gen.DownloadPolicyScope{CompletionMin: p.Scope.CompletionMin, CompletionMax: p.Scope.CompletionMax, MinSize: p.Scope.MinSize, MaxSize: p.Scope.MaxSize}
	if p.Scope.Blackhole {
		scope.Blackhole = valuePtr(true)
	}
	if p.Scope.Privacy != "" {
		privacy := gen.DownloadPolicyScopePrivacy(p.Scope.Privacy)
		scope.Privacy = &privacy
	}
	if len(p.Scope.Protocols) > 0 {
		values := make([]gen.DownloadPolicyScopeProtocols, 0, len(p.Scope.Protocols))
		for _, v := range p.Scope.Protocols {
			values = append(values, gen.DownloadPolicyScopeProtocols(v))
		}
		scope.Protocols = &values
	}
	if len(p.Scope.ClientIDs) > 0 {
		values := make([]gen.DownloadPolicyScopeClientIds, 0, len(p.Scope.ClientIDs))
		for _, v := range p.Scope.ClientIDs {
			values = append(values, gen.DownloadPolicyScopeClientIds(v))
		}
		scope.ClientIds = &values
	}
	if len(p.Scope.MediaKinds) > 0 {
		values := make([]gen.DownloadPolicyScopeMediaKinds, 0, len(p.Scope.MediaKinds))
		for _, v := range p.Scope.MediaKinds {
			values = append(values, gen.DownloadPolicyScopeMediaKinds(v))
		}
		scope.MediaKinds = &values
	}
	if len(p.Scope.IndexerIDs) > 0 {
		scope.IndexerIds = valuePtr(slices.Clone(p.Scope.IndexerIDs))
	}
	if len(p.Scope.Tags) > 0 {
		scope.Tags = valuePtr(slices.Clone(p.Scope.Tags))
	}
	out.Scope = &scope
	params := gen.DownloadPolicyParams{}
	if p.Params.MinProgressBytes > 0 {
		params.MinProgressBytes = valuePtr(p.Params.MinProgressBytes)
	}
	if p.Params.MinSpeed > 0 {
		params.MinSpeed = valuePtr(p.Params.MinSpeed)
	}
	if p.Params.WindowSeconds > 0 {
		params.WindowSeconds = valuePtr(p.Params.WindowSeconds)
	}
	if p.Params.MaxETA > 0 {
		params.MaxEta = valuePtr(p.Params.MaxETA)
	}
	if p.Params.IgnoreWhenAltSpeed {
		params.IgnoreWhenAltSpeed = valuePtr(true)
	}
	if p.Params.ReasonClass != "" {
		reason := gen.DownloadPolicyParamsReasonClass(p.Params.ReasonClass)
		params.ReasonClass = &reason
	}
	out.Params = &params
	action := gen.DownloadPolicyActionParams{}
	if p.ActionParams.Blocklist {
		action.Blocklist = valuePtr(true)
	}
	if p.ActionParams.Search {
		action.Search = valuePtr(true)
	}
	if p.ActionParams.ClientDisposition != "" {
		disposition := gen.DownloadPolicyActionParamsClientDisposition(p.ActionParams.ClientDisposition)
		action.ClientDisposition = &disposition
	}
	if p.ActionParams.Label != "" {
		action.Label = valuePtr(p.ActionParams.Label)
	}
	out.ActionParams = &action
	return out
}

func policyFromGen(in gen.DownloadPolicy) policy.Policy {
	p := policy.Policy{ID: in.Id, Name: in.Name, Enabled: in.Enabled, Priority: in.Priority,
		Condition: policy.Condition(in.Condition), AfterSeconds: in.AfterSeconds, Action: policy.Action(in.Action), Simulate: in.Simulate}
	if s := in.Scope; s != nil {
		p.Scope = policy.Scope{CompletionMin: s.CompletionMin, CompletionMax: s.CompletionMax, MinSize: s.MinSize, MaxSize: s.MaxSize,
			Blackhole: valueOf(s.Blackhole)}
		if s.Privacy != nil {
			p.Scope.Privacy = policy.Privacy(*s.Privacy)
		}
		for _, v := range valueOf(s.Protocols) {
			p.Scope.Protocols = append(p.Scope.Protocols, dlclient.Protocol(v))
		}
		for _, v := range valueOf(s.ClientIds) {
			p.Scope.ClientIDs = append(p.Scope.ClientIDs, string(v))
		}
		for _, v := range valueOf(s.MediaKinds) {
			p.Scope.MediaKinds = append(p.Scope.MediaKinds, string(v))
		}
		p.Scope.IndexerIDs = slices.Clone(valueOf(s.IndexerIds))
		p.Scope.Tags = slices.Clone(valueOf(s.Tags))
	}
	if v := in.Params; v != nil {
		p.Params = policy.Params{MinProgressBytes: valueOf(v.MinProgressBytes), MinSpeed: valueOf(v.MinSpeed),
			WindowSeconds: valueOf(v.WindowSeconds), MaxETA: valueOf(v.MaxEta), IgnoreWhenAltSpeed: valueOf(v.IgnoreWhenAltSpeed)}
		if v.ReasonClass != nil {
			p.Params.ReasonClass = string(*v.ReasonClass)
		}
	}
	if v := in.ActionParams; v != nil {
		p.ActionParams = policy.ActionParams{Blocklist: valueOf(v.Blocklist), Search: valueOf(v.Search), Label: valueOf(v.Label)}
		if v.ClientDisposition != nil {
			p.ActionParams.ClientDisposition = policy.Disposition(*v.ClientDisposition)
		}
	}
	return p
}

// validatePolicy checks what the schema cannot: cross-field rules.
func validatePolicy(p policy.Policy) string {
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

func encodeJSON(value any) (json.RawMessage, error) {
	return json.Marshal(value)
}

// GetDownloadPolicies serves GET /settings/download-policies.
func (app *App) GetDownloadPolicies(ctx context.Context) (gen.DownloadPolicies, error) {
	policies, simulate, err := loadDownloadPolicies(ctx, app.store.Catalog)
	if err != nil {
		return gen.DownloadPolicies{}, err
	}
	out := gen.DownloadPolicies{Simulate: simulate, Items: make([]gen.DownloadPolicy, 0, len(policies))}
	for _, p := range policies {
		out.Items = append(out.Items, policyToGen(p))
	}
	return out, nil
}

// ReplaceDownloadPolicies serves PUT /settings/download-policies.
func (app *App) ReplaceDownloadPolicies(ctx context.Context, input gen.DownloadPolicies) (gen.DownloadPolicies, error) {
	policies := make([]policy.Policy, 0, len(input.Items))
	seen := map[string]bool{}
	for _, item := range input.Items {
		p := policyFromGen(item)
		if seen[p.ID] {
			return gen.DownloadPolicies{}, problem(http.StatusUnprocessableEntity, "validation_failed", fmt.Sprintf("Policy id %q appears more than once.", p.ID))
		}
		seen[p.ID] = true
		if reason := validatePolicy(p); reason != "" {
			return gen.DownloadPolicies{}, problem(http.StatusUnprocessableEntity, "validation_failed", fmt.Sprintf("%s: %s", p.Name, reason))
		}
		policies = append(policies, p)
	}
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		if _, err := tx.Catalog.DownloadPolicy.Delete().Exec(ctx); err != nil {
			return err
		}
		for position, p := range policies {
			scope, err := encodeJSON(p.Scope)
			if err != nil {
				return err
			}
			params, err := encodeJSON(p.Params)
			if err != nil {
				return err
			}
			action, err := encodeJSON(p.ActionParams)
			if err != nil {
				return err
			}
			if err := tx.Catalog.DownloadPolicy.Create().SetID(p.ID).SetName(p.Name).SetEnabled(p.Enabled).SetPriority(p.Priority).
				SetCondition(downloadpolicy.Condition(p.Condition)).SetScope(scope).SetAfterSeconds(p.AfterSeconds).SetParams(params).
				SetAction(downloadpolicy.Action(p.Action)).SetActionParams(action).SetSimulate(p.Simulate).SetPosition(position).Exec(ctx); err != nil {
				return err
			}
		}
		if _, err := tx.Catalog.DownloadPolicySettings.Delete().Where(downloadpolicysettings.IDEQ(downloadPolicySettingsID)).Exec(ctx); err != nil {
			return err
		}
		if err := tx.Catalog.DownloadPolicySettings.Create().SetID(downloadPolicySettingsID).SetSimulate(input.Simulate).Exec(ctx); err != nil {
			return err
		}
		return outboundSettingsChange(audit, "download_policies", "updated", downloadPolicySettingsID)
	})
	if err != nil {
		return gen.DownloadPolicies{}, err
	}
	return app.GetDownloadPolicies(ctx)
}

// loadContentPolicy reads the file-content policy of a media kind, or the
// default denylist when none is stored.
func loadContentPolicy(ctx context.Context, catalog *ent.Client, kind string) (policy.ContentPolicy, error) {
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

// GetFileContentPolicies serves GET /settings/file-content-policies.
func (app *App) GetFileContentPolicies(ctx context.Context) (gen.FileContentPolicies, error) {
	out := gen.FileContentPolicies{Items: make([]gen.FileContentPolicy, 0, len(contentPolicyKinds))}
	rows, err := app.store.Catalog.FileContentPolicy.Query().Order(filecontentpolicy.ByID()).All(ctx)
	if err != nil {
		return out, err
	}
	stored := map[string]*ent.FileContentPolicy{}
	for _, row := range rows {
		stored[row.ID] = row
	}
	for _, kind := range contentPolicyKinds {
		item := gen.FileContentPolicy{MediaKind: gen.FileContentPolicyMediaKind(kind), Mode: gen.ContentDenylist,
			Rules: slices.Clone(policy.DefaultContentRules), OnBlocked: gen.ContentSkipFiles, RefreshSeconds: valuePtr(int64(0))}
		if row := stored[kind]; row != nil {
			item.Mode, item.Rules = gen.FileContentPolicyMode(row.Mode), slices.Clone(row.Rules)
			item.OnBlocked, item.PushToClient = gen.FileContentPolicyOnBlocked(row.OnBlocked), row.PushToClient
			item.RefreshSeconds = valuePtr(row.RefreshSeconds)
			if row.SourceURL != nil {
				item.SourceUrl = nullable.NewNullableWithValue(*row.SourceURL)
			}
		}
		if item.Rules == nil {
			item.Rules = []string{}
		}
		out.Items = append(out.Items, item)
	}
	return out, nil
}

// ReplaceFileContentPolicies serves PUT /settings/file-content-policies.
func (app *App) ReplaceFileContentPolicies(ctx context.Context, input gen.FileContentPolicies) (gen.FileContentPolicies, error) {
	seen := map[string]bool{}
	for _, item := range input.Items {
		kind := string(item.MediaKind)
		if !slices.Contains(contentPolicyKinds, kind) || seen[kind] {
			return gen.FileContentPolicies{}, problem(http.StatusUnprocessableEntity, "validation_failed", "List each media kind at most once.")
		}
		seen[kind] = true
		if _, err := policy.Compile(item.Rules); err != nil {
			return gen.FileContentPolicies{}, problem(http.StatusUnprocessableEntity, "validation_failed", fmt.Sprintf("%s: %v", kind, err))
		}
	}
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		for _, item := range input.Items {
			create := tx.Catalog.FileContentPolicy.Create().SetID(string(item.MediaKind)).SetMode(filecontentpolicy.Mode(item.Mode)).
				SetRules(item.Rules).SetOnBlocked(filecontentpolicy.OnBlocked(item.OnBlocked)).SetPushToClient(item.PushToClient).
				SetRefreshSeconds(valueOf(item.RefreshSeconds))
			if source, err := item.SourceUrl.Get(); err == nil && source != "" {
				create.SetSourceURL(source)
			}
			// Replace the row so that a cleared source URL is cleared.
			if _, err := tx.Catalog.FileContentPolicy.Delete().Where(filecontentpolicy.IDEQ(string(item.MediaKind))).Exec(ctx); err != nil {
				return err
			}
			if err := create.Exec(ctx); err != nil {
				return err
			}
		}
		return outboundSettingsChange(audit, "file_content_policies", "updated", "file_content_policies")
	})
	if err != nil {
		return gen.FileContentPolicies{}, err
	}
	return app.GetFileContentPolicies(ctx)
}

// ListDownloadEvents serves GET /downloads/{id}/events.
func (app *App) ListDownloadEvents(ctx context.Context, id string) (gen.DownloadEvents, error) {
	exists, err := app.store.Catalog.Download.Query().Where(download.IDEQ(id)).Exist(ctx)
	if err != nil {
		return gen.DownloadEvents{}, err
	}
	if !exists {
		return gen.DownloadEvents{}, problem(http.StatusNotFound, "not_found", "Download not found")
	}
	rows, err := app.store.Catalog.DownloadEvent.Query().Where(downloadevent.DownloadIDEQ(id)).
		Order(ent.Desc(downloadevent.FieldAt), ent.Desc(downloadevent.FieldID)).Limit(200).All(ctx)
	if err != nil {
		return gen.DownloadEvents{}, err
	}
	out := gen.DownloadEvents{Items: make([]gen.DownloadEvent, 0, len(rows))}
	for _, row := range rows {
		event := gen.DownloadEvent{Id: row.ID, At: row.At.UTC(), Type: row.Type, Actor: gen.DownloadEventActor(row.Actor),
			Reason: row.Reason, Detail: row.Detail}
		if len(row.Data) > 0 {
			var data map[string]any
			if json.Unmarshal(row.Data, &data) == nil && data != nil {
				event.Data = &data
			}
		}
		out.Items = append(out.Items, event)
	}
	return out, nil
}

func valuePtr[T any](v T) *T { return &v }

// syncStallPolicies applies the torrent client's legacy stall settings to
// the default no-progress policies, which now carry those thresholds
// (DLD-059). A user who deleted a default policy keeps it deleted.
func syncStallPolicies(ctx context.Context, tx *store.Tx, public, private int64) error {
	for id, seconds := range map[string]int64{policy.DefaultStallPublicID: public, policy.DefaultStallPrivateID: private} {
		if _, err := tx.Catalog.DownloadPolicy.Update().Where(downloadpolicy.IDEQ(id)).SetAfterSeconds(seconds).Save(ctx); err != nil {
			return err
		}
	}
	return nil
}
