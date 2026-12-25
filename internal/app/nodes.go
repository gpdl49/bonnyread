package app

import (
	"context"
	"log/slog"
	"os"
	"slices"

	"github.com/gpdl49/bonnyread/internal/backup"
	"github.com/gpdl49/bonnyread/internal/node"
)

// toolQueues are the capability queues of job kinds that need native tools
// (PLT-034, ARC-054). A kind that requires tools inserts into
// node.ToolQueue(base, tools...) and adds that queue here. No P1 kind
// requires a tool yet: scans use ffprobe only when it is present.
var toolQueues []string

// setupNode detects this node's tools and prepares its registry row
// (PLT-025, PLT-024 step 6). It returns the River queues the node serves in
// addition to the shared ones: the capability queues it satisfies and its
// node-affine queue.
func (app *App) setupNode(ctx context.Context, config Config) ([]string, error) {
	id := config.NodeID
	if id == "" {
		id = "local"
	}
	roles := config.Roles
	if len(roles) == 0 {
		roles = slices.Clone(node.DefaultRoles)
	}
	hostname, _ := os.Hostname()
	schema, err := backup.CurrentSchemaVersion(ctx, app.store.State.DB)
	if err != nil {
		return nil, err
	}
	tools := config.Tools
	if tools == nil {
		tools = node.DetectTools(ctx)
	}
	app.node = &node.Registry{
		DB: app.store.State.DB, ID: id, Hostname: hostname, Version: BuildVersion,
		SchemaVersion: schema, Roles: roles, Tools: tools,
	}
	return append(node.EligibleQueues(tools, toolQueues), node.NodeQueue(id)), nil
}

// isWorker reports whether this node claims jobs and holds leases (ARC-029).
func (app *App) isWorker() bool {
	return app.node == nil || slices.Contains(app.node.Roles, node.RoleWorker)
}

func (app *App) startNode(ctx context.Context) {
	if app.node == nil || app.nodeStop != nil {
		return
	}
	if err := app.node.Register(ctx); err != nil {
		slog.Warn("Could not register node; heartbeats retry", "node", app.node.ID, "error", err)
	}
	ctx, app.nodeStop = context.WithCancel(context.WithoutCancel(ctx))
	app.nodeDone = make(chan struct{})
	go func() {
		defer close(app.nodeDone)
		if err := app.node.Run(ctx, node.HeartbeatInterval); err != nil && ctx.Err() == nil {
			slog.Warn("Node heartbeat stopped", "node", app.node.ID, "error", err)
		}
	}()
}

// stopNode marks the node stopped (PLT-026 step 5).
func (app *App) stopNode() {
	if app.nodeStop != nil {
		app.nodeStop()
		<-app.nodeDone
		app.nodeStop, app.nodeDone = nil, nil
	}
}
