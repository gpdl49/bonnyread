package downloads

import (
	"context"
	"time"

	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
)

type Staging struct {
	store *store.Store
	root  string
}

func NewStaging(db *store.Store, root string) *Staging { return &Staging{store: db, root: root} }

type StagingAttempt struct {
	staging        *Staging
	store          *store.Store
	fence          store.Fence
	attempt        *rivertype.JobRow
	target         string
	targetClient   string
	action         string
	requester      string
	kind           string
	complete       func(context.Context, func(*store.Tx) error) error
	enqueue        func(context.Context, *store.Tx, string, *string, time.Duration) error
	classify       func(string, string) string
	publish        func(context.Context, *store.Tx, *ent.Download, int64) error
	subject        func(context.Context, *store.Tx, *ent.Download) (contract.Subject, error)
	leaveHold      func(context.Context, *ent.Download, download.Phase, string, string, time.Duration) error
	continueImport func(context.Context, *ent.Download, string, string) error
	degraded       func(context.Context, *ent.Download) bool
}

func NewStagingAttempt(staging *Staging, fence store.Fence, attempt *rivertype.JobRow, target, targetClient, action, requester, kind string,
	complete func(context.Context, func(*store.Tx) error) error, enqueue func(context.Context, *store.Tx, string, *string, time.Duration) error,
	classify func(string, string) string, publish func(context.Context, *store.Tx, *ent.Download, int64) error,
	subject func(context.Context, *store.Tx, *ent.Download) (contract.Subject, error),
	leaveHold func(context.Context, *ent.Download, download.Phase, string, string, time.Duration) error,
	continueImport func(context.Context, *ent.Download, string, string) error,
	degraded func(context.Context, *ent.Download) bool) *StagingAttempt {
	return &StagingAttempt{staging: staging, store: staging.store, fence: fence, attempt: attempt, target: target,
		targetClient: targetClient, action: action, requester: requester, kind: kind, complete: complete, enqueue: enqueue,
		classify: classify, publish: publish, subject: subject, leaveHold: leaveHold, continueImport: continueImport, degraded: degraded}
}
