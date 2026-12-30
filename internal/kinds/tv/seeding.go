package tv

import (
	"context"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"

	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

// Torrent seeding lifecycle and failure handling for movies
// (05-downloads §8, §13, §14). Every step runs as a fenced River job on the
// movie's subject; the housekeeping registry re-enqueues seeding jobs that
// were lost. Nothing is timed in memory.

// observeTorrent polls a submitted torrent. The policy engine updates the
// condition clocks in its own fenced write (DLD-051), then the phase
// observation is recorded. A torrent a policy fails, or that the client
// reports errored or missing files, fails (DLD-052, DLD-055, DLD-057).
func (work *DownloadAttempt) overlapsLibrary(ctx context.Context, savePath string) bool {
	return libraryroots.OverlapsLibrary(ctx, work.search.db.Catalog, savePath)
}

func (work *DownloadAttempt) enqueueSeed(ctx context.Context, tx *store.Tx, row *ent.Download, delay time.Duration) error {
	return workflow.EnqueueSeed(ctx, tx, row, delay, work.search.owner, work.search.enqueue)
}

func (work *DownloadAttempt) startSeeding(ctx context.Context, tx *store.Tx, row *ent.Download) error {
	return workflow.StartSeeding(ctx, tx, row, func() string { return work.Job.Args.TorrentTarget }, work.enqueueSeed)
}
