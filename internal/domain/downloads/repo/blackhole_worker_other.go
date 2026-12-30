//go:build !darwin && !linux

package repo

import (
	"context"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"

	"github.com/google/uuid"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/blackhole"
)

func PinBlackholeRoot(string) (blackhole.FileID, error) {
	return blackhole.FileID{}, blackhole.ErrUnsupportedPlatform
}

type BlackholeWorker struct{}

func OpenBlackholeWorker(*store.Store, context.Context, BlackholeBinding, model.BlackholeOwner, uuid.UUID, store.Fence, *rivertype.JobRow) (*BlackholeWorker, error) {
	return nil, blackhole.ErrUnsupportedPlatform
}

func (*BlackholeWorker) Started(context.Context) (bool, error) {
	return false, blackhole.ErrUnsupportedPlatform
}

func (*BlackholeWorker) Submit(context.Context, []byte, time.Duration) error {
	return blackhole.ErrUnsupportedPlatform
}

func (*BlackholeWorker) Poll(context.Context) (string, error) {
	return "", blackhole.ErrUnsupportedPlatform
}

func (*BlackholeWorker) SubmitMagnet(context.Context, string, time.Duration) error {
	return blackhole.ErrUnsupportedPlatform
}
