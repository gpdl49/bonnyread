package downloads

import (
	"errors"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
)

const DetailReleaseUnavailable = "release_unavailable"

// ReleaseUnavailable reports whether the tracker refused this specific release.
func ReleaseUnavailable(err error) bool {
	var unavailable *acquisition.ErrReleaseUnavailable
	return errors.As(err, &unavailable)
}
