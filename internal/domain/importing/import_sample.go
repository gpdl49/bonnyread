package importing

import (
	"context"
	"errors"
	"time"

	store "github.com/gpdl49/bonnyread/internal/platform/store"

	"github.com/gpdl49/bonnyread/internal/domain/library/probe"

	importpipeline "github.com/gpdl49/bonnyread/internal/domain/importing/pipeline"
	libraryscan "github.com/gpdl49/bonnyread/internal/domain/library/scan"
	"github.com/gpdl49/bonnyread/internal/platform/node"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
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

const (
	// ProbeToolMissingDetail is the workflow detail of an import waiting
	// for a node with ffprobe.
	ProbeToolMissingDetail = "probe_tool_missing"
	// SampleOnlyDetail is the workflow detail of an import whose only file
	// is a sample.
	SampleOnlyDetail = "sample_only"
)

// SampleVerdict is what sample detection decided for an import's file.
type SampleVerdict struct {
	// detail is the refusal's workflow detail; "" lets the import go on.
	Detail string
	// wait says the refusal clears when a node with ffprobe runs the job.
	Wait bool
	// overrides are the overridable codes the reason policy accepted, which
	// import.completed records (DLD-085).
	Overrides []importpipeline.Code
}

// checkSample runs sample detection on an import's source file. expected
// is the items' expected runtime in minutes, 0 when unknown (DetectSample
// then uses Sonarr's 45-minute fallback).
func CheckSample(ctx context.Context, db *store.Store, probeSource func(context.Context, string) (libraryscan.MediaInfo, error), row *ent.Download, source string, special bool, expected int) (SampleVerdict, error) {
	in := importpipeline.SampleInput{Path: source, Special: special, ExpectedMinutes: expected}
	if importpipeline.DetectSample(in) == importpipeline.NotSample {
		return SampleVerdict{}, nil // specials, .flv and .strm need no probe
	}
	info, err := probeSource(ctx, source)
	switch {
	case ctx.Err() != nil:
		return SampleVerdict{}, ctx.Err()
	case errors.Is(err, probe.ErrSourceGone):
		// A replay after the source moved into the library; placement
		// verifies the published file or reports the source missing.
		return SampleVerdict{}, nil
	case errors.Is(err, probe.ErrNoProber):
		return SampleVerdict{Detail: ProbeToolMissingDetail, Wait: true}, nil
	case err == nil && info.RuntimeSeconds > 0:
		// A probe that reports no duration could not read the runtime; it
		// is indeterminate rather than Sonarr's zero-runtime sample.
		runtime := time.Duration(info.RuntimeSeconds * float64(time.Second))
		in.Runtime = &runtime
	}
	switch importpipeline.DetectSample(in) {
	case importpipeline.NotSample:
		return SampleVerdict{}, nil
	case importpipeline.IsSample:
		return SampleVerdict{Detail: SampleOnlyDetail}, nil
	}
	// DLD-086 step 1: an accepted overridable code re-runs the import with
	// the override; here the import simply goes on without the check.
	l, err := DecideRefusal(ctx, db.Catalog, row, string(importpipeline.SampleIndeterminate))
	if err != nil {
		return SampleVerdict{}, err
	}
	if l.Next == importpipeline.NextRerun && l.Code == importpipeline.SampleIndeterminate {
		return SampleVerdict{Overrides: l.Overrides}, nil
	}
	return SampleVerdict{Detail: string(importpipeline.SampleIndeterminate)}, nil
}

// probeWaitingImports reports imports waiting for ffprobe to the
// tool_missing health check as one capability queue (IMP-015). Their age is
// the oldest such Download's entry into the import phase.
func ProbeWaitingImports(ctx context.Context, db *store.Store) ([]node.WaitingQueue, error) {
	oldest, err := db.Catalog.Download.Query().
		Where(download.PhaseEQ(download.PhaseImporting), download.DetailEQ(ProbeToolMissingDetail), download.PhaseEnteredAtNotNil()).
		Order(download.ByPhaseEnteredAt()).First(ctx)
	if ent.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return []node.WaitingQueue{{Queue: node.ToolQueue("import", "ffprobe"), Age: time.Since(*oldest.PhaseEnteredAt)}}, nil
}
