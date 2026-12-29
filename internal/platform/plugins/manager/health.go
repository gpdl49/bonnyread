package manager

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/plugins/registry"
)

// Health codes of PLT-094.
const (
	CodePluginCache    = "platform.plugin_cache"
	CodePluginDisabled = "platform.plugin_disabled"
)

// CacheCheck raises platform.plugin_cache when the node's WASM compilation
// cache (<STATE_DIR>/wasm-cache) is not writable.
type CacheCheck struct{ StateDir string }

func (CacheCheck) ID() string              { return "plugins.cache" }
func (CacheCheck) Scope() health.Scope     { return health.ScopeNode }
func (CacheCheck) Triggers() []string      { return nil }
func (CacheCheck) Interval() time.Duration { return 5 * time.Minute }

func (c CacheCheck) Run(context.Context) ([]health.Issue, error) {
	dir := filepath.Join(c.StateDir, "wasm-cache")
	if err := os.MkdirAll(dir, 0o700); err == nil {
		probe, err := os.CreateTemp(dir, ".probe-*")
		if err == nil {
			name := probe.Name()
			_ = probe.Close()
			if os.Remove(name) == nil {
				return nil, nil
			}
		}
	}
	return []health.Issue{{Code: CodePluginCache, Severity: health.SeverityWarning, Subject: "wasm-cache"}}, nil
}

// DisabledCheck raises platform.plugin_disabled for each plug-in version that
// PLT-151 auto-disabled and an administrator has not re-enabled.
type DisabledCheck struct{ Registry *registry.Registry }

func (DisabledCheck) ID() string          { return "plugins.disabled" }
func (DisabledCheck) Scope() health.Scope { return health.ScopeCluster }
func (DisabledCheck) Triggers() []string {
	return []string{registry.EventChanged, registry.EventDisabled}
}
func (DisabledCheck) Interval() time.Duration { return 10 * time.Minute }

func (c DisabledCheck) Run(ctx context.Context) ([]health.Issue, error) {
	rows, err := c.Registry.AutoDisabled(ctx)
	if err != nil {
		return nil, err
	}
	issues := make([]health.Issue, 0, len(rows))
	for _, row := range rows {
		issues = append(issues, health.Issue{
			Code: CodePluginDisabled, Severity: health.SeverityError, Subject: row.ID,
			Args: map[string]any{"plugin_id": row.PluginID, "version": row.Version},
		})
	}
	return issues, nil
}
