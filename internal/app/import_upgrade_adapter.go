package app

import (
	"context"
)

func (work attempt) cleanRetired(ctx context.Context) error {
	if work.job.Args.ItemID != 0 {
		// A movie root must not change meanwhile.
		return work.movieAttempt().CleanRetired(ctx)
	}
	return work.tvAttempt().CleanRetired(ctx)
}
