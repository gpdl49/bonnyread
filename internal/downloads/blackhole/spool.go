// Package blackhole publishes original torrent metainfo and observes completed
// payloads. Callers supply open, trusted roots dedicated to their configured
// roles. The watcher must leave adapter-owned hidden entries alone.
// Blackhole filesystem operations are supported on Linux and macOS.
package blackhole

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"

	"github.com/google/uuid"
)

const MaxTorrentBytes = 16 << 20

// ErrUnsupportedPlatform reports that the pinned filesystem operations are unavailable.
var ErrUnsupportedPlatform = errors.New("blackhole filesystem operations require Linux or macOS")

// ErrIndeterminate means the UUID was claimed but successful publication of
// these bytes cannot be confirmed. Never retry by removing the claim.
var ErrIndeterminate = errors.New("blackhole publication requires reconciliation")

// Publish returns the client reference on first publication or confirmed replay.
// The filesystem must support exclusive mkdir, hard links and directory sync.
// Each UUID retains a hidden receipt for as long as replay is possible.
func Publish(watch *os.Root, id uuid.UUID, torrent io.Reader) (string, error) {
	if !platformSupported {
		return "", ErrUnsupportedPlatform
	}
	if watch == nil || id == uuid.Nil || torrent == nil {
		return "", errors.New("missing watch root, download UUID or torrent")
	}
	data, err := io.ReadAll(io.LimitReader(torrent, MaxTorrentBytes+1))
	if err != nil {
		return "", err
	}
	if len(data) == 0 || len(data) > MaxTorrentBytes {
		return "", errors.New("torrent outside supported size")
	}
	return publishBytes(watch, id, data, Torrent)
}

// Kind selects the published file's extension. A magnet file holds one
// magnet URI, for clients that watch for them.
type Kind string

const (
	Torrent Kind = ".torrent"
	Magnet  Kind = ".magnet"
)

func publishBytes(watch *os.Root, id uuid.UUID, data []byte, kind Kind) (clientRef string, err error) {
	if kind != Torrent && kind != Magnet {
		return "", errors.New("unsupported blackhole file kind")
	}
	ref := id.String() + string(kind)
	claim := claimName(id)
	receipt := receiptName(sha256.Sum256(data))
	if err := watch.Mkdir(claim, 0700); err != nil {
		if !errors.Is(err, fs.ErrExist) {
			return "", err
		}
		if err := confirmReceipt(watch, claim, receipt); err != nil {
			return "", err
		}
		return ref, nil
	}
	defer func() {
		if err != nil {
			err = errors.Join(ErrIndeterminate, err)
		}
	}()

	watchDir, err := watch.Open(".")
	if err != nil {
		return "", err
	}
	defer watchDir.Close()
	// Persist the reservation before the watcher can possibly see the file.
	if err := watchDir.Sync(); err != nil {
		return "", err
	}
	reservation, err := openClaim(watch, claim)
	if err != nil {
		return "", err
	}
	defer reservation.Close()
	claimDir, err := reservation.Open(".")
	if err != nil {
		return "", err
	}
	defer claimDir.Close()

	const stage = "payload"
	f, err := reservation.OpenFile(stage, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", err
	}
	defer reservation.Remove(stage) // Only our exclusively created staging link.
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if err := errors.Join(err, f.Close()); err != nil {
		return "", err
	}
	if err := checkClaim(watch, claim, reservation); err != nil {
		return "", err
	}
	// Both endpoints are relative to opened directories. Linkat atomically
	// exposes the complete file and fails if any destination entry exists.
	if err := linkAt(claimDir, stage, watchDir, ref); err != nil {
		return "", &os.LinkError{Op: "link", Old: stage, New: ref, Err: err}
	}
	if err := watchDir.Sync(); err != nil {
		return "", err
	}
	if err := reservation.Mkdir(receipt, 0700); err != nil {
		return "", err
	}
	if err := claimDir.Sync(); err != nil {
		return "", err
	}
	if err := checkClaim(watch, claim, reservation); err != nil {
		return "", err
	}
	return ref, nil
}

func claimName(id uuid.UUID) string {
	return ".bonnyread-" + id.String()
}

func receiptName(digest [sha256.Size]byte) string {
	return fmt.Sprintf("published-%x", digest)
}

// Confirm only a durable receipt. The visible torrent may already be gone,
// or may be an unrelated collision if publication failed before the link.
func confirmReceipt(watch *os.Root, claim, receipt string) (err error) {
	defer func() {
		if err != nil {
			err = errors.Join(ErrIndeterminate, err)
		}
	}()
	reservation, err := openClaim(watch, claim)
	if err != nil {
		return err
	}
	defer reservation.Close()
	info, err := reservation.Lstat(receipt)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("invalid publication receipt")
	}
	dir, err := reservation.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := dir.Sync(); err != nil {
		return err
	}
	return checkClaim(watch, claim, reservation)
}

func openClaim(watch *os.Root, claim string) (*os.Root, error) {
	before, err := watch.Lstat(claim)
	if err != nil {
		return nil, err
	}
	if !before.IsDir() {
		return nil, errors.New("invalid publication claim")
	}
	reservation, err := watch.OpenRoot(claim)
	if err != nil {
		return nil, err
	}
	opened, err := reservation.Stat(".")
	if err == nil && os.SameFile(before, opened) {
		err = checkClaim(watch, claim, reservation)
	} else if err == nil {
		err = errors.New("publication claim changed")
	}
	if err != nil {
		reservation.Close()
		return nil, err
	}
	return reservation, nil
}

func checkClaim(watch *os.Root, claim string, reservation *os.Root) error {
	pinned, err := reservation.Stat(".")
	if err != nil {
		return err
	}
	current, err := watch.Lstat(claim)
	if err != nil {
		return err
	}
	if !os.SameFile(pinned, current) {
		return errors.New("publication claim changed")
	}
	return nil
}
