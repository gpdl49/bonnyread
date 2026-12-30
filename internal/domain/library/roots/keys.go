package roots

import (
	"context"
	"database/sql"
	"math/rand/v2"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/platform/jobkey"
)

// RootIOLimit is the cluster-wide number of jobs that may copy or verify
// files on one root folder at a time (IMP-094).
const RootIOLimit = 2

// KeyBusySnooze is how long a job waits for a busy key. Snoozing does not use
// up an attempt, so contention is never a job failure (PLT-033).
func KeyBusySnooze() error {
	return river.JobSnooze(2*time.Second + rand.N(time.Second))
}

// holdKey starts a key ring for a job attempt holding one slot of key. When
// the key is busy it returns busy's error, normally a snooze.
func HoldKey(ctx context.Context, db *sql.DB, nodeID string, job *rivertype.JobRow, key string, busy func() error) (*jobkey.Ring, context.Context, error) {
	ring, ctx := jobkey.NewRing(ctx, db, jobkey.Holder(nodeID, job.ID, job.Attempt))
	held, err := ring.TryAcquire(ctx, key, 1)
	if err != nil || !held {
		ring.Close(ctx)
		if err == nil {
			err = busy()
		}
		return nil, ctx, err
	}
	return ring, ctx, nil
}

// ExtractKey keeps extraction at one job per node although the io queue has
// two workers (DLD-072).
func ExtractKey(node string) string { return "io:extract:" + node }

// ExtractBusySnooze waits for the node's running extraction, which can take
// hours, without polling it every few seconds.
func ExtractBusySnooze() error {
	return river.JobSnooze(15*time.Second + rand.N(5*time.Second))
}

func HoldRootSlot(ctx context.Context, ring *jobkey.Ring, rootID string, wait time.Duration) (func(), error) {
	if ring == nil {
		return func() {}, nil
	}
	key := jobkey.Root(rootID)
	deadline := time.Now().Add(wait)
	backoff := 50 * time.Millisecond
	for {
		held, err := ring.TryAcquire(ctx, key, RootIOLimit)
		if err != nil {
			return nil, err
		}
		if held {
			return func() { ring.Release(ctx, key) }, nil
		}
		if time.Now().After(deadline) {
			return nil, KeyBusySnooze()
		}
		timer := time.NewTimer(backoff/2 + rand.N(backoff/2))
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
		backoff = min(backoff*2, 500*time.Millisecond)
	}
}

// releaseKeys frees the attempt's keys after it ends.
func ReleaseKeys(ctx context.Context, ring *jobkey.Ring) {
	if ring != nil {
		ring.Close(ctx)
	}
}

// checkKeys fences a completion transaction by the attempt's keys.
func CheckKeys(ctx context.Context, ring *jobkey.Ring, tx *store.Tx) error {
	if ring == nil {
		return nil
	}
	return ring.Check(ctx, tx.SQL)
}
