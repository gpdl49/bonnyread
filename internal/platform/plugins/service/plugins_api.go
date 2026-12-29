package app

import (
	"context"
	"errors"
	"io"
	"math"
	"net/http"

	"github.com/google/uuid"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/plugins/approval"
	"github.com/gpdl49/bonnyread/internal/platform/plugins/bundle"
	"github.com/gpdl49/bonnyread/internal/platform/plugins/registry"
	"github.com/gpdl49/bonnyread/internal/platform/plugins/trust"
)

var _ httpapi.PluginBackend = (*App)(nil)

func (app *App) pluginRegistry() (*registry.Registry, error) {
	if app.plugins == nil {
		return nil, problem(http.StatusServiceUnavailable, "provider_unavailable", "The plug-in host is not running.")
	}
	return app.plugins.registry, nil
}

// pluginProblem maps registry and trust errors to API problems.
func pluginProblem(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, registry.ErrNotFound):
		return problem(http.StatusNotFound, "not_found", "Plug-in not found.")
	case errors.Is(err, registry.ErrDuplicate):
		return problem(http.StatusConflict, "conflict", "This plug-in version is already installed.")
	case errors.Is(err, registry.ErrTrustKey):
		return problem(http.StatusConflict, "conflict", "This trust key is already present.")
	case errors.Is(err, registry.ErrNotApproved):
		return problem(http.StatusConflict, "conflict", "Approve this version before enabling it.")
	case errors.Is(err, registry.ErrBuiltin):
		return problem(http.StatusConflict, "conflict", "First-party plug-ins cannot be deleted.")
	case errors.Is(err, registry.ErrApprovalInput):
		return problem(http.StatusUnprocessableEntity, "validation_failed", err.Error()+".")
	case errors.Is(err, trust.ErrPolicyNone), errors.Is(err, trust.ErrUnsigned),
		errors.Is(err, trust.ErrUntrusted), errors.Is(err, trust.ErrUnsignedNeeds):
		return problem(http.StatusForbidden, "forbidden", err.Error()+".")
	case errors.Is(err, trust.ErrBadSignature):
		return problem(http.StatusUnprocessableEntity, "validation_failed", "The package signature does not verify.")
	}
	return err
}

func (app *App) ListPlugins(ctx context.Context) (gen.PluginList, error) {
	reg, err := app.pluginRegistry()
	if err != nil {
		return gen.PluginList{}, err
	}
	rows, err := reg.List(ctx)
	if err != nil {
		return gen.PluginList{}, err
	}
	out := gen.PluginList{Policy: gen.PluginListPolicy(reg.Policy), Plugins: make([]gen.PluginVersion, 0, len(rows))}
	for _, row := range rows {
		out.Plugins = append(out.Plugins, pluginVersion(row))
	}
	return out, nil
}

func (app *App) InstallPlugin(ctx context.Context, body io.Reader, _ int64, allowUnsigned bool) (gen.PluginInstallResult, error) {
	reg, err := app.pluginRegistry()
	if err != nil {
		return gen.PluginInstallResult{}, err
	}
	data, err := io.ReadAll(io.LimitReader(body, bundle.MaxArchiveBytes+1))
	if err != nil {
		return gen.PluginInstallResult{}, problem(http.StatusBadRequest, "validation_failed", "The package upload did not complete.")
	}
	if len(data) > bundle.MaxArchiveBytes {
		return gen.PluginInstallResult{}, problem(http.StatusRequestEntityTooLarge, "validation_failed", "The package exceeds 32 MiB.")
	}
	res, err := reg.Install(ctx, registry.InstallRequest{
		Name: "upload.bnyplug", Data: data, AllowUnsigned: allowUnsigned, Actor: requestPrincipal(ctx).UserID,
	})
	if err != nil {
		if mapped := pluginProblem(err); mapped != err {
			return gen.PluginInstallResult{}, mapped
		}
		return gen.PluginInstallResult{}, problem(http.StatusUnprocessableEntity, "validation_failed", err.Error())
	}
	app.reconcilePlugins(ctx)
	out := gen.PluginInstallResult{Plugin: pluginVersion(res.Plugin), Held: res.Held}
	if res.Replaced != "" {
		out.Replaced = &res.Replaced
	}
	return out, nil
}

func (app *App) GetPlugin(ctx context.Context, id string) (gen.PluginVersion, error) {
	reg, err := app.pluginRegistry()
	if err != nil {
		return gen.PluginVersion{}, err
	}
	row, err := reg.Get(ctx, id)
	return pluginVersion(row), pluginProblem(err)
}

func (app *App) DeletePlugin(ctx context.Context, id string) error {
	reg, err := app.pluginRegistry()
	if err != nil {
		return err
	}
	if err := reg.Delete(ctx, id); err != nil {
		return pluginProblem(err)
	}
	app.reconcilePlugins(ctx)
	return nil
}

func (app *App) ApprovePlugin(ctx context.Context, id string, input gen.PluginApproval) (gen.PluginVersion, error) {
	reg, err := app.pluginRegistry()
	if err != nil {
		return gen.PluginVersion{}, err
	}
	var settings approval.QuotaSettings
	if input.QuotaSettings != nil {
		settings = approval.QuotaSettings{}
		for name, value := range *input.QuotaSettings {
			settings[name] = uint64(value)
		}
	}
	row, err := reg.Approve(ctx, id, requestPrincipal(ctx).UserID, settings)
	if err != nil {
		return gen.PluginVersion{}, pluginProblem(err)
	}
	app.reconcilePlugins(ctx)
	return pluginVersion(row), nil
}

func (app *App) SetPluginEnabled(ctx context.Context, id string, enabled bool) (gen.PluginVersion, error) {
	reg, err := app.pluginRegistry()
	if err != nil {
		return gen.PluginVersion{}, err
	}
	row, err := reg.SetEnabled(ctx, id, enabled, "")
	if err != nil {
		return gen.PluginVersion{}, pluginProblem(err)
	}
	app.reconcilePlugins(ctx)
	return pluginVersion(row), nil
}

func (app *App) ListPluginTrustKeys(ctx context.Context) ([]gen.PluginTrustKey, error) {
	reg, err := app.pluginRegistry()
	if err != nil {
		return nil, err
	}
	keys, err := reg.ListTrustKeys(ctx)
	out := make([]gen.PluginTrustKey, 0, len(keys))
	for _, key := range keys {
		out = append(out, pluginTrustKey(key))
	}
	return out, err
}

func (app *App) AddPluginTrustKey(ctx context.Context, input gen.PluginTrustKeyCreate) (gen.PluginTrustKey, error) {
	reg, err := app.pluginRegistry()
	if err != nil {
		return gen.PluginTrustKey{}, err
	}
	if _, err := trust.ParsePublicKey(input.PublicKey); err != nil {
		return gen.PluginTrustKey{}, problem(http.StatusUnprocessableEntity, "validation_failed", "Enter a minisign public key.")
	}
	key, err := reg.AddTrustKey(ctx, input.Name, input.PublicKey, requestPrincipal(ctx).UserID)
	return pluginTrustKey(key), pluginProblem(err)
}

func (app *App) DeletePluginTrustKey(ctx context.Context, id string) error {
	reg, err := app.pluginRegistry()
	if err != nil {
		return err
	}
	return pluginProblem(reg.DeleteTrustKey(ctx, id))
}

// reconcilePlugins applies a local change at once; other nodes follow the
// event log.
func (app *App) reconcilePlugins(ctx context.Context) {
	if app.plugins != nil {
		_ = app.plugins.manager.Reconcile(context.WithoutCancel(ctx))
	}
}

func pluginVersion(p registry.Plugin) gen.PluginVersion {
	id, _ := uuid.Parse(p.ID)
	m := p.Manifest
	out := gen.PluginVersion{
		Id: id, PluginId: p.PluginID, Version: p.Version, Kind: gen.PluginKind(p.Kind),
		Source: gen.PluginVersionSource(p.Source), Sha256: p.SHA256, Signed: p.Signed, Enabled: p.Enabled,
		Approved: p.Granted != nil, InstalledAt: p.InstalledAt, InstalledBy: p.InstalledBy, Revision: p.Revision,
		License: m.License, Hosts: append([]string{}, m.Hosts...), Capabilities: []string{}, Credentials: []string{},
	}
	if p.SignerKeyID != "" {
		out.SignerKeyId = &p.SignerKeyID
	}
	if p.DisabledReason != "" {
		out.DisabledReason = &p.DisabledReason
	}
	out.DisabledAt = p.DisabledAt
	if p.Granted != nil {
		out.ApprovedAt, out.ApprovedBy, out.Unverified = &p.Granted.ApprovedAt, &p.Granted.ApprovedBy, p.Granted.Unverified
	}
	for _, q := range m.Quotas {
		if q.LimitFromSetting == "" {
			continue
		}
		setting := gen.PluginQuotaSetting{Setting: q.LimitFromSetting, Quota: q.Name, Per: q.Per}
		if p.Granted != nil {
			if v, ok := p.Granted.QuotaSettings[q.LimitFromSetting]; ok && v > 0 {
				value := int(min(v, math.MaxInt32))
				setting.Value = &value
			}
		}
		if out.QuotaSettings == nil {
			out.QuotaSettings = &[]gen.PluginQuotaSetting{}
		}
		*out.QuotaSettings = append(*out.QuotaSettings, setting)
	}
	if p.Pending != nil {
		pending := gen.PluginPendingGrants{PrivateNetworksWarning: p.Pending.PrivateNetworksWarning, Changes: []gen.PluginGrantChange{}}
		for _, c := range p.Pending.Changes {
			change := gen.PluginGrantChange{Reason: string(c.Reason), Field: c.Field}
			if c.Name != "" {
				change.Name = &c.Name
			}
			pending.Changes = append(pending.Changes, change)
		}
		out.Pending = &pending
		out.Unverified = out.Unverified || p.Pending.Unverified
	}
	if m.MemoryMiB != nil {
		out.MemoryMiB = int(*m.MemoryMiB)
	}
	for _, c := range m.Credentials {
		out.Credentials = append(out.Credentials, c.Name)
	}
	if c := m.Capabilities; c != nil {
		if c.HTTP != nil || len(m.Hosts) > 0 {
			out.Capabilities = append(out.Capabilities, "http")
		}
		out.PrivateNetworks = c.HTTP != nil && c.HTTP.PrivateNetworks
		for _, flag := range []struct {
			name string
			on   bool
		}{{"kv", c.KV != nil}, {"archives", c.Archives}, {"cloudflare", c.Cloudflare}, {"captcha", c.Captcha}} {
			if flag.on {
				out.Capabilities = append(out.Capabilities, flag.name)
			}
		}
	}
	return out
}

func pluginTrustKey(k registry.TrustKey) gen.PluginTrustKey {
	id, _ := uuid.Parse(k.ID)
	return gen.PluginTrustKey{Id: id, Name: k.Name, KeyId: k.KeyID, PublicKey: k.PublicKey, AddedAt: k.AddedAt, AddedBy: k.AddedBy}
}
