package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"

	"github.com/google/uuid"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/kinds/tv"

	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
)

type pausedPackIO struct {
	mediaRoots
	phase           string
	paused, release chan struct{}
	published       atomic.Bool
}

func (roots *pausedPackIO) pause(ctx context.Context) error {
	close(roots.paused)
	select {
	case <-roots.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (roots *pausedPackIO) Inspect(ctx context.Context, path string) (placement.Fingerprint, error) {
	if roots.phase == "hash" {
		if err := roots.pause(ctx); err != nil {
			return placement.Fingerprint{}, err
		}
	}
	return roots.mediaRoots.Inspect(ctx, path)
}

func (roots *pausedPackIO) Commit(ctx context.Context, effect placement.Effect) (placement.Transfer, error) {
	if roots.phase == "copy" {
		effect.Methods = []placement.Method{placement.MethodCopy}
		check := effect.BeforeCopy
		effect.BeforeCopy = func(dir *os.Root) error {
			if err := check(dir); err != nil {
				return err
			}
			return roots.pause(ctx)
		}
	}
	if roots.phase == "publication" {
		before := effect.BeforePublish
		effect.BeforePublish = func(published bool) error {
			if err := before(published); err != nil {
				return err
			}
			return roots.pause(ctx)
		}
	}
	transfer, err := roots.mediaRoots.Commit(ctx, effect)
	if err == nil {
		roots.published.Store(true)
	}
	return transfer, err
}

func (roots *pausedPackIO) OpenPackLibrary(path string, marker uuid.UUID) (*os.Root, error) {
	if roots.phase == "cleanup" && roots.published.Load() {
		if err := roots.pause(context.Background()); err != nil {
			return nil, err
		}
	}
	return roots.mediaRoots.OpenPackLibrary(path, marker)
}

func TestTVPackImportLeavesCatalogWritable(t *testing.T) {
	for _, test := range []struct {
		name, phase string
		supersede   bool
	}{
		{name: "hash", phase: "hash"},
		{name: "copy", phase: "copy"},
		{name: "publication", phase: "publication"},
		{name: "cleanup", phase: "cleanup"},
		{name: "superseded during copy", phase: "copy", supersede: true},
		{name: "superseded during publication", phase: "publication", supersede: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
				f, ctx := readyPackFixture(t, database, 2)
				f.finish("Harbor.Signal.S01E02.mkv")
				s := f.app.store
				job := startPackImport(t, s, queueImportPack(t, f.app, ctx, f.pack.ID), f.pack.ID)
				roots := &pausedPackIO{mediaRoots: f.app.files, phase: test.phase, paused: make(chan struct{}), release: make(chan struct{})}
				f.app.files = roots
				imported := make(chan error, 1)
				go func() { imported <- (tv.NewPackImportWorker(f.app.tvPacks)).Work(f.workCtx, job) }()
				resume := sync.OnceFunc(func() { close(roots.release) })
				t.Cleanup(func() {
					resume()
					<-imported
				})
				select {
				case <-roots.paused:
				case err := <-imported:
					imported <- err
					t.Fatalf("import ended before %s: %v", test.phase, err)
				case <-time.After(10 * time.Second):
					t.Fatalf("import did not reach %s", test.phase)
				}

				written := make(chan error, 1)
				go func() {
					if test.supersede {
						_, err := s.Claim(ctx, "tv_pack_import:"+f.pack.ID, job.JobRow)
						written <- err
						return
					}
					written <- s.Transact(ctx, func(tx *store.Tx) error {
						return tx.Catalog.RootFolder.UpdateOneID(tv.MonitoringRootID).AddVersion(1).Exec(ctx)
					})
				}()
				select {
				case err := <-written:
					f.must(err)
				case <-time.After(3 * time.Second):
					resume()
					<-written
					t.Fatalf("catalog write waited for pack %s", test.phase)
				}
				resume()
				err := <-imported
				imported <- err
				if test.supersede {
					if !errors.Is(err, store.ErrStaleClaim) {
						t.Fatalf("superseded import returned %v, want stale claim", err)
					}
					op := s.Catalog.TVPackPlacement.Query().OnlyX(ctx)
					dst := filepath.Join(f.library, filepath.FromSlash(op.LibraryPath))
					entries, err := os.ReadDir(filepath.Dir(dst))
					f.must(err)
					_, destinationErr := os.Lstat(dst)
					if test.phase == "copy" && len(entries) != 0 || !errors.Is(destinationErr, os.ErrNotExist) ||
						op.FileID != nil || pendingPackClaims(ctx, s.Catalog) != 1 {
						t.Fatalf("stale import changed the placement or its claims: %v, %v", entries, op)
					}
					return
				}
				f.must(err)
				if got := s.Catalog.Download.GetX(ctx, f.pack.ID).Phase; got != download.PhaseImported {
					t.Fatalf("pack phase = %s, want imported", got)
				}
			})
		})
	}
}
