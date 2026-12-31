package tv

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"strings"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/extract"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/metainfo"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
)

func torrentPack(ctx context.Context, catalog *ent.Client, row *ent.Download) (*ent.Download, error) {
	if row.TorrentTarget == "" {
		return nil, nil
	}
	if row.Edges.TvPack != nil {
		return row, nil
	}
	pack, err := downloadrow.ReadTVPack(ctx, catalog, row.ID)
	if ent.IsNotFound(err) {
		return nil, nil
	}
	return pack, err
}

func packInfoHash(row *ent.Download) string {
	if row.ReleaseMetadata == nil {
		return ""
	}
	return evaluation.NormalInfoHash(row.ReleaseMetadata.Attributes["infohash"])
}

// packTorrentIdentity persists the verified hash with the only add intent.
// The advertised hash is checked when present. Metainfo can strengthen
// privacy without changing the seed minimums captured at reservation.
func packTorrentIdentity(row *ent.Download, data []byte, recoveredHash string) (string, func(context.Context, *store.Tx, *ent.Download) error, error) {
	hash, private := recoveredHash, row.Private
	if hash == "" {
		if magnet, ok := metainfo.MagnetHash(string(data)); ok {
			hash = magnet
		} else {
			verified, err := metainfo.Identify(bytes.NewReader(data))
			if err != nil {
				return "", nil, err
			}
			hash, private = verified.Hash, downloads.MergePrivate(private, verified.Private)
		}
	}
	if advertised := packInfoHash(row); advertised != "" && !strings.EqualFold(advertised, hash) {
		return "", nil, metainfo.ErrMismatch
	}
	return strings.ToLower(hash), func(ctx context.Context, tx *store.Tx, updated *ent.Download) error {
		captured, err := downloads.TorrentAddIdentity(ctx, tx.Catalog, row.ID)
		if err != nil {
			return err
		}
		if captured != "" && !strings.EqualFold(captured, hash) {
			return metainfo.ErrMismatch
		}
		if captured == "" {
			if err := tx.Catalog.DownloadEvent.Create().SetDownloadID(row.ID).SetType(downloads.TorrentAddIdentityEvent).
				SetReason(strings.ToLower(hash)).Exec(ctx); err != nil {
				return err
			}
		}
		if private == nil {
			return nil
		}
		updated.Private = private
		return tx.Catalog.Download.UpdateOneID(row.ID).SetPrivate(*private).Exec(ctx)
	}, nil
}

func (work *DownloadAttempt) validateTorrentPack(ctx context.Context, row *ent.Download) error {
	return work.search.db.Transact(ctx, func(tx *store.Tx) error {
		if err := work.checkFence(ctx, tx); err != nil {
			return err
		}
		source, err := managed.ReadIndexer(ctx, tx.Catalog, valueOf(row.IndexerID))
		if err != nil {
			return err
		}
		return work.search.validatePackSubmission(ctx, tx, row, source)
	})
}

func (work *DownloadAttempt) refuseTorrentPackSubmission(ctx context.Context, row *ent.Download, err error) error {
	if row.Edges.TvPack == nil {
		return err
	}
	var problem *Problem
	if PermanentFetchFailure(err) != "" || errors.Is(err, metainfo.ErrMismatch) || errors.Is(err, ErrPackStale) || errors.Is(err, ErrPackUnavailable) || errors.As(err, &problem) {
		return work.RecordObservation(ctx, row, store.TVObservation{Phase: download.PhaseFailed, Detail: "submission_revalidation_refused"}, "", 0)
	}
	return err
}

// Only a pack's category/marker directory or its own extraction directory
// may supply the planner. The relative path is pinned at handoff for replay.
func (work *DownloadAttempt) torrentPackDirectory(marker, storage string) (string, error) {
	if !filepath.IsAbs(storage) || filepath.Clean(storage) != storage {
		return "", ErrPackPayload
	}
	directory, err := filepath.Rel(work.downloadDir, storage)
	if err != nil || !validTorrentPackDirectory(marker, filepath.ToSlash(directory)) {
		return "", ErrPackPayload
	}
	files, ok := work.files.(interface {
		WalkDownload(string, fs.WalkDirFunc) error
	})
	if !ok {
		return "", ErrPackPayload
	}
	if err := files.WalkDownload(directory, func(_ string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return fs.SkipAll
	}); err == nil {
		return directory, nil
	}
	// A range can be a single multi-episode file. Verify its parent and exact
	// entry beneath this torrent's marker before using the existing pack walk.
	parent, name := filepath.Dir(directory), filepath.Base(directory)
	if !validTorrentPackDirectory(marker, filepath.ToSlash(parent)) {
		return "", ErrPackPayload
	}
	var regular bool
	if err := files.WalkDownload(parent, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == name {
			regular = entry.Type().IsRegular()
			return fs.SkipAll
		}
		if path != "." && entry.IsDir() {
			return fs.SkipDir
		}
		return nil
	}); err != nil || !regular {
		return "", ErrPackPayload
	}
	return parent, nil
}

func validTorrentPackDirectory(marker, directory string) bool {
	if !fs.ValidPath(directory) || strings.ContainsAny(directory, "\\\x00") {
		return false
	}
	owned := qbittorrent.Category + "/" + marker
	return directory == owned || strings.HasPrefix(directory, owned+"/") || directory == extract.StagingDirName+"/"+marker
}

func (work *DownloadAttempt) blockPackPayload(ctx context.Context, row *ent.Download, next store.TVObservation) error {
	next.Phase, next.Detail = download.PhaseImportBlocked, "unsafe_or_missing_payload"
	return work.RecordObservation(ctx, row, next, workflow.TVObserveAction, workflow.ObservationDelay)
}

func checkTorrentPackSpace(ctx context.Context, catalog *ent.Client, row *ent.Download, space evaluate.Space) error {
	reserve, err := downloads.MinimumFreeBytes(ctx, catalog)
	if err != nil {
		return err
	}
	if short, _ := evaluate.SpaceShortfall(space, valueOf(row.ReleaseSizeBytes), reserve); short {
		return downloads.ErrMinimumFreeSpace
	}
	return nil
}
