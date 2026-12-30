package app

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/domain/importing"
	libraryscan "github.com/gpdl49/bonnyread/internal/domain/library/scan"
	"github.com/gpdl49/bonnyread/internal/platform/node"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

// findImportProber returns this node's ffprobe, or nil. Tests replace it.
var findImportProber = func() libraryscan.Prober { return libraryscan.FindFFprobe() }

func (app *App) checkSample(ctx context.Context, row *ent.Download, source string, special bool, expected int) (importing.SampleVerdict, error) {
	return importing.CheckSample(ctx, app.store, app.probeSource, row, source, special, expected)
}

func (app *App) probeWaitingImports(ctx context.Context) ([]node.WaitingQueue, error) {
	return importing.ProbeWaitingImports(ctx, app.store)
}
