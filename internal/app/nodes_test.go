package app

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/node"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

// TestPlatformNodeRegistration starts application nodes and checks their
// registry rows, roles and clean stop (PLT-025, PLT-026, ARC-029).
func TestPlatformNodeRegistration(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
		defer cancel()
		start := func(id string, roles []string) *App {
			t.Helper()
			config := rootFolderTestConfig(t, false)
			config.Database, config.NodeID, config.Roles = database, id, roles
			config.Tools = map[string]string{"ffprobe": "7.1"}
			app := openTestApp(t, config)
			if err := app.Start(ctx); err != nil {
				t.Fatal(err)
			}
			return app
		}
		worker := start("node-worker", nil)
		nodes := []*App{worker}
		if database.IsPostgres() {
			nodes = append(nodes, start("node-api", []string{node.RoleAPI}))
		}
		live, err := node.Live(ctx, worker.store.State.DB)
		if err != nil || len(live) != len(nodes) {
			t.Fatalf("live = %+v, %v", live, err)
		}
		for _, info := range live {
			if info.Version != BuildVersion || info.SchemaVersion == "" || info.Tools["ffprobe"] != "7.1" {
				t.Fatalf("node row = %+v", info)
			}
			wantWorker := info.ID == "node-worker"
			if info.HasRole(node.RoleWorker) != wantWorker || !info.HasRole(node.RoleAPI) {
				t.Fatalf("roles = %+v", info)
			}
		}
		if len(nodes) > 1 && nodes[1].isWorker() {
			t.Fatal("api-only node reports the worker role")
		}
		for _, app := range slices.Backward(nodes) {
			if err := app.Stop(ctx); err != nil {
				t.Fatal(err)
			}
		}
		if live, err := node.Live(ctx, worker.store.State.DB); err != nil || len(live) != 0 {
			t.Fatalf("after stop: %+v, %v", live, err)
		}
	})
}
