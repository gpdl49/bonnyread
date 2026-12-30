package roots

import (
	"context"
	"os"
	"sync"

	"github.com/oapi-codegen/nullable"

	libraryadoption "github.com/gpdl49/bonnyread/internal/domain/library/adoption"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
)

// State owns the shared root mutex and the adoption snapshot it guards.
// Its zero value has no adoption roots.
type State struct {
	sync.RWMutex
	adoption *libraryadoption.Library
}

// Adoption returns the current snapshot. The caller holds the root lock.
func (state *State) Adoption() *libraryadoption.Library { return state.adoption }

type Service struct {
	state           *State
	store           *store.Store
	downloadDir     string
	stateDir        string
	availableBytes  func(*os.Root) (*int64, error)
	refreshWatchers func(context.Context)
	namingChanged   func(context.Context, *store.Tx, *ent.RootFolder) error
}

func New(db *store.Store, state *State, downloadDir, stateDir string,
	availableBytes func(*os.Root) (*int64, error), refreshWatchers func(context.Context),
	namingChanged func(context.Context, *store.Tx, *ent.RootFolder) error,
) *Service {
	return &Service{
		state: state, store: db, downloadDir: downloadDir, stateDir: stateDir,
		availableBytes: availableBytes, refreshWatchers: refreshWatchers, namingChanged: namingChanged,
	}
}

type CreateInput struct {
	Kind                  rootfolder.MediaKind
	Path                  string
	ReadOnly              *bool
	DefaultNamingSchemeID nullable.Nullable[string]
}

type UpdateInput struct {
	Path                  *string
	DefaultNamingSchemeID nullable.Nullable[string]
	Scan                  *ScanSettingsInput
}

type BootstrapConfig struct {
	LibraryDir    string
	TVLibraryDir  string
	AdoptionRoots []string
	DownloadDir   string
	StateDir      string
}

type MovieBootstrap interface {
	EnsureRequestSlot(context.Context, *store.Tx) error
}

type TVBootstrap interface {
	SetupMonitoringRoot(context.Context, string) error
	EnsureRequestSlot(context.Context) error
	MonitoringRootID() string
}

type rootEvent struct {
	Action  string               `json:"action"`
	ID      string               `json:"id"`
	Kind    rootfolder.MediaKind `json:"kind"`
	Type    string               `json:"type"`
	Version int                  `json:"version"`
}

type Problem struct {
	Status int
	Code   string
	Detail string
}

func (err *Problem) Error() string { return err.Code }

func problem(status int, code, detail string) error {
	return &Problem{Status: status, Code: code, Detail: detail}
}
