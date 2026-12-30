package downloads

import (
	"context"
	"errors"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/policy"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
)

var (
	ErrActionMissing   = errors.New("download not found")
	ErrActionFinished  = errors.New("download already finished")
	ErrActionStale     = errors.New("download changed since this version")
	ErrActionImporting = errors.New("download is being imported")
)

type ActionInput struct {
	ID         string
	Version    int64
	Actor      string
	Operation  string
	Blocklist  bool
	Search     bool
	DeleteData bool
}

type ActionResult struct {
	Download *ent.Download
	Event    string
	Data     map[string]any
}

type ActionHooks struct {
	ImportRunning    func(context.Context, *store.Tx, string) (bool, error)
	Fail             func(context.Context, *store.Tx, *ent.Download, bool, bool, policy.ActionParams) error
	PlanUsenet       func(context.Context, *store.Tx, string, download.Removal) error
	PlanFailedUsenet func(context.Context, *store.Tx, string, string) error
	EnqueueCleanup   func(context.Context, *store.Tx, *ent.Download) error
	EnqueueSeed      func(context.Context, *store.Tx, *ent.Download) error
	AfterDisposition func(context.Context, *store.Tx, *ent.Download, bool, download.Phase, string, string) error
}
