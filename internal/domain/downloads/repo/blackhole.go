package repo

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/gpdl49/bonnyread/internal/platform/store"

	"github.com/google/uuid"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/blackhole"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/blackholestate"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
)

// localBlackholeStore is intentionally unexported. No configuration currently
// proves a stable machine/filesystem namespace or portable volume identity.
// Integration must supply a locally provisioned, non-cloned namespace before
// constructing this binding. A shared database, NFS path, or matching inode
// on a different worker is insufficient. There is no takeover operation.
type localBlackholeStore struct {
	db        *store.Store
	namespace uuid.UUID
	id        uuid.UUID
	fence     store.Fence
	attempt   *rivertype.JobRow
}

// check requires the caller's fence on this Download, or on the movie that
// owns it: the movie workflow serializes every job about a movie, so its
// fence covers the Download too.
func (b localBlackholeStore) check(ctx context.Context, tx *store.Tx) error {
	if b.db == nil || b.namespace == uuid.Nil || b.id == uuid.Nil || b.attempt == nil || b.db.Queue == nil {
		return store.ErrStaleClaim
	}
	if b.fence.Subject != "download:"+b.id.String() {
		itemID, err := downloadrow.DownloadItemID(ctx, tx.Catalog, b.id.String())
		if errors.Is(err, downloadrow.ErrDownloadTargetsMissing) || errors.Is(err, downloadrow.ErrDownloadItemsDiffer) ||
			(err == nil && b.fence.Subject != "movie:"+strconv.FormatInt(itemID, 10)) {
			return store.ErrStaleClaim
		}
		if err != nil {
			return err
		}
	}
	return b.db.CheckFence(ctx, tx, b.fence, b.attempt)
}

// InsertIntent returns only after the transaction commits. A repeated insert
// fails the unique Download constraint, including after an uncertain commit.
func (b localBlackholeStore) InsertIntent(ctx context.Context, r blackhole.Record) error {
	if r.ID != b.id || r.Phase != blackhole.Intent || r.Settle <= 0 || r.Roots.Watch.Inode == 0 || r.Roots.Completed.Inode == 0 || r.Roots.Watch == r.Roots.Completed || r.Baseline != (blackhole.Baseline{}) {
		return errors.New("invalid initial blackhole intent")
	}
	return b.db.Transact(ctx, func(tx *store.Tx) error {
		if err := b.check(ctx, tx); err != nil {
			return err
		}
		if err := b.checkEligibleDownload(ctx, tx); err != nil {
			return err
		}
		return tx.Catalog.BlackholeState.Create().
			SetDownloadID(r.ID.String()).SetNamespaceID(b.namespace).
			SetRoots(r.Roots).SetTorrentDigest(r.TorrentSHA256[:]).SetSettleNs(int64(r.Settle)).
			SetPhase(blackholestate.PhaseIntent).SetBaseline(r.Baseline).Exec(ctx)
	})
}

func (b localBlackholeStore) checkEligibleDownload(ctx context.Context, tx *store.Tx) error {
	eligible, err := tx.Catalog.Download.Query().Where(
		download.ID(b.id.String()), download.PhaseEQ(download.PhaseSubmitting),
		download.RetentionEQ(download.RetentionNone), download.AddIntent(false), download.DataDeleted(false),
		// A blackhole Download may carry the client target that routed it
		// here; it never has a client hash or a removal.
		download.Or(download.ClientIDIsNil(), download.ClientIDEQ("")), download.RemovalIsNil(),
	).Exist(ctx)
	if err != nil {
		return err
	}
	if !eligible {
		return errors.New("download ineligible for blackhole publication")
	}
	return nil
}

// WithPublication closes the gap between committing the intent and publishing
// the file. store.Store.Transact holds the subject and attempt stable for the callback.
func (b localBlackholeStore) WithPublication(ctx context.Context, publish func() error) error {
	return b.db.Transact(ctx, func(tx *store.Tx) error {
		if err := b.check(ctx, tx); err != nil {
			return err
		}
		current, err := tx.Catalog.BlackholeState.Query().Where(
			blackholestate.DownloadIDEQ(b.id.String()), blackholestate.NamespaceIDEQ(b.namespace),
			blackholestate.PhaseEQ(blackholestate.PhaseIntent), blackholestate.RevisionEQ(1),
		).Exist(ctx)
		if err != nil {
			return err
		}
		if !current {
			return store.ErrStaleClaim
		}
		if err := b.checkEligibleDownload(ctx, tx); err != nil {
			return err
		}
		return publish()
	})
}

func (b localBlackholeStore) load(ctx context.Context) (blackhole.Record, int64, error) {
	row, err := b.db.Catalog.BlackholeState.Query().Where(blackholestate.DownloadIDEQ(b.id.String()), blackholestate.NamespaceIDEQ(b.namespace)).Only(ctx)
	if err != nil {
		return blackhole.Record{}, 0, err
	}
	r := blackhole.Record{ID: b.id, Roots: row.Roots, Settle: time.Duration(row.SettleNs), Phase: blackhole.SubmitPhase(row.Phase), Baseline: row.Baseline}
	if len(row.TorrentDigest) != len(r.TorrentSHA256) || row.Revision <= 0 {
		return blackhole.Record{}, 0, errors.New("invalid stored blackhole record")
	}
	copy(r.TorrentSHA256[:], row.TorrentDigest)
	return r, row.Revision, nil
}

// observe checks a read-only receipt or samples the completed tree outside
// the write transaction. No persisted state authorizes import on its own.
// The caller receives an entry only after its revision and fence commit.
func (b localBlackholeStore) observeAt(ctx context.Context, roots blackhole.Roots, now time.Time) (string, int64, error) {
	r, rev, err := b.load(ctx)
	if err != nil {
		return "", 0, err
	}
	var entry string
	switch r.Phase {
	case blackhole.Intent, blackhole.Indeterminate:
		r, err = r.Reconcile(roots)
	case blackhole.Published:
		r, entry, err = r.Poll(roots, now)
	default:
		return "", 0, errors.New("unknown blackhole submit phase")
	}
	// Even an unsuccessful scan must invalidate its old settle evidence.
	if saveErr := b.save(ctx, r, rev); saveErr != nil {
		return "", 0, errors.Join(err, saveErr)
	}
	return entry, rev + 1, err
}

func (b localBlackholeStore) save(ctx context.Context, r blackhole.Record, rev int64) error {
	return b.db.Transact(ctx, func(tx *store.Tx) error {
		if err := b.check(ctx, tx); err != nil {
			return err
		}
		return b.saveAtRevision(ctx, tx, r, rev)
	})
}

// The caller must already hold the subject and attempt fence in tx.
func (b localBlackholeStore) saveAtRevision(ctx context.Context, tx *store.Tx, r blackhole.Record, rev int64) error {
	n, err := tx.Catalog.BlackholeState.Update().Where(
		blackholestate.DownloadIDEQ(b.id.String()), blackholestate.NamespaceIDEQ(b.namespace),
		blackholestate.RevisionEQ(rev),
	).SetPhase(blackholestate.Phase(r.Phase)).SetBaseline(r.Baseline).AddRevision(1).Save(ctx)
	if err != nil {
		return err
	}
	if n != 1 {
		return store.ErrStaleClaim
	}
	return nil
}
