//go:build darwin || linux

package repo

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"

	"github.com/google/uuid"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/blackhole"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/blackholestate"
)

// Both IDs and both pins must be independently provisioned in one trusted
// local filesystem namespace. BlackholeBinding is the production source:
// the node and namespace come from the owning node's environment, and the
// pins are captured on that node when the operator saves the client.
type blackholeOwner struct{ node, namespace uuid.UUID }
type blackholeRoot struct {
	path string // canonical, absolute path
	pin  blackhole.FileID
}
type blackholeConfig struct {
	owner            blackholeOwner
	watch, completed blackholeRoot
}
type blackholeWorker struct {
	store  localBlackholeStore
	config blackholeConfig
	now    func() time.Time
}

func (r blackholeRoot) open() (*os.Root, error) {
	path, err := filepath.EvalSymlinks(r.path)
	if err != nil {
		return nil, err
	}
	if !filepath.IsAbs(path) || path != r.path || r.pin.Inode == 0 {
		return nil, errors.New("unverified blackhole root")
	}
	handle, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	info, err := handle.Stat(".")
	if err == nil {
		if st, ok := info.Sys().(*syscall.Stat_t); ok && (blackhole.FileID{Device: uint64(st.Dev), Inode: uint64(st.Ino)}) == r.pin {
			return handle, nil
		}
		err = errors.New("blackhole root identity changed")
	}
	handle.Close()
	return nil, err
}

func (c blackholeConfig) open() (blackhole.Roots, error) {
	w, err := c.watch.open()
	if err != nil {
		return blackhole.Roots{}, err
	}
	d, err := c.completed.open()
	if err != nil {
		w.Close()
		return blackhole.Roots{}, err
	}
	return blackhole.Roots{Watch: w, Completed: d}, nil
}

func closeBlackholeRoots(r blackhole.Roots) {
	r.Watch.Close()
	r.Completed.Close()
}

// OpenBlackholeWorker is the production caller. A different node in the same
// deployment cannot take over by reporting the same local dev/inode numbers.
func newBlackholeWorker(ctx context.Context, b localBlackholeStore, local blackholeOwner, c blackholeConfig) (*blackholeWorker, error) {
	if b.db == nil || local != c.owner || local.node == uuid.Nil || local.namespace == uuid.Nil {
		return nil, errors.New("unverified blackhole owner")
	}
	b.namespace = uuid.NewSHA1(local.node, local.namespace[:])
	if err := b.db.Transact(ctx, func(tx *store.Tx) error { return b.check(ctx, tx) }); err != nil {
		return nil, err
	}
	w := &blackholeWorker{store: b, config: c, now: time.Now}
	row, err := b.db.Catalog.BlackholeState.Query().Where(blackholestate.DownloadID(b.id.String())).Only(ctx)
	if err != nil && !ent.IsNotFound(err) {
		return nil, err
	}
	if row != nil && row.NamespaceID != b.namespace {
		return nil, errors.New("blackhole intent belongs to another owner")
	}
	sep := string(filepath.Separator)
	watchDir := strings.TrimSuffix(c.watch.path, sep) + sep
	completedDir := strings.TrimSuffix(c.completed.path, sep) + sep
	if c.watch.pin == c.completed.pin || strings.HasPrefix(watchDir, completedDir) || strings.HasPrefix(completedDir, watchDir) {
		return nil, w.invalidate(ctx, w.now(), errors.New("blackhole roots must be disjoint"))
	}
	if row != nil && row.Roots != (blackhole.RootIDs{Watch: c.watch.pin, Completed: c.completed.pin}) {
		return nil, w.invalidate(ctx, w.now(), errors.New("configured pins differ from committed intent"))
	}
	roots, err := c.open()
	if err != nil {
		return nil, w.invalidate(ctx, w.now(), err)
	}
	closeBlackholeRoots(roots)
	return w, nil
}

// Reopening each path catches a rename or mount replacement between ticks.
// Persist a failed observation even if the worker cannot be reconstructed.
func (w *blackholeWorker) invalidate(ctx context.Context, now time.Time, cause error) error {
	r, rev, err := w.store.load(ctx)
	if ent.IsNotFound(err) {
		return cause
	}
	if err != nil {
		return errors.Join(cause, err)
	}
	last := r.Baseline.Last
	if r.Phase == blackhole.Published && now.After(last) {
		last = now.UTC()
	}
	r.Baseline = blackhole.Baseline{Last: last}
	if r.Phase == blackhole.Intent {
		r.Phase = blackhole.Indeterminate
	}
	return errors.Join(cause, w.store.save(ctx, r, rev))
}

func (w *blackholeWorker) submit(ctx context.Context, data []byte, kind blackhole.Kind, settle time.Duration) error {
	roots, err := w.config.open()
	if err != nil {
		return w.invalidate(ctx, w.now(), err)
	}
	defer closeBlackholeRoots(roots)
	r, err := blackhole.SubmitAs(ctx, w.store, roots, w.store.id, data, kind, settle)
	if r.ID == uuid.Nil {
		// Only the winner of the committed intent can write the submit result.
		return err
	}
	return errors.Join(err, w.store.save(ctx, r, 1))
}

type blackholeHandoff struct {
	Download  uuid.UUID
	Namespace uuid.UUID
	Completed blackhole.FileID
	Entry     string
	Revision  int64
}

// The sink writes an idempotent import request keyed by Download in tx. A
// handoff is a request to revalidate before import, never permission to move
// or remove the payload. No import queue or consumer is registered here.
type blackholeHandoffSink func(context.Context, *store.Tx, blackholeHandoff) error

func (w *blackholeWorker) poll(ctx context.Context, sink blackholeHandoffSink) error {
	now := w.now().UTC()
	roots, err := w.config.open()
	if err != nil {
		return w.invalidate(ctx, now, err)
	}
	entry, revision, err := w.store.observeAt(ctx, roots, now)
	closeBlackholeRoots(roots)
	if err != nil || entry == "" {
		return err
	}
	return w.handoff(ctx, entry, revision, sink)
}

func (w *blackholeWorker) handoff(ctx context.Context, entry string, revision int64, sink blackholeHandoffSink) error {
	if sink == nil {
		return errors.New("missing blackhole handoff sink")
	}
	h := blackholeHandoff{Download: w.store.id, Namespace: w.store.namespace, Completed: w.config.completed.pin, Entry: entry, Revision: revision}
	var rejected error
	err := w.store.db.Transact(ctx, func(tx *store.Tx) error {
		if err := w.store.check(ctx, tx); err != nil {
			return err
		}
		row, err := tx.Catalog.BlackholeState.Query().Where(
			blackholestate.DownloadID(h.Download.String()), blackholestate.NamespaceID(h.Namespace),
			blackholestate.Revision(h.Revision), blackholestate.PhaseEQ(blackholestate.PhasePublished),
		).Only(ctx)
		if ent.IsNotFound(err) {
			return store.ErrStaleClaim
		}
		if err != nil {
			return err
		}
		r := blackhole.Record{ID: h.Download, Roots: row.Roots, Settle: time.Duration(row.SettleNs), Phase: blackhole.Published, Baseline: row.Baseline}
		now := w.now().UTC()
		rejected = w.revalidateHandoff(r, entry, now)
		if rejected != nil {
			// Commit the reset before returning the filesystem error. A new
			// sample must start a full settle interval after a mismatch.
			last := r.Baseline.Last
			if now.After(last) {
				last = now
			}
			r.Baseline = blackhole.Baseline{Last: last}
			return w.store.saveAtRevision(ctx, tx, r, revision)
		}
		return sink(ctx, tx, h)
	})
	return errors.Join(rejected, err)
}

func (w *blackholeWorker) revalidateHandoff(r blackhole.Record, entry string, now time.Time) error {
	if entry == "" || r.Baseline.Since.IsZero() || r.Baseline.Last.Sub(r.Baseline.Since) < r.Settle {
		return errors.New("missing settled blackhole observation")
	}
	roots, err := w.config.open()
	if err != nil {
		return err
	}
	defer closeBlackholeRoots(roots)
	current, observed, err := r.Poll(roots, now)
	if err != nil {
		return err
	}
	if observed != entry || current.Baseline.Tree != r.Baseline.Tree || !current.Baseline.Since.Equal(r.Baseline.Since) {
		return errors.New("settled blackhole payload changed before handoff")
	}
	// The scan uses pinned handles. Confirm the configured paths still
	// resolve to those identities before writing the import request.
	paths, err := w.config.open()
	if err != nil {
		return err
	}
	closeBlackholeRoots(paths)
	return nil
}

// PinBlackholeRoot returns the identity of a canonical, absolute directory.
// The path must already be its own symlink-free form.
func PinBlackholeRoot(path string) (blackhole.FileID, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return blackhole.FileID{}, err
	}
	if !filepath.IsAbs(path) || resolved != path {
		return blackhole.FileID{}, errors.New("blackhole root must be a canonical absolute path")
	}
	info, err := os.Stat(path)
	if err != nil {
		return blackhole.FileID{}, err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || !ok {
		return blackhole.FileID{}, errors.New("blackhole root must be a directory")
	}
	return blackhole.FileID{Device: uint64(st.Dev), Inode: uint64(st.Ino)}, nil
}

// BlackholeWorker runs one Download's blackhole submission and observation
// under the caller's job fence.
type BlackholeWorker struct{ w *blackholeWorker }

// OpenBlackholeWorker binds one Download to the configured blackhole. local
// is this node's provisioned owner identity; it must equal the binding's.
func OpenBlackholeWorker(db *store.Store, ctx context.Context, binding BlackholeBinding, local model.BlackholeOwner, downloadID uuid.UUID, fence store.Fence, attempt *rivertype.JobRow) (*BlackholeWorker, error) {
	b := localBlackholeStore{db: db, id: downloadID, fence: fence, attempt: attempt}
	config := blackholeConfig{
		owner:     blackholeOwner{binding.Node, binding.Namespace},
		watch:     blackholeRoot{binding.Watch, binding.WatchPin},
		completed: blackholeRoot{binding.Completed, binding.CompletedPin},
	}
	w, err := newBlackholeWorker(ctx, b, blackholeOwner{local.Node, local.Namespace}, config)
	if err != nil {
		return nil, err
	}
	return &BlackholeWorker{w}, nil
}

// Started reports whether this Download's intent has been committed. After
// that, only Poll may follow; a submission is never repeated.
func (w *BlackholeWorker) Started(ctx context.Context) (bool, error) {
	_, _, err := w.w.store.load(ctx)
	if ent.IsNotFound(err) {
		return false, nil
	}
	return err == nil, err
}

// Submit commits the intent and publishes the torrent into the watch folder.
func (w *BlackholeWorker) Submit(ctx context.Context, torrent []byte, settle time.Duration) error {
	return w.w.submit(ctx, torrent, blackhole.Torrent, settle)
}

// SubmitMagnet commits the intent and publishes a <UUID>.magnet file that
// holds the magnet URI.
func (w *BlackholeWorker) SubmitMagnet(ctx context.Context, uri string, settle time.Duration) error {
	return w.w.submit(ctx, []byte(uri), blackhole.Magnet, settle)
}

// Poll reconciles or samples the completed folder. It returns the settled
// entry, relative to the completed folder, only after the entry was
// revalidated and that handoff committed under the fence.
func (w *BlackholeWorker) Poll(ctx context.Context) (string, error) {
	var handed string
	err := w.w.poll(ctx, func(_ context.Context, _ *store.Tx, h blackholeHandoff) error {
		handed = h.Entry
		return nil
	})
	if err != nil {
		return "", err
	}
	return handed, nil
}
