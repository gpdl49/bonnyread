package blackhole

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

type FileID = model.BlackholeFileID

func rootID(root *os.Root) (FileID, error) {
	if root == nil {
		return FileID{}, errors.New("missing configured root")
	}
	info, err := root.Stat(".")
	if err != nil {
		return FileID{}, err
	}
	return fileID(info)
}

type Roots struct{ Watch, Completed *os.Root }
type RootIDs = model.RootIDs

func (roots Roots) identify() (RootIDs, error) {
	if !platformSupported {
		return RootIDs{}, ErrUnsupportedPlatform
	}
	w, err := rootID(roots.Watch)
	if err != nil {
		return RootIDs{}, err
	}
	c, err := rootID(roots.Completed)
	if err != nil {
		return RootIDs{}, err
	}
	if w == c {
		return RootIDs{}, errors.New("watch and completed roots coincide")
	}
	return RootIDs{Watch: w, Completed: c}, nil
}

type SubmitPhase string

const (
	Intent        SubmitPhase = "intent"
	Published     SubmitPhase = "published"
	Indeterminate SubmitPhase = "indeterminate"
)

// Record is the per-Download store contract. Root identities refer to the
// worker's filesystem namespace. Both configured roots must be dedicated,
// disjoint and trusted. Import eligibility is deliberately never stored here.
type Record struct {
	ID            uuid.UUID
	Roots         RootIDs
	TorrentSHA256 [sha256.Size]byte
	Settle        time.Duration
	Phase         SubmitPhase
	Baseline      Baseline
}

type Baseline = model.Baseline

// IntentStore returns nil only to the winner of a durably committed, unique
// insert keyed by Download UUID. Existing rows (including identical rows),
// ambiguous commits and transaction rollbacks must all return an error.
// A fenced store can also implement WithPublication to hold its fence while
// the filesystem callback runs, after the intent transaction has committed.
type IntentStore interface {
	InsertIntent(context.Context, Record) error
}

// Submit makes one attempt after committing the intent. Persist the returned
// nonzero record by compare-and-swap against Intent. After interruption or
// an uncertain commit, recover the stored record exclusively via Reconcile.
func Submit(ctx context.Context, store IntentStore, roots Roots, id uuid.UUID, torrent []byte, settle time.Duration) (Record, error) {
	return SubmitAs(ctx, store, roots, id, torrent, Torrent, settle)
}

// SubmitAs is Submit for a file of the given kind. The receipt covers the
// bytes, so reconciliation needs no kind.
func SubmitAs(ctx context.Context, store IntentStore, roots Roots, id uuid.UUID, torrent []byte, kind Kind, settle time.Duration) (Record, error) {
	if !platformSupported {
		return Record{}, ErrUnsupportedPlatform
	}
	if store == nil || id == uuid.Nil || len(torrent) == 0 || len(torrent) > MaxTorrentBytes || settle < 0 {
		return Record{}, errors.New("invalid blackhole submission")
	}
	pins, err := roots.identify()
	if err != nil {
		return Record{}, err
	}
	if settle == 0 {
		settle = DefaultSettle
	}
	torrent = bytes.Clone(torrent)
	r := Record{ID: id, Roots: pins, TorrentSHA256: sha256.Sum256(torrent), Settle: settle, Phase: Intent}
	if err := store.InsertIntent(ctx, r); err != nil {
		return Record{}, err
	}
	publish := func() error {
		if err := r.checkRoots(roots); err != nil {
			return errors.Join(ErrIndeterminate, err)
		}
		_, err := publishBytes(roots.Watch, id, torrent, kind)
		return err
	}
	if fenced, ok := store.(interface {
		WithPublication(context.Context, func() error) error
	}); ok {
		err = fenced.WithPublication(ctx, publish)
		if err != nil && !errors.Is(err, ErrIndeterminate) {
			err = errors.Join(ErrIndeterminate, err)
		}
	} else {
		err = publish()
	}
	if err != nil {
		r.Phase = Indeterminate
		return r, err
	}
	r.Phase = Published
	return r, nil
}

func (r Record) checkRoots(roots Roots) error {
	pins, err := roots.identify()
	if err != nil {
		return err
	}
	if pins != r.Roots {
		return errors.New("blackhole configured root changed")
	}
	if r.ID == uuid.Nil || r.Settle <= 0 {
		return errors.New("invalid blackhole record")
	}
	return nil
}

// Reconcile recovers an interrupted submission by inspecting the receipt on
// the original watch root. Persist the returned phase even on uncertainty.
func (r Record) Reconcile(roots Roots) (Record, error) {
	if r.Phase != Intent && r.Phase != Indeterminate {
		return r, errors.New("expected unresolved blackhole submission")
	}
	r.Phase = Indeterminate
	r.Baseline = Baseline{}
	if err := r.checkRoots(roots); err != nil {
		return r, err
	}
	if err := confirmReceipt(roots.Watch, claimName(r.ID), receiptName(r.TorrentSHA256)); err != nil {
		return r, err
	}
	r.Phase = Published
	return r, nil
}

// Poll uses a timestamp from the trusted store/worker clock. The caller must
// CAS the returned record even on error (which invalidates the baseline).
// A nonempty relative entry authorizes import only after that CAS succeeds.
// Re-poll immediately before import and open through the pinned completed root.
func (r Record) Poll(roots Roots, now time.Time) (Record, string, error) {
	prev := r.Baseline
	r.Baseline = Baseline{}
	if r.Phase != Published {
		return r, "", errors.New("publication unconfirmed")
	}
	r.Baseline.Last = prev.Last
	if now.IsZero() {
		return r, "", errors.New("invalid blackhole observation time")
	}
	now = now.UTC()
	if now.After(r.Baseline.Last) {
		r.Baseline.Last = now
	}
	if err := r.checkRoots(roots); err != nil {
		return r, "", err
	}
	// A backward clock invalidates the interval. Retain its high-water mark,
	// including times sampled while the entry was missing or unreadable.
	if now.Before(prev.Last) {
		return r, "", nil
	}
	o, err := scanStable(roots.Completed, r.ID)
	if err != nil || o.Bytes == 0 {
		return r, "", err
	}
	h := sha256.New()
	for _, path := range slices.Sorted(maps.Keys(o.nodes)) {
		info := o.nodes[path]
		key, err := fileID(info)
		if err != nil {
			return r, "", err
		}
		// Quote raw path bytes so newlines and non-UTF8 names remain distinct.
		change := changeTime(info)
		fmt.Fprintf(h, "%q %d %d %d %d %d %d %d %d\n", path, key.Device, key.Inode,
			info.Mode(), info.Size(), info.ModTime().Unix(), info.ModTime().Nanosecond(), change[0], change[1])
	}
	r.Baseline.Since = now
	copy(r.Baseline.Tree[:], h.Sum(nil))
	if prev.Tree == r.Baseline.Tree && !prev.Since.IsZero() && !prev.Last.Before(prev.Since) {
		r.Baseline.Since = prev.Since
	}
	if now.Sub(r.Baseline.Since) >= r.Settle {
		return r, o.Entry, nil
	}
	return r, "", nil
}
