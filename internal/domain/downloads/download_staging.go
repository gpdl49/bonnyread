package downloads

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/housekeeping"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/extract"
	dlhousekeeping "github.com/gpdl49/bonnyread/internal/domain/downloads/housekeeping"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/processing"
	"github.com/gpdl49/bonnyread/internal/platform/metrics/series"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/processingrule"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// Extraction and the external processing hold sit between a settled client
// completion and the import hand-off (05-downloads §10, §11). Both movie and
// TV downloads pass through settleCompletion; the payload the importer then
// reads is the staging directory, inside the download root so placement can
// read it, and on its filesystem.
const (
	// extractAction extracts a payload, or copies it into the working
	// directory of a processing hold, on the io queue (DLD-072).
	ExtractAction = "extract"
	// processingResumeAction applies a resolved processing hold.
	ProcessingResumeAction = "processing_resume"
	// processingTimeoutAction applies a hold's on_timeout at its deadline.
	ProcessingTimeoutAction = "processing_timeout"
	// extractQueue runs extraction with parallelism 1 per node (DLD-072).
	ExtractQueue = store.IOQueue
	// extractTimeout bounds one extraction or working-directory copy.
	ExtractTimeout = 6 * time.Hour
	// diskFullRetry is how often an extraction blocked on disk space retries.
	diskFullRetry = 15 * time.Minute
)

// Typed details of the staging workflow.
const (
	DetailExtracting       = "extracting"
	DetailExtracted        = "extracted"
	DetailProcessingStage  = "processing_staging"
	detailStaged           = "staged"
	DetailManualFail       = "processing_user_failed"
	ProcessingManualImport = "released by a user"
	ProcessingManualFail   = "failed by a user"
)

// releaseNeutralFailures are failure details that say nothing about the
// release, so they never blocklist: an extraction I/O error that ran out of
// retries and processing-hold outcomes (DLD-073, DLD-079, DLD-080).
var ReleaseNeutralFailures = []string{string(extract.ReasonIO), processing.DetailFailed, processing.DetailTimeout, DetailManualFail}

// staging is the bonnyread-owned staging root inside the download root.
func (staging *Staging) Layout() extract.Staging {
	return extract.Staging{Root: filepath.Join(staging.root, extract.StagingDirName)}
}

// staged reports whether a payload path is inside the staging root.
func (staging *Staging) Contains(path string) bool {
	if path == "" || !filepath.IsAbs(path) {
		return false
	}
	return stagingWithin(staging.Layout().Root, filepath.Clean(path))
}

// payloadPath approves a client's absolute output path: it must exist inside
// the download root and outside the staging root.
func (staging *Staging) PayloadPath(storage string) (string, bool) {
	if storage == "" || !filepath.IsAbs(storage) || filepath.Clean(storage) != storage || staging.Contains(storage) {
		return "", false
	}
	root, err := filepath.EvalSymlinks(staging.root)
	if err != nil {
		return "", false
	}
	resolved, err := filepath.EvalSymlinks(storage)
	if err != nil || !stagingWithin(root, resolved) {
		return "", false
	}
	return storage, true
}

func stagingWithin(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != "." && filepath.IsLocal(rel)
}

// settleCompletion decides what follows a settled client completion
// (DLD-068, DLD-076). It reports true when it took over the job: the
// download moved to extracting, was queued for a processing hold, continued
// from its existing staging directory, or is already in one of those phases.
// It reports false when the existing import hand-off should continue.
func (work *StagingAttempt) SettleCompletion(ctx context.Context, row *ent.Download, storage string) (bool, error) {
	// The staging workflow itself continues to import with the staging
	// directory; a journaled import keeps its plan.
	if work.staging.Contains(storage) || row.LibraryPath != "" {
		return false, nil
	}
	// A client observation while the download is extracting or held is
	// stale: the extract and processing jobs own those phases (DLD-044).
	if row.Phase == download.PhaseExtracting || row.Phase == download.PhaseProcessing {
		return true, work.complete(ctx, func(*store.Tx) error { return nil })
	}
	if row.StagingPath != "" && work.staging.Contains(row.StagingPath) {
		if info, err := os.Stat(row.StagingPath); err == nil && info.IsDir() {
			return true, work.resumeStaged(ctx, row, detailStaged)
		}
	}
	payload, ok := work.staging.PayloadPath(storage)
	if !ok {
		return false, nil
	}
	kind := work.kind
	// NZBFast repairs and unpacks itself; torrent clients do not (DLD-068).
	unpacks := work.targetClient == "" && row.TorrentTarget == ""
	if extract.Needed(extract.ModeAuto, unpacks, extract.Find(payload, kind)) && downloadrow.DownloadPhaseAllowed(row.Phase, download.PhaseExtracting) {
		return true, work.queueExtract(ctx, row, payload, download.PhaseExtracting, DetailExtracting)
	}
	if _, ok, err := matchProcessingRule(ctx, work.store.Catalog, row, kind); err != nil {
		return true, err
	} else if ok && downloadrow.DownloadPhaseAllowed(row.Phase, download.PhaseProcessing) && len(work.holdSources(payload, kind)) > 0 {
		// The copy into the working directory runs on the io queue; the
		// download keeps its phase until the hold starts.
		return true, work.queueExtract(ctx, row, payload, row.Phase, DetailProcessingStage)
	}
	return false, nil
}

// queueExtract records the payload path, moves to phase and enqueues the
// extract job in one transaction (DLD-043).
func (work *StagingAttempt) queueExtract(ctx context.Context, row *ent.Download, payload string, phase download.Phase, detail string) error {
	return work.complete(ctx, func(tx *store.Tx) error {
		n, err := tx.Catalog.Download.Update().Where(download.IDEQ(row.ID), download.VersionEQ(row.Version), download.PhaseEQ(row.Phase)).
			SetPhase(phase).SetDetail(detail).SetOutputPath(payload).SetExtractAttempts(0).AddVersion(1).Save(ctx)
		if err != nil {
			return err
		}
		if n == 0 {
			return downloadrow.ErrDownloadMoved
		}
		if err := work.publish(ctx, tx, row, row.Version+1); err != nil {
			return err
		}
		return work.enqueue(ctx, tx, ExtractAction, &row.TorrentTarget, 0)
	})
}

// extractPayload runs the extract job: an extraction attempt for a download
// in extracting, or the working-directory copy of a processing hold.
func (work *StagingAttempt) ExtractPayload(ctx context.Context) error {
	row, err := work.store.Catalog.Download.Get(ctx, work.target)
	if ent.IsNotFound(err) {
		return river.JobCancel(errors.New("download no longer exists"))
	}
	if err != nil {
		return err
	}
	kind := work.kind
	switch {
	case row.Phase == download.PhaseExtracting,
		row.Phase == download.PhaseImportBlocked && row.Detail == string(extract.ReasonDiskFull) && row.OutputPath != "":
	case row.Detail == DetailProcessingStage && downloadrow.DownloadPhaseAllowed(row.Phase, download.PhaseProcessing):
		rule, ok, err := matchProcessingRule(ctx, work.store.Catalog, row, kind)
		if err != nil {
			return err
		}
		if !ok {
			// The rule went away meanwhile: import the client's payload.
			return work.continueImport(ctx, row, row.OutputPath, detailStaged)
		}
		return work.enterProcessing(ctx, row, rule, kind, false)
	default:
		return work.complete(ctx, func(*store.Tx) error { return nil })
	}
	payload, ok := work.staging.PayloadPath(row.OutputPath)
	if !ok {
		return work.extractFailed(ctx, row, &extract.Error{Reason: extract.ReasonUnsupported, Err: errors.New("the payload is outside the download root")})
	}
	reserve, err := MinimumFreeBytes(ctx, work.store.Catalog)
	if err != nil {
		return err
	}
	started := time.Now()
	result, err := extract.Run(ctx, extract.Request{
		ID: row.ID, Payload: payload, Kind: kind, Staging: work.staging.Layout(),
		Passwords: extract.Passwords("", nil, row.ReleaseTitle), Limits: extract.DefaultLimits(kind),
		Reserve: uint64(max(reserve, 0)),
	})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	series.DownloadExtracted(int64(result.Bytes), time.Since(started), err != nil)
	if err != nil {
		return work.extractFailed(ctx, row, err)
	}
	series.DownloadLeftPhase(string(download.PhaseExtracting), time.Since(started))
	updated, err := work.recordStaging(ctx, row, result.Dir)
	if err != nil {
		return err
	}
	if updated.Phase == download.PhaseExtracting {
		rule, ok, err := matchProcessingRule(ctx, work.store.Catalog, updated, kind)
		if err != nil {
			return err
		}
		if ok {
			return work.enterProcessing(ctx, updated, rule, kind, true)
		}
	}
	return work.resumeStaged(ctx, updated, DetailExtracted)
}

// recordStaging stores the staging directory before the hand-off, so a
// retried import reads it instead of extracting again.
func (work *StagingAttempt) recordStaging(ctx context.Context, row *ent.Download, dir string) (*ent.Download, error) {
	var updated *ent.Download
	err := work.store.Transact(ctx, func(tx *store.Tx) error {
		if err := work.store.CheckFence(ctx, tx, work.fence, work.attempt); err != nil {
			return err
		}
		var err error
		updated, err = tx.Catalog.Download.UpdateOneID(row.ID).Where(download.VersionEQ(row.Version), download.PhaseEQ(row.Phase)).
			SetStagingPath(dir).AddVersion(1).Save(ctx)
		return err
	})
	return updated, err
}

// extractFailed applies the DLD-073 handling of a typed extraction error.
func (work *StagingAttempt) extractFailed(ctx context.Context, row *ent.Download, failure error) error {
	reason := extract.ReasonOf(failure)
	if reason == extract.ReasonIO && int(row.ExtractAttempts) < len(extract.RetryDelays) {
		delay := extract.RetryDelays[row.ExtractAttempts]
		return work.complete(ctx, func(tx *store.Tx) error {
			n, err := tx.Catalog.Download.Update().Where(download.IDEQ(row.ID), download.VersionEQ(row.Version), download.PhaseEQ(row.Phase)).
				SetDetail(string(reason)).AddExtractAttempts(1).AddVersion(1).Save(ctx)
			if err != nil {
				return err
			}
			if n == 0 {
				return downloadrow.ErrDownloadMoved
			}
			return work.enqueue(ctx, tx, ExtractAction, nil, delay)
		})
	}
	if err := work.publishStagingEvent(ctx, contract.ExtractionFailed, row, string(reason)); err != nil {
		return err
	}
	phase := download.PhaseFailed
	switch reason.Class() {
	case extract.ClassNeedsUser:
		phase = download.PhaseImportBlocked
	case extract.ClassTransient:
		if reason == extract.ReasonDiskFull {
			phase = download.PhaseImportBlocked
		}
	}
	if row.Phase == download.PhaseImportBlocked && phase == download.PhaseImportBlocked {
		// Still no space: try again later without a new notification.
		return work.complete(ctx, func(tx *store.Tx) error {
			return work.enqueue(ctx, tx, ExtractAction, nil, diskFullRetry)
		})
	}
	next, delay := "", time.Duration(0)
	if reason == extract.ReasonDiskFull {
		next, delay = ExtractAction, diskFullRetry
	}
	return work.leaveHold(ctx, row, phase, string(reason), next, delay)
}

// resumeStaged hands the staging directory to the importer.
func (work *StagingAttempt) resumeStaged(ctx context.Context, row *ent.Download, detail string) error {
	return work.continueImport(ctx, row, row.StagingPath, detail)
}

// holdSources lists the payload's media files to copy into a working
// directory (DLD-077). Samples are left out.
func (work *StagingAttempt) holdSources(payload, kind string) []processing.Source {
	info, err := os.Stat(payload)
	if err != nil {
		return nil
	}
	var sources []processing.Source
	if !info.IsDir() {
		if info.Mode().IsRegular() && work.classify(info.Name(), kind) == "media" {
			sources = append(sources, processing.Source{Path: payload, Rel: info.Name(), Class: "media"})
		}
		return sources
	}
	_ = filepath.WalkDir(payload, func(name string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(payload, name)
		if err != nil || work.classify(rel, kind) != "media" {
			return nil
		}
		sources = append(sources, processing.Source{Path: name, Rel: rel, Class: "media"})
		return nil
	})
	return sources
}

// matchProcessingRule returns the processing rule that holds the download,
// if any (DLD-076).
func matchProcessingRule(ctx context.Context, catalog *ent.Client, row *ent.Download, kind string) (processing.Rule, bool, error) {
	rows, err := catalog.ProcessingRule.Query().Where(processingrule.EnabledEQ(true)).All(ctx)
	if err != nil || len(rows) == 0 {
		return processing.Rule{}, false, err
	}
	rules := make([]processing.Rule, 0, len(rows))
	for _, r := range rows {
		rules = append(rules, ProcessingRuleFromRow(r))
	}
	var slots []string
	if err := catalog.DownloadTarget.Query().Where(downloadtarget.DownloadIDEQ(row.ID)).
		Select(downloadtarget.FieldSlotDefinitionID).Scan(ctx, &slots); err != nil {
		return processing.Rule{}, false, err
	}
	subject := processing.Subject{MediaKind: kind, SlotIDs: slots, Protocol: "usenet", ClientID: "nzbfast"}
	if row.IndexerID != nil {
		subject.IndexerID = *row.IndexerID
	}
	if row.TorrentTarget != "" {
		subject.Protocol, subject.ClientID = "torrent", row.TorrentTarget
	}
	rule, ok := processing.Match(rules, subject)
	return rule, ok, nil
}

func ProcessingRuleFromRow(r *ent.ProcessingRule) processing.Rule {
	rule := processing.Rule{ID: r.ID, Name: r.Name, Enabled: r.Enabled, Priority: r.Priority, Position: r.Position,
		TimeoutSeconds: r.TimeoutSeconds, OnTimeout: processing.OnTimeout(r.OnTimeout), OnFailed: processing.OnFailed(r.OnFailed)}
	if len(r.Scope) > 0 {
		_ = json.Unmarshal(r.Scope, &rule.Scope)
	}
	return rule
}

// enterProcessing fills the working directory and starts the hold
// (DLD-076–DLD-078): one transaction moves the download to processing,
// publishes download.processing_requested and schedules the timeout.
func (work *StagingAttempt) enterProcessing(ctx context.Context, row *ent.Download, rule processing.Rule, kind string, staged bool) error {
	staging := work.staging.Layout()
	workdir := staging.Dir(row.ID)
	var files []processing.File
	var err error
	if staged {
		files, err = processing.Inventory(workdir, func(name string) string { return work.classify(name, kind) })
	} else {
		if err := staging.Remove(row.ID); err != nil {
			return err
		}
		files, err = processing.Populate(ctx, workdir, work.holdSources(row.OutputPath, kind))
	}
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		_ = staging.Remove(row.ID)
		return work.leaveHold(ctx, row, download.PhaseImportBlocked, "processing_copy_failed", "", 0)
	}
	if len(files) == 0 {
		if staged {
			return work.resumeStaged(ctx, row, DetailExtracted)
		}
		return work.continueImport(ctx, row, row.OutputPath, detailStaged)
	}
	now := time.Now().UTC()
	deadline := now.Add(rule.Timeout())
	held := make([]model.ProcessingFile, 0, len(files))
	for _, file := range files {
		held = append(held, model.ProcessingFile{Path: file.Path, Size: file.Size, Class: file.Class, Result: string(file.Result)})
	}
	return work.complete(ctx, func(tx *store.Tx) error {
		updated, err := tx.Catalog.Download.UpdateOneID(row.ID).Where(download.VersionEQ(row.Version), download.PhaseEQ(row.Phase)).
			SetPhase(download.PhaseProcessing).SetDetail(processing.DetailRequested).SetStagingPath(workdir).
			SetProcessingRuleID(rule.ID).SetProcessingAt(now).SetProcessingDeadline(deadline).SetProcessingFiles(held).
			AddVersion(1).Save(ctx)
		if err != nil {
			return err
		}
		if err := work.publish(ctx, tx, updated, updated.Version); err != nil {
			return err
		}
		if err := work.publishEvent(ctx, tx, contract.ProcessingRequested, updated, ""); err != nil {
			return err
		}
		return work.enqueue(ctx, tx, ProcessingTimeoutAction, &row.TorrentTarget, rule.Timeout())
	})
}

// processingStep runs the processing_resume and processing_timeout jobs: it
// applies a resolved hold or, past the deadline, the rule's on_timeout
// (DLD-079, DLD-080).
func (work *StagingAttempt) ProcessingStep(ctx context.Context) error {
	row, err := work.store.Catalog.Download.Get(ctx, work.target)
	if ent.IsNotFound(err) {
		return river.JobCancel(errors.New("download no longer exists"))
	}
	if err != nil {
		return err
	}
	if row.Phase != download.PhaseProcessing {
		return work.complete(ctx, func(*store.Tx) error { return nil })
	}
	rule := processing.Rule{OnTimeout: processing.TimeoutImportBlocked, OnFailed: processing.FailedImportBlocked}
	if row.ProcessingRuleID != nil {
		if r, err := work.store.Catalog.ProcessingRule.Get(ctx, *row.ProcessingRuleID); err == nil {
			rule = ProcessingRuleFromRow(r)
		} else if !ent.IsNotFound(err) {
			return err
		}
	}
	files := HeldFiles(row.ProcessingFiles)
	done, failed := processing.Resolved(files)
	now := time.Now().UTC()
	timedOut := work.action == ProcessingTimeoutAction && row.ProcessingDeadline != nil && !now.Before(*row.ProcessingDeadline)
	if !done && work.action == ProcessingTimeoutAction && !timedOut && row.ProcessingDeadline != nil {
		// Woken early: wait for the deadline.
		return work.complete(ctx, func(tx *store.Tx) error {
			return work.enqueue(ctx, tx, work.action, nil, row.ProcessingDeadline.Sub(now))
		})
	}
	var decision processing.Decision
	outcome := ""
	switch {
	case done && slices.ContainsFunc(files, func(f processing.File) bool { return f.Detail == ProcessingManualFail }):
		decision, outcome = processing.Decision{Phase: string(download.PhaseFailed), Detail: DetailManualFail}, "user_failed"
	case done && failed:
		decision, outcome = rule.Failure(), "failed"
	case done:
		decision, outcome = processing.Decision{Phase: string(download.PhaseImporting), Detail: processing.DetailReady}, "ready"
		if slices.ContainsFunc(files, func(f processing.File) bool { return f.Detail == ProcessingManualImport }) {
			decision.Detail, outcome = processing.DetailReleased, "released"
		}
	case timedOut:
		decision, outcome = rule.TimedOut(), "timeout"
		if err := work.publishStagingEvent(ctx, contract.ProcessingTimedOut, row, processing.DetailTimeout); err != nil {
			return err
		}
	default:
		return work.complete(ctx, func(*store.Tx) error { return nil })
	}
	if row.ProcessingAt != nil {
		elapsed := now.Sub(*row.ProcessingAt)
		series.DownloadHoldEnded(outcome, elapsed)
		series.DownloadLeftPhase(string(download.PhaseProcessing), elapsed)
	}
	if decision.Phase == string(download.PhaseImporting) {
		return work.resumeStaged(ctx, row, decision.Detail)
	}
	return work.leaveHold(ctx, row, download.Phase(decision.Phase), decision.Detail, "", 0)
}

func HeldFiles(rows []model.ProcessingFile) []processing.File {
	files := make([]processing.File, 0, len(rows))
	for _, f := range rows {
		files = append(files, processing.File{Path: f.Path, Size: f.Size, Class: f.Class, Result: processing.Result(f.Result), Detail: f.Detail})
	}
	return files
}

// publishStagingEvent publishes an extraction or processing event in its own
// fenced transaction, ahead of the transition that follows it.
func (work *StagingAttempt) publishStagingEvent(ctx context.Context, kind string, row *ent.Download, reason string) error {
	return work.store.Transact(ctx, func(tx *store.Tx) error {
		if err := work.store.CheckFence(ctx, tx, work.fence, work.attempt); err != nil {
			return err
		}
		return work.publishEvent(ctx, tx, kind, row, reason)
	})
}

// publishStagingEventTx publishes download.extraction_failed,
// download.processing_requested or download.processing_timed_out with the
// download's movie or TV subject (DLD-078, DLD-122, PLT-074).
func publishStagingEventTx(ctx context.Context, tx *store.Tx, kind string, row *ent.Download, owner, reason string, subject contract.Subject) error {
	data := map[string]any{
		"downloadId": row.ID, "releaseTitle": row.ReleaseTitle,
		"targets": []map[string]string{{"itemId": subject.ID, "slot": subject.Slot}},
	}
	severity := ""
	if reason != "" {
		data["reason"] = reason
	}
	switch kind {
	case contract.ExtractionFailed:
		severity = "error"
	case contract.ProcessingTimedOut:
		severity = "warning"
	}
	if kind == contract.ProcessingRequested || kind == contract.ProcessingTimedOut {
		files := make([]map[string]any, 0, len(row.ProcessingFiles))
		for _, f := range row.ProcessingFiles {
			files = append(files, map[string]any{"path": f.Path, "size": f.Size, "class": f.Class})
		}
		data["files"], data["workingDirectory"] = files, row.StagingPath
		if row.ProcessingDeadline != nil {
			data["deadline"] = row.ProcessingDeadline.UTC().Format(time.RFC3339)
		}
		if row.ProcessingRuleID != nil {
			data["ruleId"] = *row.ProcessingRuleID
		}
		if row.IndexerID != nil {
			data["indexerId"] = *row.IndexerID
		}
		if row.ReleaseSizeBytes != nil {
			data["releaseSizeBytes"] = *row.ReleaseSizeBytes
		}
	}
	payload, err := json.Marshal(data)
	if err != nil {
		return err
	}
	actor := contract.Actor{Type: "system", ID: "download"}
	if owner != "" {
		actor = contract.Actor{Type: "user", ID: owner}
	}
	return tx.Publish(ctx, "notifications", kind, contract.Source{
		Actor: actor, Subject: subject, OwnerID: owner, Severity: severity, Data: payload,
	})
}

// Sweep prunes inactive staging after the DLD-108 age threshold.
func (staging *Staging) Sweep(ctx context.Context) error {
	return staging.SweepAt(ctx, time.Now())
}

// SweepAt evaluates staging retention relative to now.
func (staging *Staging) SweepAt(ctx context.Context, now time.Time) error {
	roots, err := staging.store.Catalog.RootFolder.Query().All(ctx)
	if err != nil {
		return err
	}
	libraries := make([]string, 0, len(roots))
	for _, root := range roots {
		libraries = append(libraries, root.Path)
	}
	_, err = dlhousekeeping.CleanStaging(ctx, staging.Layout().Root, libraries, func(ctx context.Context, id string) (bool, error) {
		row, err := staging.store.Catalog.Download.Get(ctx, id)
		if ent.IsNotFound(err) {
			return false, nil
		}
		if err != nil {
			return true, err
		}
		return !downloadrow.DownloadTerminal(row.Phase) ||
			row.UpdatedAt != nil && now.Sub(*row.UpdatedAt) < dlhousekeeping.DefaultStagingAge, nil
	}, now)
	return err
}

func (work *StagingAttempt) publishEvent(ctx context.Context, tx *store.Tx, kind string, row *ent.Download, reason string) error {
	subject, err := work.subject(ctx, tx, row)
	if err != nil {
		return err
	}
	return publishStagingEventTx(ctx, tx, kind, row, work.requester, reason, subject)
}

const MovieSpaceSettings = "movie"

func MinimumFreeBytes(ctx context.Context, catalog *ent.Client) (int64, error) {
	row, err := catalog.EvaluationSettings.Get(ctx, MovieSpaceSettings)
	if ent.IsNotFound(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return row.MinimumFreeBytes, nil
}

func (staging *Staging) Register(register housekeeping.RegisterTask) error {
	return register("downloads.staging", 10*time.Minute, func(ctx context.Context) (housekeeping.Result, error) {
		return housekeeping.Result{}, staging.Sweep(ctx)
	})
}
