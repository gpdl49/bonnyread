package downloads

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"
	"github.com/gpdl49/bonnyread/internal/platform/health"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

var ErrMinimumFreeSpace = errors.New("MinimumFreeSpace")

type downloaderSpace interface {
	AvailableBytes(context.Context) (*int64, error)
}

func DownloadSpace(ctx context.Context, downloader any) evaluate.Space {
	sample := evaluate.Space{Location: "downloadClient"}
	if client, ok := downloader.(downloaderSpace); ok {
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		if available, err := client.AvailableBytes(ctx); err == nil && available != nil && *available >= 0 {
			sample.Available = available
		}
	}
	return sample
}

func ImportSpaceCheck(read func(*os.Root) (*int64, error), size, reserve int64) func(*os.Root) error {
	return func(dir *os.Root) error {
		available, err := read(dir)
		if err != nil {
			return fmt.Errorf("read library free space: %w", err)
		}
		short, required := evaluate.SpaceShortfall(evaluate.Space{Available: available}, size, reserve)
		if short {
			return fmt.Errorf("%w: %d bytes available, %d bytes required", ErrMinimumFreeSpace, *available, required)
		}
		return nil
	}
}

func SetMinimumFreeBytes(ctx context.Context, tx *store.Tx, reserve int64) error {
	if _, err := tx.Catalog.EvaluationSettings.UpdateOneID(MovieSpaceSettings).SetMinimumFreeBytes(reserve).Save(ctx); ent.IsNotFound(err) {
		if err := tx.Catalog.EvaluationSettings.Create().SetID(MovieSpaceSettings).SetMinimumFreeBytes(reserve).Exec(ctx); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	return nil
}

type torrentSpaceKey struct{}

func WithTorrentSpace(ctx context.Context, downloadDir string, connect func(context.Context) (*torrenttransport.Connection, error),
	availableDirectoryBytes func(*os.Root) (*int64, error)) context.Context {
	connection, err := connect(ctx)
	if err != nil || connection == nil {
		return ctx
	}
	probe, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	sample := evaluate.Space{Location: "downloadClient"}
	space, err := connection.Adapter.FreeSpace(probe)
	if err == nil && health.SameFilesystem(space.SavePath, downloadDir) {
		sample.Available = space.Available
	}
	if sample.Available == nil {
		if root, err := os.OpenRoot(downloadDir); err == nil {
			sample.Available, _ = availableDirectoryBytes(root)
			root.Close()
		}
	}
	return context.WithValue(ctx, torrentSpaceKey{}, sample)
}

func TorrentEvaluationTarget(ctx context.Context, target evaluate.Target, protocol string) evaluate.Target {
	if protocol != "torrent" || len(target.FreeSpace) == 0 {
		return target
	}
	target.FreeSpace = append([]evaluate.Space{TorrentSpace(ctx)}, target.FreeSpace[1:]...)
	return target
}

func TorrentSpace(ctx context.Context) evaluate.Space {
	if sample, ok := ctx.Value(torrentSpaceKey{}).(evaluate.Space); ok {
		return sample
	}
	return evaluate.Space{Location: "downloadClient"}
}
