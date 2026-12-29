package app

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/backup"
	"github.com/gpdl49/bonnyread/internal/platform/node"
	"github.com/gpdl49/bonnyread/internal/platform/store"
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

// nodeSuffixFile keeps the random part of the default node ID.
const nodeSuffixFile = "node-id-suffix"

// defaultNodeID is the NODE_ID default: the hostname plus a random suffix
// kept in the state directory, so that a restarted process keeps its
// identity (12-platform.md §2). A replica that shares its state directory
// with another must set BONNYREAD_NODE_ID.
func defaultNodeID(stateDir string) (string, error) {
	host, err := os.Hostname()
	if err != nil {
		return "", err
	}
	path := filepath.Join(stateDir, nodeSuffixFile)
	data, err := os.ReadFile(path)
	suffix := strings.TrimSpace(string(data))
	switch {
	case err == nil && validNodeSuffix(suffix):
	case err == nil || errors.Is(err, fs.ErrNotExist):
		random := make([]byte, 4)
		if _, err := rand.Read(random); err != nil {
			return "", err
		}
		suffix = hex.EncodeToString(random)
		if err := os.MkdirAll(stateDir, 0o700); err != nil {
			return "", err
		}
		if err := os.WriteFile(path, []byte(suffix+"\n"), 0o600); err != nil {
			return "", fmt.Errorf("persist the node ID suffix: %w", err)
		}
	default:
		return "", err
	}
	return host + "-" + suffix, nil
}

func validNodeSuffix(suffix string) bool {
	_, err := hex.DecodeString(suffix)
	return err == nil && len(suffix) == 8
}

// blackholeNamespaceFile keeps this node's torrent blackhole namespace UUID.
const blackholeNamespaceFile = "blackhole-namespace"

// blackholeNodeSpace derives blackhole node UUIDs from registry node IDs.
var blackholeNodeSpace = uuid.MustParse("6f0e4c1a-0c55-4a39-9d0a-6a9a3c1d2b7e")

// registryBlackholeOwner derives this node's torrent blackhole identity from
// the node registry when BONNYREAD_BLACKHOLE_* do not override it (DLD-030):
// the node UUID is a name-based UUID of the registry node ID, and the
// namespace UUID is random, kept in this node's state directory. Neither
// comes from the shared database, so another node cannot claim the
// blackhole; a node with a new state directory gets a new namespace.
func registryBlackholeOwner(stateDir, nodeID string) (store.BlackholeOwner, error) {
	path := filepath.Join(stateDir, blackholeNamespaceFile)
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		if err := os.MkdirAll(stateDir, 0o700); err != nil {
			return store.BlackholeOwner{}, err
		}
		file, created := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if created == nil {
			_, created = file.WriteString(uuid.New().String() + "\n")
			created = errors.Join(created, file.Sync(), file.Close())
		}
		if created != nil && !errors.Is(created, fs.ErrExist) {
			return store.BlackholeOwner{}, fmt.Errorf("persist the blackhole namespace: %w", created)
		}
		// Another process may have won the exclusive create; read its value.
		data, err = os.ReadFile(path)
	}
	if err != nil {
		return store.BlackholeOwner{}, err
	}
	namespace, err := uuid.Parse(strings.TrimSpace(string(data)))
	if err != nil || namespace == uuid.Nil {
		return store.BlackholeOwner{}, fmt.Errorf("%s does not hold a UUID", path)
	}
	owner := store.BlackholeOwner{Node: uuid.NewSHA1(blackholeNodeSpace, []byte(nodeID)), Namespace: namespace}
	if owner.Node == owner.Namespace {
		return store.BlackholeOwner{}, errors.New("blackhole node and namespace UUIDs collide")
	}
	return owner, nil
}
