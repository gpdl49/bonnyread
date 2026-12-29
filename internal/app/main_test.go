package app

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/library/scan"
)

// runtimeProber reports a fixed runtime for every file, so import sample
// detection (IMP-031) passes the fixtures' placeholder payloads without
// ffprobe on the build host.
type runtimeProber struct{ seconds float64 }

func (p runtimeProber) Probe(context.Context, string) (libraryscan.MediaInfo, error) {
	return libraryscan.MediaInfo{RuntimeSeconds: p.seconds}, nil
}

// unreadableProber fails every probe. An import then finds the runtime
// indeterminate, accepts it by default and caches nothing, so a later
// library probe of the same file still runs.
type unreadableProber struct{}

func (unreadableProber) Probe(context.Context, string) (libraryscan.MediaInfo, error) {
	return libraryscan.MediaInfo{}, errors.New("synthetic unreadable runtime")
}

func TestMain(m *testing.M) {
	findImportProber = func() libraryscan.Prober { return runtimeProber{seconds: 3600} }
	os.Exit(m.Run())
}
