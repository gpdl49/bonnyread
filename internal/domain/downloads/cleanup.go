package downloads

import (
	"context"
	"errors"
	"time"

	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

type Cleanup struct {
	store         *store.Store
	keepCompleted bool
	keepFailed    bool
	enqueue       func(context.Context, *store.Tx, *ent.Download) error
}

func NewCleanup(db *store.Store, keepCompleted, keepFailed bool, enqueue func(context.Context, *store.Tx, *ent.Download) error) *Cleanup {
	return &Cleanup{store: db, keepCompleted: keepCompleted, keepFailed: keepFailed, enqueue: enqueue}
}

// ErrUnverifiedImport means the recorded destination no longer proves safe source deletion.
var ErrUnverifiedImport = errors.New("download import evidence does not match the library file")

type CleanupAttempt struct {
	store               *store.Store
	downloadDir         string
	target              string
	tv                  bool
	queuedTorrentTarget string
	queuedUsenetTarget  string
	usenetTarget        string
	createdAt           time.Time
	pollDelay           time.Duration
	complete            func(context.Context, func(*store.Tx) error) error
	checkAttempt        func(context.Context, *store.Tx) error
	connection          func(context.Context) (*torrenttransport.Connection, error)
	remover             func() (UsenetRemover, bool)
	releaseSource       func(context.Context, *ent.Download) error
	overlapsLibrary     func(context.Context, string) bool
	publishTV           func(context.Context, *store.Tx, *ent.Download) error
	publishActivity     func(context.Context, *store.Tx, string, int64) error
	enqueueSeed         func(context.Context, *store.Tx, *ent.Download) error
}

func NewCleanupAttempt(db *store.Store, root, target string, tv bool, createdAt time.Time, pollDelay time.Duration,
	complete func(context.Context, func(*store.Tx) error) error, connection func(context.Context) (*torrenttransport.Connection, error),
	queuedTorrentTarget, queuedUsenetTarget, usenetTarget string, checkAttempt func(context.Context, *store.Tx) error,
	remover func() (UsenetRemover, bool), releaseSource func(context.Context, *ent.Download) error,
	overlapsLibrary func(context.Context, string) bool, publishTV func(context.Context, *store.Tx, *ent.Download) error,
	publishActivity func(context.Context, *store.Tx, string, int64) error,
	enqueueSeed func(context.Context, *store.Tx, *ent.Download) error) *CleanupAttempt {
	return &CleanupAttempt{store: db, downloadDir: root, target: target, tv: tv, createdAt: createdAt, pollDelay: pollDelay,
		complete: complete, connection: connection, queuedTorrentTarget: queuedTorrentTarget, queuedUsenetTarget: queuedUsenetTarget,
		usenetTarget: usenetTarget, checkAttempt: checkAttempt, remover: remover, releaseSource: releaseSource, overlapsLibrary: overlapsLibrary,
		publishTV: publishTV, publishActivity: publishActivity, enqueueSeed: enqueueSeed}
}
