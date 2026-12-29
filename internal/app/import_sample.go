package app

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/importing/pipeline"
	"github.com/gpdl49/bonnyread/internal/domain/library/scan"
	"github.com/gpdl49/bonnyread/internal/platform/node"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/proberesult"
)

// Sample detection at import (06-import.md IMP-015, IMP-031; D31). Movie
// and TV episode imports probe the journaled source before any upgrade or
// duplicate check. A file under its expected runtime's tier minimum is a
// sample, and a single-file import that is a sample has no media files. A
// runtime that cannot be read is SampleIndeterminate, which the reason
// policy accepts by default (DLD-085). When this node has no ffprobe and no
// cached result exists, the import waits (transient ProbeFailed with
// tool_missing), and the tool_missing health check names ffprobe once no
// live worker has it.

// errSourceGone reports that an import's source file no longer exists.
var errSourceGone = errors.New("import source is gone")

const (
	// probeToolMissingDetail is the workflow detail of an import waiting
	// for a node with ffprobe.
	probeToolMissingDetail = "probe_tool_missing"
	// sampleOnlyDetail is the workflow detail of an import whose only file
	// is a sample.
	sampleOnlyDetail = "sample_only"
)

// findImportProber returns this node's ffprobe, or nil. Tests replace it.
var findImportProber = func() libraryscan.Prober { return libraryscan.FindFFprobe() }

// sampleVerdict is what sample detection decided for an import's file.
type sampleVerdict struct {
	// detail is the refusal's workflow detail; "" lets the import go on.
	detail string
	// wait says the refusal clears when a node with ffprobe runs the job.
	wait bool
	// overrides are the overridable codes the reason policy accepted, which
	// import.completed records (DLD-085).
	overrides []importpipeline.Code
}

// checkSample runs sample detection on an import's source file. expected
// is the items' expected runtime in minutes, 0 when unknown (DetectSample
// then uses Sonarr's 45-minute fallback).
func (app *App) checkSample(ctx context.Context, row *ent.Download, source string, special bool, expected int) (sampleVerdict, error) {
	in := importpipeline.SampleInput{Path: source, Special: special, ExpectedMinutes: expected}
	if importpipeline.DetectSample(in) == importpipeline.NotSample {
		return sampleVerdict{}, nil // specials, .flv and .strm need no probe
	}
	info, err := app.probeSource(ctx, source)
	switch {
	case ctx.Err() != nil:
		return sampleVerdict{}, ctx.Err()
	case errors.Is(err, errSourceGone):
		// A replay after the source moved into the library; placement
		// verifies the published file or reports the source missing.
		return sampleVerdict{}, nil
	case errors.Is(err, errNoProber):
		return sampleVerdict{detail: probeToolMissingDetail, wait: true}, nil
	case err == nil && info.RuntimeSeconds > 0:
		// A probe that reports no duration could not read the runtime; it
		// is indeterminate rather than Sonarr's zero-runtime sample.
		runtime := time.Duration(info.RuntimeSeconds * float64(time.Second))
		in.Runtime = &runtime
	}
	switch importpipeline.DetectSample(in) {
	case importpipeline.NotSample:
		return sampleVerdict{}, nil
	case importpipeline.IsSample:
		return sampleVerdict{detail: sampleOnlyDetail}, nil
	}
	// DLD-086 step 1: an accepted overridable code re-runs the import with
	// the override; here the import simply goes on without the check.
	l, err := decideRefusal(ctx, app.store.Catalog, row, string(importpipeline.SampleIndeterminate))
	if err != nil {
		return sampleVerdict{}, err
	}
	if l.Next == importpipeline.NextRerun && l.Code == importpipeline.SampleIndeterminate {
		return sampleVerdict{overrides: l.Overrides}, nil
	}
	return sampleVerdict{detail: string(importpipeline.SampleIndeterminate)}, nil
}

// probeSource returns the VideoProber result for an import's source file,
// relative to the download directory as placement reads it, through the
// probe cache (IMP-010–012). A hardlinked import keeps the
// ContentKey, so the library scan later reads the same row.
func (app *App) probeSource(ctx context.Context, source string) (libraryscan.MediaInfo, error) {
	if !filepath.IsLocal(source) || app.downloadDir == "" {
		return libraryscan.MediaInfo{}, errors.New("import source is not inside the download directory")
	}
	dir, err := os.OpenRoot(app.downloadDir)
	if err != nil {
		return libraryscan.MediaInfo{}, err
	}
	defer dir.Close()
	entry, ok, err := libraryscan.Stat(dir, source)
	if errors.Is(err, fs.ErrNotExist) || err == nil && !ok {
		return libraryscan.MediaInfo{}, errSourceGone
	}
	if err != nil {
		return libraryscan.MediaInfo{}, err
	}
	source = filepath.Join(app.downloadDir, source)
	key, err := libraryscan.ContentKey(source, entry)
	if err != nil {
		return libraryscan.MediaInfo{}, err
	}
	cached, err := app.store.Catalog.ProbeResult.Query().Where(proberesult.ContentKeyEQ(key)).Only(ctx)
	switch {
	case err == nil && cached.SchemaVersion >= libraryscan.ProbeSchemaVersion:
		var info libraryscan.MediaInfo
		if err := json.Unmarshal(cached.Result, &info); err == nil {
			return info, nil
		}
	case err != nil && !ent.IsNotFound(err):
		return libraryscan.MediaInfo{}, err
	}
	if app.scans == nil || app.scans.importProber == nil {
		return libraryscan.MediaInfo{}, errNoProber
	}
	info, err := app.scans.importProber.Probe(ctx, source)
	if err != nil {
		return libraryscan.MediaInfo{}, err
	}
	return info, app.storeProbe(ctx, key, cached, info)
}

// storeProbe writes a probe result for key, replacing a stale row. Two
// nodes that miss at once both probe; the unique key keeps one row.
func (app *App) storeProbe(ctx context.Context, key string, cached *ent.ProbeResult, info libraryscan.MediaInfo) error {
	data, err := json.Marshal(info)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	update := func() error {
		return app.store.Catalog.ProbeResult.Update().Where(proberesult.ContentKeyEQ(key)).
			SetSchemaVersion(libraryscan.ProbeSchemaVersion).SetResult(data).SetProbedAt(now).Exec(ctx)
	}
	if cached != nil {
		return update()
	}
	err = app.store.Catalog.ProbeResult.Create().SetContentKey(key).SetSchemaVersion(libraryscan.ProbeSchemaVersion).
		SetResult(data).SetProbedAt(now).Exec(ctx)
	if ent.IsConstraintError(err) {
		return update()
	}
	return err
}

// probeWaitingImports reports imports waiting for ffprobe to the
// tool_missing health check as one capability queue (IMP-015). Their age is
// the oldest such Download's last change.
func (app *App) probeWaitingImports(ctx context.Context) ([]node.WaitingQueue, error) {
	oldest, err := app.store.Catalog.Download.Query().
		Where(download.PhaseEQ(download.PhaseImporting), download.DetailEQ(probeToolMissingDetail), download.UpdatedAtNotNil()).
		Order(download.ByUpdatedAt()).First(ctx)
	if ent.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return []node.WaitingQueue{{Queue: node.ToolQueue("import", "ffprobe"), Age: time.Since(*oldest.UpdatedAt)}}, nil
}
