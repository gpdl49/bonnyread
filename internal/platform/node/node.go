// Package node registers this process in the `nodes` table, heartbeats it,
// detects the native tools it can run and routes capability-bound River jobs
// (PLT-025, PLT-034, ARC-053–056, DEP-046).
package node

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store"
)

// Registry defaults (PLT-025).
const (
	HeartbeatInterval = 10 * time.Second
	LiveWindow        = 30 * time.Second
)

// Roles (ARC-029).
const (
	RoleAPI    = "api"
	RoleWorker = "worker"
)

// DefaultRoles is `ROLES=api,worker`.
var DefaultRoles = []string{RoleAPI, RoleWorker}

// ParseRoles validates a comma-separated ROLES value. Empty means the default.
func ParseRoles(value string) ([]string, error) {
	if strings.TrimSpace(value) == "" {
		return slices.Clone(DefaultRoles), nil
	}
	var roles []string
	for _, role := range strings.Split(value, ",") {
		role = strings.TrimSpace(role)
		if role != RoleAPI && role != RoleWorker {
			return nil, fmt.Errorf("unknown node role %q", role)
		}
		if !slices.Contains(roles, role) {
			roles = append(roles, role)
		}
	}
	slices.Sort(roles)
	return roles, nil
}

// Millis is the database clock in epoch milliseconds (PLT-006).
func Millis(postgres bool) string {
	if postgres {
		return "floor(extract(epoch FROM clock_timestamp()) * 1000)::bigint"
	}
	return "CAST((julianday('now') - 2440587.5) * 86400000 AS INTEGER)"
}

// Info is one registered node.
type Info struct {
	ID            string
	Hostname      string
	Version       string
	SchemaVersion string
	Roles         []string
	Tools         map[string]string
	StartedAtMS   int64
	HeartbeatAtMS int64
	StoppedAtMS   int64
}

// HasRole reports whether the node runs role.
func (info Info) HasRole(role string) bool { return slices.Contains(info.Roles, role) }

// Registry is this process's node row.
type Registry struct {
	DB            *sql.DB
	ID            string
	Hostname      string
	Version       string
	SchemaVersion string
	Roles         []string
	Tools         map[string]string
}

// Register upserts the node row and marks it started now (PLT-025).
func (r *Registry) Register(ctx context.Context) error {
	if r.ID == "" {
		return errors.New("node ID is required")
	}
	roles, err := json.Marshal(r.Roles)
	if err != nil {
		return err
	}
	tools, err := json.Marshal(r.tools())
	if err != nil {
		return err
	}
	postgres := store.IsPostgresDB(r.DB)
	now := Millis(postgres)
	_, err = r.DB.ExecContext(ctx, store.Bind(postgres, `INSERT INTO nodes
		(id, hostname, version, schema_version, roles, tools, started_at_ms, heartbeat_at_ms, stopped_at_ms)
		VALUES (?, ?, ?, ?, ?, ?, `+now+`, `+now+`, 0)
		ON CONFLICT (id) DO UPDATE SET hostname = excluded.hostname, version = excluded.version,
			schema_version = excluded.schema_version, roles = excluded.roles, tools = excluded.tools,
			started_at_ms = excluded.started_at_ms, heartbeat_at_ms = excluded.heartbeat_at_ms, stopped_at_ms = 0`),
		r.ID, r.Hostname, r.Version, r.SchemaVersion, string(roles), string(tools))
	return err
}

func (r *Registry) tools() map[string]string {
	if r.Tools == nil {
		return map[string]string{}
	}
	return r.Tools
}

// Heartbeat refreshes the node's liveness. It re-registers a row that
// housekeeping removed or that a clean stop marked stopped.
func (r *Registry) Heartbeat(ctx context.Context) error {
	postgres := store.IsPostgresDB(r.DB)
	result, err := r.DB.ExecContext(ctx, store.Bind(postgres,
		"UPDATE nodes SET heartbeat_at_ms = "+Millis(postgres)+" WHERE id = ? AND stopped_at_ms = 0"), r.ID)
	if err != nil {
		return err
	}
	if rows, err := result.RowsAffected(); err != nil || rows == 1 {
		return err
	}
	return r.Register(ctx)
}

// Stop marks the node stopped on a clean shutdown (PLT-026 step 5).
func (r *Registry) Stop(ctx context.Context) error {
	postgres := store.IsPostgresDB(r.DB)
	_, err := r.DB.ExecContext(ctx, store.Bind(postgres,
		"UPDATE nodes SET stopped_at_ms = "+Millis(postgres)+" WHERE id = ?"), r.ID)
	return err
}

// Run heartbeats the node every interval until ctx ends, then marks it
// stopped. A heartbeat registers the row when it is missing.
func (r *Registry) Run(ctx context.Context, interval time.Duration) error {
	r.runHeartbeats(ctx, interval)
	stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return r.Stop(stop)
}

func (r *Registry) runHeartbeats(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = HeartbeatInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			call, cancel := context.WithTimeout(ctx, interval)
			if err := r.Heartbeat(call); err != nil && ctx.Err() == nil {
				slog.Warn("Node heartbeat failed", "node", r.ID, "error", err)
			}
			cancel()
		}
	}
}

// Live returns nodes whose heartbeat is within 30 s of database time and
// that have not stopped (PLT-025).
func Live(ctx context.Context, db *sql.DB) ([]Info, error) {
	postgres := store.IsPostgresDB(db)
	rows, err := db.QueryContext(ctx, store.Bind(postgres, `SELECT id, hostname, version, schema_version,
		coalesce(roles, 'null'), coalesce(tools, 'null'), started_at_ms, heartbeat_at_ms, stopped_at_ms
		FROM nodes WHERE stopped_at_ms = 0 AND heartbeat_at_ms >= `+Millis(postgres)+` - ? ORDER BY id`),
		LiveWindow.Milliseconds())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var nodes []Info
	for rows.Next() {
		var info Info
		var roles, tools []byte
		if err := rows.Scan(&info.ID, &info.Hostname, &info.Version, &info.SchemaVersion, &roles, &tools,
			&info.StartedAtMS, &info.HeartbeatAtMS, &info.StoppedAtMS); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(roles, &info.Roles); err != nil {
			return nil, fmt.Errorf("decode node roles: %w", err)
		}
		if err := json.Unmarshal(tools, &info.Tools); err != nil {
			return nil, fmt.Errorf("decode node tools: %w", err)
		}
		nodes = append(nodes, info)
	}
	return nodes, rows.Err()
}

// PruneStale deletes rows of nodes whose heartbeat is older than age
// (PLT-054, PLT-108). Their per-node schedules go with them through the
// caller's own cleanup.
func PruneStale(ctx context.Context, db *sql.DB, age time.Duration) (int64, error) {
	postgres := store.IsPostgresDB(db)
	result, err := db.ExecContext(ctx, store.Bind(postgres,
		"DELETE FROM nodes WHERE heartbeat_at_ms < "+Millis(postgres)+" - ?"), age.Milliseconds())
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}
