package app

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"time"

	"github.com/riverqueue/river"
	"golang.org/x/sys/unix"

	"github.com/gpdl49/bonnyread/internal/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
	"github.com/gpdl49/bonnyread/internal/nzbfast"
	"github.com/gpdl49/bonnyread/internal/store"
	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/store/ent/download"
)

const movieSpaceSettings = "movie"

var errMinimumFreeSpace = errors.New("MinimumFreeSpace")

type downloaderSpace interface {
	AvailableBytes(context.Context) (*int64, error)
}

func (app *App) downloadSpace(ctx context.Context) evaluate.Space {
	sample := evaluate.Space{Location: "downloadClient"}
	if client, ok := app.downloader.(downloaderSpace); ok {
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		if available, err := client.AvailableBytes(ctx); err == nil && available != nil && *available >= 0 {
			sample.Available = available
		}
	}
	return sample
}

func availableDirectoryBytes(dir *os.Root) (*int64, error) {
	file, err := dir.Open(".")
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var stat unix.Statfs_t
	if err := unix.Fstatfs(int(file.Fd()), &stat); err != nil {
		return nil, err
	}
	if stat.Bsize <= 0 {
		return nil, errors.New("filesystem reported invalid block size")
	}
	blocks, blockSize := uint64(stat.Bavail), uint64(stat.Bsize)
	free := int64(min(blocks, math.MaxInt64/blockSize) * blockSize)
	return &free, nil
}

func movieSpaceSnapshot(ctx context.Context, catalog *ent.Client, download evaluate.Space) ([]evaluate.Space, int64, error) {
	reserve, err := minimumFreeBytes(ctx, catalog)
	if err != nil {
		return nil, 0, err
	}
	library := evaluate.Space{Location: "library"}
	root, err := defaultMovieRoot(ctx, catalog)
	switch {
	case err == nil:
		_, library.Available = inspectRoot(root)
	case !ent.IsNotFound(err):
		return nil, 0, err
	}
	return []evaluate.Space{download, library}, reserve, nil
}

func minimumFreeBytes(ctx context.Context, catalog *ent.Client) (int64, error) {
	row, err := catalog.EvaluationSettings.Get(ctx, movieSpaceSettings)
	if ent.IsNotFound(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return row.MinimumFreeBytes, nil
}

func (app *App) GetFreeSpaceSettings(ctx context.Context) (gen.FreeSpaceSettings, error) {
	n, err := minimumFreeBytes(ctx, app.store.Catalog)
	return gen.FreeSpaceSettings{MinimumFreeBytes: n}, err
}

func (app *App) ReplaceFreeSpaceSettings(ctx context.Context, input gen.FreeSpaceSettings) (gen.FreeSpaceSettings, error) {
	if input.MinimumFreeBytes < 0 || input.MinimumFreeBytes > 1<<53-1 {
		return gen.FreeSpaceSettings{}, problem(http.StatusUnprocessableEntity, "invalid_free_space", "Enter a valid non-negative byte reserve.")
	}
	err := app.transact(ctx, func(tx *store.Tx, audit *auditLog) error {
		if _, err := tx.Catalog.EvaluationSettings.UpdateOneID(movieSpaceSettings).SetMinimumFreeBytes(input.MinimumFreeBytes).Save(ctx); ent.IsNotFound(err) {
			if err := tx.Catalog.EvaluationSettings.Create().SetID(movieSpaceSettings).SetMinimumFreeBytes(input.MinimumFreeBytes).Exec(ctx); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
		return audit.record(auditRecord{action: "free_space.updated", targetType: "evaluation_settings", targetID: movieSpaceSettings,
			outcome: auditevent.OutcomeOk, diff: map[string]any{"minimumFreeBytes": input.MinimumFreeBytes}})
	})
	return input, err
}

func importSpaceCheck(read func(*os.Root) (*int64, error), size, reserve int64) func(*os.Root) error {
	return func(dir *os.Root) error {
		available, err := read(dir)
		if err != nil {
			return fmt.Errorf("read library free space: %w", err)
		}
		short, required := evaluate.SpaceShortfall(evaluate.Space{Available: available}, size, reserve)
		if short {
			return fmt.Errorf("%w: %d bytes available, %d bytes required", errMinimumFreeSpace, *available, required)
		}
		return nil
	}
}

func (work attempt) importSpaceRetry(ctx context.Context, row *ent.Download) error {
	delay, ok := importRetryDelay(time.Since(work.job.CreatedAt))
	if !ok {
		return work.recordAndFollow(ctx, row, nzbfast.Observation{Phase: "import_blocked", Detail: errMinimumFreeSpace.Error()}, nil, "", 0)
	}
	if row.Detail != errMinimumFreeSpace.Error() {
		err := work.app.store.Transact(ctx, func(tx *store.Tx) error {
			if err := work.app.store.CheckFence(ctx, tx, work.fence, work.job.JobRow); err != nil {
				return err
			}
			if err := tx.Catalog.Download.UpdateOneID(row.ID).Where(download.VersionEQ(row.Version), download.PhaseEQ(row.Phase)).
				SetDetail(errMinimumFreeSpace.Error()).AddVersion(1).Exec(ctx); err != nil {
				return err
			}
			return publishChange(ctx, tx, "activity", "download", row.ID, "updated", row.Version+1)
		})
		if err != nil {
			return err
		}
	}
	// Snooze the same job. Enqueuing an import while it runs hits its
	// per-movie dedupe policy and would leave no follow-up.
	return river.JobSnooze(delay)
}

// importRetryDelay spaces the attempts of an import that waits for the
// library. It returns false after a day.
func importRetryDelay(elapsed time.Duration) (time.Duration, bool) {
	const limit = 24 * time.Hour
	delay := time.Minute
	switch {
	case elapsed >= limit:
		return 0, false
	case elapsed >= time.Hour:
		delay = time.Hour
	case elapsed >= 15*time.Minute:
		delay = 15 * time.Minute
	case elapsed >= 5*time.Minute:
		delay = 5 * time.Minute
	}
	return min(delay, limit-elapsed), true
}
