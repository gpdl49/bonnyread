package downloads

import (
	"context"
	"time"

	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

type PolicyAttempt struct {
	store       *store.Store
	jobs        *Jobs
	snapshots   *ClientSnapshots
	fence       store.Fence
	attempt     *rivertype.JobRow
	requester   string
	pollDelay   time.Duration
	loadReasons func(context.Context, *ent.Client) (func(string) string, error)
}

func NewPolicyAttempt(db *store.Store, jobs *Jobs, snapshots *ClientSnapshots, fence store.Fence, attempt *rivertype.JobRow,
	requester string, pollDelay time.Duration, loadReasons func(context.Context, *ent.Client) (func(string) string, error)) *PolicyAttempt {
	return &PolicyAttempt{store: db, jobs: jobs, snapshots: snapshots, fence: fence, attempt: attempt,
		requester: requester, pollDelay: pollDelay, loadReasons: loadReasons}
}
