package node

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/model"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/platform/backup"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

// toolQueues are the capability queues of job kinds that need native tools
// (PLT-034, ARC-054). A kind that requires tools inserts into
// ToolQueue(base, tools...) and adds that queue here. No P1 kind
// requires a tool yet: scans use ffprobe only when it is present.
var toolQueues []string

// Service owns registration and the heartbeat loop of this process.
type Service struct {
	registry *Registry
	stop     context.CancelFunc
	done     chan struct{}
}

// NewService detects this node's tools and prepares its registry row
// (PLT-025, PLT-024 step 6). It returns the River queues the node serves in
// addition to the shared ones: the capability queues it satisfies and its
// node-affine queue.
func NewService(ctx context.Context, db *sql.DB, id, version string, roles []string, tools map[string]string) (*Service, []string, error) {
	if id == "" {
		id = "local"
	}
	if len(roles) == 0 {
		roles = slices.Clone(DefaultRoles)
	}
	hostname, _ := os.Hostname()
	schema, err := backup.CurrentSchemaVersion(ctx, db)
	if err != nil {
		return nil, nil, err
	}
	if tools == nil {
		tools = DetectTools(ctx)
	}
	service := &Service{registry: &Registry{
		DB: db, ID: id, Hostname: hostname, Version: version,
		SchemaVersion: schema, Roles: roles, Tools: tools,
	}}
	return service, append(EligibleQueues(tools, toolQueues), NodeQueue(id)), nil
}

// IsWorker reports whether this node claims jobs and holds leases (ARC-029).
func (s *Service) IsWorker() bool {
	return s == nil || slices.Contains(s.registry.Roles, RoleWorker)
}

// Started reports whether the lifecycle owner has started the service.
func (s *Service) Started() bool { return s != nil && s.stop != nil }

func (s *Service) Start(ctx context.Context) {
	if s == nil || s.stop != nil {
		return
	}
	if err := s.registry.Register(ctx); err != nil {
		slog.Warn("Could not register node; heartbeats retry", "node", s.registry.ID, "error", err)
	}
	ctx, s.stop = context.WithCancel(context.WithoutCancel(ctx))
	s.done = make(chan struct{})
	go func() {
		defer close(s.done)
		s.registry.runHeartbeats(ctx, HeartbeatInterval)
	}()
}

// Stop marks the node stopped (PLT-026 step 5).
func (s *Service) Stop() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.StopContext(ctx); err != nil {
		slog.Warn("Could not mark node stopped", "error", err)
	}
}

// StopContext stops heartbeats and records the stop within the caller's budget.
func (s *Service) StopContext(ctx context.Context) error {
	if !s.Started() {
		return nil
	}
	s.stop()
	select {
	case <-s.done:
		if err := s.registry.Stop(ctx); err != nil {
			return err
		}
		s.stop, s.done = nil, nil
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// CancelPendingJobs cancels jobs on this node's private queue.
func (s *Service) CancelPendingJobs(ctx context.Context, db *store.Store) error {
	if !s.Started() {
		return nil
	}
	return db.CancelPendingQueue(ctx, NodeQueue(s.registry.ID))
}

// nodeSuffixFile keeps the random part of the default node ID.
const nodeSuffixFile = "node-id-suffix"

// DefaultID is the NODE_ID default: the hostname plus a random suffix
// kept in the state directory, so that a restarted process keeps its
// identity (12-platform.md §2). A replica that shares its state directory
// with another must set BONNYREAD_NODE_ID.
func DefaultID(stateDir string) (string, error) {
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

// BlackholeOwner derives this node's torrent blackhole identity from
// the node registry when BONNYREAD_BLACKHOLE_* do not override it (DLD-030):
// the node UUID is a name-based UUID of the registry node ID, and the
// namespace UUID is random, kept in this node's state directory. Neither
// comes from the shared database, so another node cannot claim the
// blackhole; a node with a new state directory gets a new namespace.
func BlackholeOwner(stateDir, nodeID string) (model.BlackholeOwner, error) {
	path := filepath.Join(stateDir, blackholeNamespaceFile)
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		if err := os.MkdirAll(stateDir, 0o700); err != nil {
			return model.BlackholeOwner{}, err
		}
		file, created := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if created == nil {
			_, created = file.WriteString(uuid.New().String() + "\n")
			created = errors.Join(created, file.Sync(), file.Close())
		}
		if created != nil && !errors.Is(created, fs.ErrExist) {
			return model.BlackholeOwner{}, fmt.Errorf("persist the blackhole namespace: %w", created)
		}
		// Another process may have won the exclusive create; read its value.
		data, err = os.ReadFile(path)
	}
	if err != nil {
		return model.BlackholeOwner{}, err
	}
	namespace, err := uuid.Parse(strings.TrimSpace(string(data)))
	if err != nil || namespace == uuid.Nil {
		return model.BlackholeOwner{}, fmt.Errorf("%s does not hold a UUID", path)
	}
	owner := model.BlackholeOwner{Node: uuid.NewSHA1(blackholeNodeSpace, []byte(nodeID)), Namespace: namespace}
	if owner.Node == owner.Namespace {
		return model.BlackholeOwner{}, errors.New("blackhole node and namespace UUIDs collide")
	}
	return owner, nil
}
