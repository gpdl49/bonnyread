package downloads

import (
	"context"
	"time"

	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

type SeedingAttempt struct {
	store           *store.Store
	downloadDir     string
	target          string
	queuedTarget    string
	complete        func(context.Context, func(*store.Tx) error) error
	connection      func(context.Context) (*torrenttransport.Connection, error)
	clock           func() time.Time
	snapshots       *ClientSnapshots
	network         NetworkHealth
	libraryShares   func(context.Context, *ent.Download) (bool, error)
	overlapsLibrary func(context.Context, string) bool
	enqueueSeed     func(context.Context, *store.Tx, *ent.Download, time.Duration) error
	publish         func(context.Context, *store.Tx, string, int64) error
}

func NewSeedingAttempt(db *store.Store, root, id, queuedTarget string, complete func(context.Context, func(*store.Tx) error) error,
	connection func(context.Context) (*torrenttransport.Connection, error), clock func() time.Time, snapshots *ClientSnapshots, network NetworkHealth,
	libraryShares func(context.Context, *ent.Download) (bool, error), overlapsLibrary func(context.Context, string) bool,
	enqueue func(context.Context, *store.Tx, *ent.Download, time.Duration) error,
	publish func(context.Context, *store.Tx, string, int64) error) *SeedingAttempt {
	return &SeedingAttempt{store: db, downloadDir: root, target: id, queuedTarget: queuedTarget, complete: complete, connection: connection,
		clock: clock, snapshots: snapshots, network: network, libraryShares: libraryShares, overlapsLibrary: overlapsLibrary, enqueueSeed: enqueue, publish: publish}
}
