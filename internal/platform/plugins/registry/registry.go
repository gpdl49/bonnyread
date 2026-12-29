// Package registry stores installed plug-ins, their approvals and trust keys
// (PLT-144 to PLT-146) and publishes plug-in.changed (PLT-152).
//
// Install verifies the package and stores the version held: a first install
// waits for an administrator's approval, and an upgrade whose requests fit the
// approved grant of the running version replaces it at once, otherwise it
// waits while the old version keeps running. At most one version per plug-in
// id is enabled; the registry keeps that invariant inside its write
// transactions.
package registry

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/plugins/approval"
	"github.com/gpdl49/bonnyread/internal/platform/plugins/bundle"
	"github.com/gpdl49/bonnyread/internal/platform/plugins/trust"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	entplugin "github.com/gpdl49/bonnyread/internal/platform/store/ent/plugin"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/plugintrustkey"
)

// EventTopic and the event types this package publishes.
const (
	EventTopic    = "plugins"
	EventChanged  = "plugin.changed"
	EventDisabled = "plugin.disabled"
)

// Change actions in plugin.changed payloads.
const (
	ActionInstalled = "installed"
	ActionEnabled   = "enabled"
	ActionUpgraded  = "upgraded"
	ActionDisabled  = "disabled"
	ActionDeleted   = "deleted"
)

// DisabledAuto marks a PLT-151 auto-disable.
const DisabledAuto = "auto"

var (
	ErrNotFound      = errors.New("plug-in not found")
	ErrDuplicate     = errors.New("plug-in version already installed")
	ErrBuiltin       = errors.New("first-party plug-ins cannot be changed this way")
	ErrNotApproved   = errors.New("plug-in version is not approved")
	ErrApprovalInput = errors.New("approval needs a value for every limit_from_setting quota")
	ErrTrustKey      = errors.New("trust key already exists")
)

// ChangedEvent is the plugin.changed payload.
type ChangedEvent struct {
	ID       string `json:"id"`
	PluginID string `json:"pluginId"`
	Version  string `json:"version"`
	Action   string `json:"action"`
	// Previous is the version an upgrade replaced.
	Previous string `json:"previous,omitempty"`
}

// MarshalJSON adds the event type, so the payload is the PluginEvent that
// streams send to administrators (API event stream, PLT-152).
func (e ChangedEvent) MarshalJSON() ([]byte, error) {
	type plain ChangedEvent
	return json.Marshal(struct {
		Type string `json:"type"`
		plain
	}{EventChanged, plain(e)})
}

// Grant is the stored approval snapshot (the plugin.granted column).
type Grant struct {
	ApprovedBy    string                 `json:"approved_by"`
	ApprovedAt    time.Time              `json:"approved_at"`
	QuotaSettings approval.QuotaSettings `json:"quota_settings,omitempty"`
	// Unverified records an install accepted without a trusted signature.
	Unverified bool `json:"unverified,omitempty"`
}

// Pending is the stored pending_grants value.
type Pending struct {
	Changes                []approval.Change `json:"changes"`
	PrivateNetworksWarning bool              `json:"private_networks_warning"`
	Unverified             bool              `json:"unverified,omitempty"`
}

// Plugin is one stored version.
type Plugin struct {
	ID             string
	PluginID       string
	Version        string
	Kind           bundle.Kind
	Manifest       bundle.Manifest
	ManifestJSON   []byte
	SHA256         string
	Signed         bool
	SignerKeyID    string
	Source         string
	Granted        *Grant
	Pending        *Pending
	Enabled        bool
	DisabledReason string
	DisabledAt     *time.Time
	InstalledBy    string
	InstalledAt    time.Time
	Revision       int
}

// TrustKey is an admin-managed minisign key.
type TrustKey struct {
	ID        string
	Name      string
	KeyID     string
	PublicKey string
	AddedBy   string
	AddedAt   time.Time
}

// Registry persists plug-ins in the application store.
type Registry struct {
	Store  *store.Store
	Policy trust.Policy
	// Validate compiles a module to reject it at install (for example
	// plugins.Host.Load followed by Close). Nil skips compilation.
	Validate func(ctx context.Context, wasm []byte, m bundle.Manifest) error
	Now      func() time.Time
}

func (r *Registry) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// InstallRequest is one uploaded .bnyplug.
type InstallRequest struct {
	Name          string
	Data          []byte
	AllowUnsigned bool
	Actor         string
}

// InstallResult reports what the install did.
type InstallResult struct {
	Plugin Plugin
	// Held is true when the version waits for approval.
	Held bool
	// Replaced is the version an in-grant upgrade replaced.
	Replaced string
}

// Install validates, verifies and stores a third-party package.
func (r *Registry) Install(ctx context.Context, req InstallRequest) (InstallResult, error) {
	pkg, err := bundle.Read(req.Name, bytes.NewReader(req.Data), int64(len(req.Data)))
	if err != nil {
		return InstallResult{}, err
	}
	keys, err := r.trustKeys(ctx)
	if err != nil {
		return InstallResult{}, err
	}
	outcome, err := trust.Decide(r.Policy, keys, pkg.ManifestJSON, pkg.WASM, pkg.Signature, req.AllowUnsigned)
	if err != nil {
		return InstallResult{}, err
	}
	if r.Validate != nil {
		if err := r.Validate(ctx, pkg.WASM, pkg.Manifest); err != nil {
			return InstallResult{}, fmt.Errorf("plug-in module: %w", err)
		}
	}
	sum := sha256.Sum256(pkg.WASM)
	var result InstallResult
	err = r.Store.Transact(ctx, func(tx *store.Tx) error {
		exists, err := tx.Catalog.Plugin.Query().
			Where(entplugin.PluginID(pkg.Manifest.ID), entplugin.Version(pkg.Manifest.Version)).Exist(ctx)
		if err != nil {
			return err
		}
		if exists {
			return ErrDuplicate
		}
		create := tx.Catalog.Plugin.Create().
			SetID(uuid.NewString()).
			SetPluginID(pkg.Manifest.ID).
			SetVersion(pkg.Manifest.Version).
			SetAbi(int(pkg.Manifest.ABI)).
			SetKind(entplugin.Kind(pkg.Manifest.Kind)).
			SetManifest(pkg.ManifestJSON).
			SetSha256(hex.EncodeToString(sum[:])).
			SetWasm(pkg.WASM).
			SetSource(entplugin.SourceInstalled).
			SetInstalledBy(req.Actor).
			SetInstalledAt(r.now())
		if pkg.Signature != nil {
			create.SetSignature(pkg.Signature)
		}
		if outcome.Signer != nil {
			id, err := tx.Catalog.PluginTrustKey.Query().Where(plugintrustkey.KeyID(outcome.Signer.KeyID())).OnlyID(ctx)
			if err != nil {
				return err
			}
			create.SetSignerKeyID(id)
		}

		current, err := enabledVersion(ctx, tx, pkg.Manifest.ID)
		if err != nil {
			return err
		}
		var decision approval.Decision
		var previous *approval.Grant
		var grant Grant
		if current != nil && present(current.Granted) && !outcome.Unverified {
			if err := json.Unmarshal(*current.Granted, &grant); err != nil {
				return fmt.Errorf("decode grant: %w", err)
			}
			old, err := decodeManifest(current.Manifest)
			if err != nil {
				return err
			}
			snapshot, err := approval.RecordApproved(old, grant.QuotaSettings)
			if err == nil {
				previous = &snapshot
			}
		}
		decision = approval.Compare(pkg.Manifest, grant.QuotaSettings, previous)
		if previous != nil && decision.WithinApproval {
			// In-grant upgrade: replace the running version (PLT-146, PLT-152).
			grant.ApprovedAt = r.now()
			grantJSON, _ := json.Marshal(grant)
			if err := tx.Catalog.Plugin.UpdateOneID(current.ID).SetEnabled(false).AddRevision(1).Exec(ctx); err != nil {
				return err
			}
			row, err := create.SetGranted(grantJSON).SetEnabled(true).Save(ctx)
			if err != nil {
				return err
			}
			result = InstallResult{Plugin: toPlugin(row), Replaced: current.Version}
			return tx.Publish(ctx, EventTopic, EventChanged, ChangedEvent{row.ID, row.PluginID, row.Version, ActionUpgraded, current.Version})
		}
		pending, _ := json.Marshal(Pending{Changes: decision.Changes, PrivateNetworksWarning: decision.PrivateNetworksWarning, Unverified: outcome.Unverified})
		row, err := create.SetPendingGrants(pending).Save(ctx)
		if err != nil {
			return err
		}
		result = InstallResult{Plugin: toPlugin(row), Held: true}
		return tx.Publish(ctx, EventTopic, EventChanged, ChangedEvent{row.ID, row.PluginID, row.Version, ActionInstalled, ""})
	})
	if ent.IsConstraintError(err) {
		return InstallResult{}, ErrDuplicate
	}
	return result, err
}

// Approve records the administrator's approval of a held version and enables
// it, disabling any other version of the same plug-in.
func (r *Registry) Approve(ctx context.Context, id, actor string, settings approval.QuotaSettings) (Plugin, error) {
	var out Plugin
	err := r.Store.Transact(ctx, func(tx *store.Tx) error {
		row, err := tx.Catalog.Plugin.Get(ctx, id)
		if ent.IsNotFound(err) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		m, err := decodeManifest(row.Manifest)
		if err != nil {
			return err
		}
		if _, err := approval.RecordApproved(m, settings); err != nil {
			return ErrApprovalInput
		}
		var pending Pending
		if present(row.PendingGrants) {
			_ = json.Unmarshal(*row.PendingGrants, &pending)
		}
		grant, _ := json.Marshal(Grant{ApprovedBy: actor, ApprovedAt: r.now(), QuotaSettings: settings, Unverified: pending.Unverified})
		previous, err := r.switchEnabled(ctx, tx, row)
		if err != nil {
			return err
		}
		row, err = tx.Catalog.Plugin.UpdateOneID(id).SetGranted(grant).ClearPendingGrants().
			SetEnabled(true).ClearDisabledReason().ClearDisabledAt().AddRevision(1).Save(ctx)
		if err != nil {
			return err
		}
		out = toPlugin(row)
		action := ActionEnabled
		if previous != "" {
			action = ActionUpgraded
		}
		return tx.Publish(ctx, EventTopic, EventChanged, ChangedEvent{row.ID, row.PluginID, row.Version, action, previous})
	})
	return out, err
}

// switchEnabled disables every other enabled version and returns its version.
func (r *Registry) switchEnabled(ctx context.Context, tx *store.Tx, row *ent.Plugin) (string, error) {
	current, err := enabledVersion(ctx, tx, row.PluginID)
	if err != nil || current == nil || current.ID == row.ID {
		return "", err
	}
	return current.Version, tx.Catalog.Plugin.UpdateOneID(current.ID).SetEnabled(false).AddRevision(1).Exec(ctx)
}

// SetEnabled enables an approved version or disables a version. reason is
// recorded on disable; DisabledAuto also publishes plugin.disabled.
func (r *Registry) SetEnabled(ctx context.Context, id string, enabled bool, reason string) (Plugin, error) {
	var out Plugin
	err := r.Store.Transact(ctx, func(tx *store.Tx) error {
		row, err := tx.Catalog.Plugin.Get(ctx, id)
		if ent.IsNotFound(err) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if row.Enabled == enabled {
			out = toPlugin(row)
			return nil
		}
		update := tx.Catalog.Plugin.UpdateOneID(id).SetEnabled(enabled).AddRevision(1)
		action := ActionDisabled
		previous := ""
		if enabled {
			if !present(row.Granted) {
				return ErrNotApproved
			}
			if previous, err = r.switchEnabled(ctx, tx, row); err != nil {
				return err
			}
			update.ClearDisabledReason().ClearDisabledAt()
			action = ActionEnabled
		} else {
			update.SetDisabledAt(r.now())
			if reason != "" {
				update.SetDisabledReason(reason)
			}
		}
		if row, err = update.Save(ctx); err != nil {
			return err
		}
		out = toPlugin(row)
		if err := tx.Publish(ctx, EventTopic, EventChanged, ChangedEvent{row.ID, row.PluginID, row.Version, action, previous}); err != nil {
			return err
		}
		if !enabled && reason == DisabledAuto {
			// plugin.disabled is a notification event (PLT-074): publish the
			// notification source shape with NotificationPluginData.
			data, _ := json.Marshal(map[string]string{"id": row.ID, "pluginId": row.PluginID, "version": row.Version, "reason": reason})
			return tx.Publish(ctx, EventTopic, EventDisabled, contract.Source{
				Actor:   contract.Actor{Type: "system", ID: "plugins"},
				Subject: contract.Subject{Kind: "plugin", ID: row.ID},
				Data:    data, Severity: "error",
			})
		}
		return nil
	})
	return out, err
}

// Delete removes an installed version that is not running.
func (r *Registry) Delete(ctx context.Context, id string) error {
	return r.Store.Transact(ctx, func(tx *store.Tx) error {
		row, err := tx.Catalog.Plugin.Get(ctx, id)
		if ent.IsNotFound(err) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if row.Source == entplugin.SourceBuiltin {
			return ErrBuiltin
		}
		if err := tx.Catalog.Plugin.DeleteOneID(id).Exec(ctx); err != nil {
			return err
		}
		return tx.Publish(ctx, EventTopic, EventChanged, ChangedEvent{row.ID, row.PluginID, row.Version, ActionDeleted, ""})
	})
}

// List returns every stored version, newest install first.
func (r *Registry) List(ctx context.Context) ([]Plugin, error) {
	var out []Plugin
	err := r.Store.Transact(ctx, func(tx *store.Tx) error {
		rows, err := tx.Catalog.Plugin.Query().
			Select(entplugin.FieldID, entplugin.FieldPluginID, entplugin.FieldVersion, entplugin.FieldKind,
				entplugin.FieldManifest, entplugin.FieldSha256, entplugin.FieldSignature, entplugin.FieldSignerKeyID,
				entplugin.FieldSource, entplugin.FieldGranted, entplugin.FieldPendingGrants, entplugin.FieldEnabled,
				entplugin.FieldDisabledReason, entplugin.FieldDisabledAt, entplugin.FieldInstalledBy,
				entplugin.FieldInstalledAt, entplugin.FieldRevision, entplugin.FieldAbi).
			Order(ent.Asc(entplugin.FieldPluginID), ent.Desc(entplugin.FieldInstalledAt)).All(ctx)
		if err != nil {
			return err
		}
		for _, row := range rows {
			out = append(out, toPlugin(row))
		}
		return nil
	})
	return out, err
}

// Get returns one version.
func (r *Registry) Get(ctx context.Context, id string) (Plugin, error) {
	var out Plugin
	err := r.Store.Transact(ctx, func(tx *store.Tx) error {
		row, err := tx.Catalog.Plugin.Get(ctx, id)
		if ent.IsNotFound(err) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		out = toPlugin(row)
		return nil
	})
	return out, err
}

// Runnable is an enabled, approved version with its module.
type Runnable struct {
	Plugin
	WASM []byte
}

// Enabled returns the enabled versions with their modules, for the host.
func (r *Registry) Enabled(ctx context.Context) ([]Runnable, error) {
	var out []Runnable
	err := r.Store.Transact(ctx, func(tx *store.Tx) error {
		rows, err := tx.Catalog.Plugin.Query().Where(entplugin.Enabled(true), entplugin.GrantedNotNil()).All(ctx)
		if err != nil {
			return err
		}
		for _, row := range rows {
			out = append(out, Runnable{Plugin: toPlugin(row), WASM: row.Wasm})
		}
		return nil
	})
	return out, err
}

// EnabledVersions maps each enabled, approved plug-in id to its row id. It
// reads no modules, so nodes can poll it cheaply.
func (r *Registry) EnabledVersions(ctx context.Context) (map[string]string, error) {
	out := map[string]string{}
	err := r.Store.Transact(ctx, func(tx *store.Tx) error {
		rows, err := tx.Catalog.Plugin.Query().Where(entplugin.Enabled(true), entplugin.GrantedNotNil()).
			Select(entplugin.FieldID, entplugin.FieldPluginID).All(ctx)
		for _, row := range rows {
			out[row.PluginID] = row.ID
		}
		return err
	})
	return out, err
}

// Module returns one version with its module.
func (r *Registry) Module(ctx context.Context, id string) (Runnable, error) {
	var out Runnable
	err := r.Store.Transact(ctx, func(tx *store.Tx) error {
		row, err := tx.Catalog.Plugin.Get(ctx, id)
		if ent.IsNotFound(err) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		out = Runnable{Plugin: toPlugin(row), WASM: row.Wasm}
		return nil
	})
	return out, err
}

// AutoDisabled returns the versions disabled by PLT-151 that are still
// disabled, for the platform.plugin_disabled health check.
func (r *Registry) AutoDisabled(ctx context.Context) ([]Plugin, error) {
	var out []Plugin
	err := r.Store.Transact(ctx, func(tx *store.Tx) error {
		rows, err := tx.Catalog.Plugin.Query().
			Where(entplugin.Enabled(false), entplugin.DisabledReason(DisabledAuto)).
			Select(entplugin.FieldID, entplugin.FieldPluginID, entplugin.FieldVersion, entplugin.FieldKind,
				entplugin.FieldManifest, entplugin.FieldSha256, entplugin.FieldSource, entplugin.FieldEnabled,
				entplugin.FieldDisabledReason, entplugin.FieldDisabledAt, entplugin.FieldInstalledAt, entplugin.FieldRevision).
			All(ctx)
		for _, row := range rows {
			out = append(out, toPlugin(row))
		}
		return err
	})
	return out, err
}

// AddTrustKey stores a minisign public key.
func (r *Registry) AddTrustKey(ctx context.Context, name, publicKey, actor string) (TrustKey, error) {
	key, err := trust.ParsePublicKey(publicKey)
	if err != nil {
		return TrustKey{}, err
	}
	if name == "" {
		return TrustKey{}, errors.New("trust key name is required")
	}
	var out TrustKey
	err = r.Store.Transact(ctx, func(tx *store.Tx) error {
		row, err := tx.Catalog.PluginTrustKey.Create().SetID(uuid.NewString()).SetName(name).
			SetKeyID(key.KeyID()).SetPublicKey(key.String()).SetAddedBy(actor).SetAddedAt(r.now()).Save(ctx)
		if err != nil {
			return err
		}
		out = toTrustKey(row)
		return nil
	})
	if ent.IsConstraintError(err) {
		return TrustKey{}, ErrTrustKey
	}
	return out, err
}

// ListTrustKeys returns the trust keys by name.
func (r *Registry) ListTrustKeys(ctx context.Context) ([]TrustKey, error) {
	var out []TrustKey
	err := r.Store.Transact(ctx, func(tx *store.Tx) error {
		rows, err := tx.Catalog.PluginTrustKey.Query().Order(ent.Asc(plugintrustkey.FieldName)).All(ctx)
		for _, row := range rows {
			out = append(out, toTrustKey(row))
		}
		return err
	})
	return out, err
}

// DeleteTrustKey removes a key. Installed versions keep running; their
// signer reference becomes null (PLT-144 SET NULL).
func (r *Registry) DeleteTrustKey(ctx context.Context, id string) error {
	return r.Store.Transact(ctx, func(tx *store.Tx) error {
		err := tx.Catalog.PluginTrustKey.DeleteOneID(id).Exec(ctx)
		if ent.IsNotFound(err) {
			return ErrNotFound
		}
		return err
	})
}

func (r *Registry) trustKeys(ctx context.Context) ([]trust.PublicKey, error) {
	keys, err := r.ListTrustKeys(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]trust.PublicKey, 0, len(keys))
	for _, k := range keys {
		parsed, err := trust.ParsePublicKey(k.PublicKey)
		if err != nil {
			return nil, fmt.Errorf("stored trust key %s: %w", k.Name, err)
		}
		out = append(out, parsed)
	}
	return out, nil
}

func enabledVersion(ctx context.Context, tx *store.Tx, pluginID string) (*ent.Plugin, error) {
	row, err := tx.Catalog.Plugin.Query().Where(entplugin.PluginID(pluginID), entplugin.Enabled(true)).Only(ctx)
	if ent.IsNotFound(err) {
		return nil, nil
	}
	return row, err
}

// decodeManifest re-validates a stored manifest through the bundle parser.
func decodeManifest(data []byte) (bundle.Manifest, error) {
	return bundle.ParseManifest(data)
}

func toPlugin(row *ent.Plugin) Plugin {
	p := Plugin{
		ID: row.ID, PluginID: row.PluginID, Version: row.Version, Kind: bundle.Kind(row.Kind),
		ManifestJSON: row.Manifest, SHA256: row.Sha256, Signed: present(row.Signature),
		Source: string(row.Source), Enabled: row.Enabled, DisabledAt: row.DisabledAt,
		InstalledBy: row.InstalledBy, InstalledAt: row.InstalledAt, Revision: row.Revision,
	}
	p.Manifest, _ = bundle.ParseManifest(row.Manifest)
	if row.SignerKeyID != nil {
		p.SignerKeyID = *row.SignerKeyID
	}
	if row.DisabledReason != nil {
		p.DisabledReason = *row.DisabledReason
	}
	if present(row.Granted) {
		var g Grant
		if json.Unmarshal(*row.Granted, &g) == nil {
			p.Granted = &g
		}
	}
	if present(row.PendingGrants) {
		var pending Pending
		if json.Unmarshal(*row.PendingGrants, &pending) == nil {
			p.Pending = &pending
		}
	}
	return p
}

func toTrustKey(row *ent.PluginTrustKey) TrustKey {
	return TrustKey{ID: row.ID, Name: row.Name, KeyID: row.KeyID, PublicKey: row.PublicKey, AddedBy: row.AddedBy, AddedAt: row.AddedAt}
}

// present reports a non-null bytes column; ent scans NULL into a non-nil
// pointer to a nil slice.
func present(value *[]byte) bool { return value != nil && *value != nil }
