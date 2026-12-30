package app

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/extract"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/processing"
	"github.com/gpdl49/bonnyread/internal/domain/importing/fileclass"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/platform/metrics/series"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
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
	extractAction = "extract"
	// processingResumeAction applies a resolved processing hold.
	processingResumeAction = "processing_resume"
	// processingTimeoutAction applies a hold's on_timeout at its deadline.
	processingTimeoutAction = "processing_timeout"
	// extractQueue runs extraction with parallelism 1 per node (DLD-072).
	extractQueue = store.IOQueue
	// extractTimeout bounds one extraction or working-directory copy.
	extractTimeout = 6 * time.Hour
	// diskFullRetry is how often an extraction blocked on disk space retries.
	diskFullRetry = 15 * time.Minute
)

// Typed details of the staging workflow.
const (
	detailExtracting       = "extracting"
	detailExtracted        = "extracted"
	detailProcessingStage  = "processing_staging"
	detailStaged           = "staged"
	detailManualFail       = "processing_user_failed"
	processingManualImport = "released by a user"
	processingManualFail   = "failed by a user"
)

// releaseNeutralFailures are failure details that say nothing about the
// release, so they never blocklist: an extraction I/O error that ran out of
// retries and processing-hold outcomes (DLD-073, DLD-079, DLD-080).
var releaseNeutralFailures = []string{string(extract.ReasonIO), processing.DetailFailed, processing.DetailTimeout, detailManualFail}

// staging is the bonnyread-owned staging root inside the download root.
func (app *App) staging() extract.Staging {
	return extract.Staging{Root: filepath.Join(app.downloadDir, extract.StagingDirName)}
}

// staged reports whether a payload path is inside the staging root.
func (app *App) staged(path string) bool {
	if path == "" || !filepath.IsAbs(path) {
		return false
	}
	return stagingWithin(app.staging().Root, filepath.Clean(path))
}

// payloadPath approves a client's absolute output path: it must exist inside
// the download root and outside the staging root.
func (app *App) payloadPath(storage string) (string, bool) {
	if storage == "" || !filepath.IsAbs(storage) || filepath.Clean(storage) != storage || app.staged(storage) {
		return "", false
	}
	root, err := filepath.EvalSymlinks(app.downloadDir)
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

func jobKind(args workArgs) string {
	if args.ItemID == 0 {
		return extract.KindTV
	}
	return extract.KindMovie
}

// settleCompletion decides what follows a settled client completion
// (DLD-068, DLD-076). It reports true when it took over the job: the
// download moved to extracting, was queued for a processing hold, continued
// from its existing staging directory, or is already in one of those phases.
// It reports false when the existing import hand-off should continue.
func (work attempt) settleCompletion(ctx context.Context, row *ent.Download, storage string) (bool, error) {
	// The staging workflow itself continues to import with the staging
	// directory; a journaled import keeps its plan.
	if work.app.staged(storage) || row.LibraryPath != "" {
		return false, nil
	}
	// A client observation while the download is extracting or held is
	// stale: the extract and processing jobs own those phases (DLD-044).
	if row.Phase == download.PhaseExtracting || row.Phase == download.PhaseProcessing {
		return true, work.complete(ctx, func(*store.Tx) error { return nil })
	}
	if row.StagingPath != "" && work.app.staged(row.StagingPath) {
		if info, err := os.Stat(row.StagingPath); err == nil && info.IsDir() {
			return true, work.resumeStaged(ctx, row, detailStaged)
		}
	}
	payload, ok := work.app.payloadPath(storage)
	if !ok {
		return false, nil
	}
	kind := jobKind(work.job.Args)
	// NZBFast repairs and unpacks itself; torrent clients do not (DLD-068).
	unpacks := work.job.Args.TorrentTarget == "" && row.TorrentTarget == ""
	if extract.Needed(extract.ModeAuto, unpacks, extract.Find(payload, kind)) && downloadrow.DownloadPhaseAllowed(row.Phase, download.PhaseExtracting) {
		return true, work.queueExtract(ctx, row, payload, download.PhaseExtracting, detailExtracting)
	}
	if _, ok, err := work.app.matchProcessingRule(ctx, row, kind); err != nil {
		return true, err
	} else if ok && downloadrow.DownloadPhaseAllowed(row.Phase, download.PhaseProcessing) && len(holdSources(payload, kind)) > 0 {
		// The copy into the working directory runs on the io queue; the
		// download keeps its phase until the hold starts.
		return true, work.queueExtract(ctx, row, payload, row.Phase, detailProcessingStage)
	}
	return false, nil
}

// queueExtract records the payload path, moves to phase and enqueues the
// extract job in one transaction (DLD-043).
func (work attempt) queueExtract(ctx context.Context, row *ent.Download, payload string, phase download.Phase, detail string) error {
	return work.complete(ctx, func(tx *store.Tx) error {
		n, err := tx.Catalog.Download.Update().Where(download.IDEQ(row.ID), download.VersionEQ(row.Version), download.PhaseEQ(row.Phase)).
			SetPhase(phase).SetDetail(detail).SetOutputPath(payload).SetExtractAttempts(0).AddVersion(1).Save(ctx)
		if err != nil {
			return err
		}
		if n == 0 {
			return downloadrow.ErrDownloadMoved
		}
		if err := publishDownloadRow(ctx, tx, row, row.Version+1); err != nil {
			return err
		}
		args := work.job.Args
		args.Action = extractAction
		args.TorrentTarget = row.TorrentTarget
		_, err = work.app.enqueue(ctx, tx, args, 0)
		return err
	})
}

func publishDownloadRow(ctx context.Context, tx *store.Tx, row *ent.Download, version int64) error {
	resource := "download"
	if row.RootFolderID != nil || isTVDownload(ctx, tx.Catalog, row.ID) {
		resource = "tv_download"
	}
	return publishChange(ctx, tx, "activity", resource, row.ID, "updated", version)
}

func isTVDownload(ctx context.Context, catalog *ent.Client, id string) bool {
	kind, err := downloadMediaKind(ctx, catalog, id)
	return err == nil && kind == extract.KindTV
}

// downloadMediaKind returns movie or tv from the Download's first target.
func downloadMediaKind(ctx context.Context, catalog *ent.Client, id string) (string, error) {
	target, err := catalog.DownloadTarget.Query().Where(downloadtarget.DownloadIDEQ(id)).
		Order(ent.Asc(downloadtarget.FieldID)).WithItem().First(ctx)
	if err != nil {
		return "", err
	}
	if target.Edges.Item != nil && target.Edges.Item.Kind == item.KindEpisode {
		return extract.KindTV, nil
	}
	return extract.KindMovie, nil
}

// extractPayload runs the extract job: an extraction attempt for a download
// in extracting, or the working-directory copy of a processing hold.
func (work attempt) extractPayload(ctx context.Context) error {
	row, err := work.app.store.Catalog.Download.Get(ctx, work.job.Args.Target)
	if ent.IsNotFound(err) {
		return river.JobCancel(errors.New("download no longer exists"))
	}
	if err != nil {
		return err
	}
	kind := jobKind(work.job.Args)
	switch {
	case row.Phase == download.PhaseExtracting,
		row.Phase == download.PhaseImportBlocked && row.Detail == string(extract.ReasonDiskFull) && row.OutputPath != "":
	case row.Detail == detailProcessingStage && downloadrow.DownloadPhaseAllowed(row.Phase, download.PhaseProcessing):
		rule, ok, err := work.app.matchProcessingRule(ctx, row, kind)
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
	payload, ok := work.app.payloadPath(row.OutputPath)
	if !ok {
		return work.extractFailed(ctx, row, &extract.Error{Reason: extract.ReasonUnsupported, Err: errors.New("the payload is outside the download root")})
	}
	reserve, err := minimumFreeBytes(ctx, work.app.store.Catalog)
	if err != nil {
		return err
	}
	started := time.Now()
	result, err := extract.Run(ctx, extract.Request{
		ID: row.ID, Payload: payload, Kind: kind, Staging: work.app.staging(),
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
		rule, ok, err := work.app.matchProcessingRule(ctx, updated, kind)
		if err != nil {
			return err
		}
		if ok {
			return work.enterProcessing(ctx, updated, rule, kind, true)
		}
	}
	return work.resumeStaged(ctx, updated, detailExtracted)
}

// recordStaging stores the staging directory before the hand-off, so a
// retried import reads it instead of extracting again.
func (work attempt) recordStaging(ctx context.Context, row *ent.Download, dir string) (*ent.Download, error) {
	var updated *ent.Download
	err := work.app.store.Transact(ctx, func(tx *store.Tx) error {
		if err := work.app.store.CheckFence(ctx, tx, work.fence, work.job.JobRow); err != nil {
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
func (work attempt) extractFailed(ctx context.Context, row *ent.Download, failure error) error {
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
			args := work.job.Args
			args.Action = extractAction
			_, err = work.app.enqueue(ctx, tx, args, delay)
			return err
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
			args := work.job.Args
			args.Action = extractAction
			_, err := work.app.enqueue(ctx, tx, args, diskFullRetry)
			return err
		})
	}
	next, delay := "", time.Duration(0)
	if reason == extract.ReasonDiskFull {
		next, delay = extractAction, diskFullRetry
	}
	return work.leaveHold(ctx, row, phase, string(reason), next, delay)
}

// leaveHold moves an extracting or processing download to failed or
// import_blocked through the movie or TV observation path, which notifies,
// blocklists (unless the detail is release-neutral) and resolves holds.
func (work attempt) leaveHold(ctx context.Context, row *ent.Download, phase download.Phase, detail, next string, delay time.Duration) error {
	if jobKind(work.job.Args) == extract.KindTV {
		return work.recordTV(ctx, row, store.TVObservation{Phase: phase, Detail: detail, ClientID: row.ClientID, HeldClientID: row.HeldClientID}, next, delay)
	}
	return work.recordAndFollow(ctx, row, nzbfast.Observation{Phase: string(phase), Detail: detail}, nil, next, delay)
}

// resumeStaged hands the staging directory to the importer.
func (work attempt) resumeStaged(ctx context.Context, row *ent.Download, detail string) error {
	return work.continueImport(ctx, row, row.StagingPath, detail)
}

// continueImport enters the existing movie or TV import hand-off with
// storage as the payload.
func (work attempt) continueImport(ctx context.Context, row *ent.Download, storage, detail string) error {
	if jobKind(work.job.Args) == extract.KindTV {
		return work.recordTVPayload(ctx, row, store.TVObservation{Phase: download.PhaseImporting, Detail: detail,
			ClientID: row.ClientID, HeldClientID: row.HeldClientID}, storage)
	}
	return work.recordObservation(ctx, row, nzbfast.Observation{Phase: "importing", Detail: detail, Storage: storage})
}

// holdSources lists the payload's media files to copy into a working
// directory (DLD-077). Samples are left out.
func holdSources(payload, kind string) []processing.Source {
	info, err := os.Stat(payload)
	if err != nil {
		return nil
	}
	var sources []processing.Source
	if !info.IsDir() {
		if info.Mode().IsRegular() && fileclass.Of(info.Name(), fileclass.Kind(kind)) == fileclass.Media {
			sources = append(sources, processing.Source{Path: payload, Rel: info.Name(), Class: string(fileclass.Media)})
		}
		return sources
	}
	_ = filepath.WalkDir(payload, func(name string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(payload, name)
		if err != nil || fileclass.Of(rel, fileclass.Kind(kind)) != fileclass.Media {
			return nil
		}
		sources = append(sources, processing.Source{Path: name, Rel: rel, Class: string(fileclass.Media)})
		return nil
	})
	return sources
}

// matchProcessingRule returns the processing rule that holds the download,
// if any (DLD-076).
func (app *App) matchProcessingRule(ctx context.Context, row *ent.Download, kind string) (processing.Rule, bool, error) {
	rows, err := app.store.Catalog.ProcessingRule.Query().Where(processingrule.EnabledEQ(true)).All(ctx)
	if err != nil || len(rows) == 0 {
		return processing.Rule{}, false, err
	}
	rules := make([]processing.Rule, 0, len(rows))
	for _, r := range rows {
		rules = append(rules, processingRuleFromRow(r))
	}
	var slots []string
	if err := app.store.Catalog.DownloadTarget.Query().Where(downloadtarget.DownloadIDEQ(row.ID)).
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

func processingRuleFromRow(r *ent.ProcessingRule) processing.Rule {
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
func (work attempt) enterProcessing(ctx context.Context, row *ent.Download, rule processing.Rule, kind string, staged bool) error {
	staging := work.app.staging()
	workdir := staging.Dir(row.ID)
	var files []processing.File
	var err error
	if staged {
		files, err = processing.Inventory(workdir, func(name string) string { return string(fileclass.Of(name, fileclass.Kind(kind))) })
	} else {
		if err := staging.Remove(row.ID); err != nil {
			return err
		}
		files, err = processing.Populate(ctx, workdir, holdSources(row.OutputPath, kind))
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
			return work.resumeStaged(ctx, row, detailExtracted)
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
		if err := publishDownloadRow(ctx, tx, updated, updated.Version); err != nil {
			return err
		}
		if err := publishStagingEventTx(ctx, tx, contract.ProcessingRequested, updated, work.job.Args.Requester, ""); err != nil {
			return err
		}
		args := work.job.Args
		args.Action = processingTimeoutAction
		args.TorrentTarget = row.TorrentTarget
		_, err = work.app.enqueue(ctx, tx, args, rule.Timeout())
		return err
	})
}

// processingStep runs the processing_resume and processing_timeout jobs: it
// applies a resolved hold or, past the deadline, the rule's on_timeout
// (DLD-079, DLD-080).
func (work attempt) processingStep(ctx context.Context) error {
	row, err := work.app.store.Catalog.Download.Get(ctx, work.job.Args.Target)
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
		if r, err := work.app.store.Catalog.ProcessingRule.Get(ctx, *row.ProcessingRuleID); err == nil {
			rule = processingRuleFromRow(r)
		} else if !ent.IsNotFound(err) {
			return err
		}
	}
	files := heldFiles(row.ProcessingFiles)
	done, failed := processing.Resolved(files)
	now := time.Now().UTC()
	timedOut := work.job.Args.Action == processingTimeoutAction && row.ProcessingDeadline != nil && !now.Before(*row.ProcessingDeadline)
	if !done && work.job.Args.Action == processingTimeoutAction && !timedOut && row.ProcessingDeadline != nil {
		// Woken early: wait for the deadline.
		return work.complete(ctx, func(tx *store.Tx) error {
			_, err := work.app.enqueue(ctx, tx, work.job.Args, row.ProcessingDeadline.Sub(now))
			return err
		})
	}
	var decision processing.Decision
	outcome := ""
	switch {
	case done && slices.ContainsFunc(files, func(f processing.File) bool { return f.Detail == processingManualFail }):
		decision, outcome = processing.Decision{Phase: string(download.PhaseFailed), Detail: detailManualFail}, "user_failed"
	case done && failed:
		decision, outcome = rule.Failure(), "failed"
	case done:
		decision, outcome = processing.Decision{Phase: string(download.PhaseImporting), Detail: processing.DetailReady}, "ready"
		if slices.ContainsFunc(files, func(f processing.File) bool { return f.Detail == processingManualImport }) {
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

func heldFiles(rows []model.ProcessingFile) []processing.File {
	files := make([]processing.File, 0, len(rows))
	for _, f := range rows {
		files = append(files, processing.File{Path: f.Path, Size: f.Size, Class: f.Class, Result: processing.Result(f.Result), Detail: f.Detail})
	}
	return files
}

// publishStagingEvent publishes an extraction or processing event in its own
// fenced transaction, ahead of the transition that follows it.
func (work attempt) publishStagingEvent(ctx context.Context, kind string, row *ent.Download, reason string) error {
	return work.app.store.Transact(ctx, func(tx *store.Tx) error {
		if err := work.app.store.CheckFence(ctx, tx, work.fence, work.job.JobRow); err != nil {
			return err
		}
		return publishStagingEventTx(ctx, tx, kind, row, work.job.Args.Requester, reason)
	})
}

// publishStagingEventTx publishes download.extraction_failed,
// download.processing_requested or download.processing_timed_out with the
// download's movie or TV subject (DLD-078, DLD-122, PLT-074).
func publishStagingEventTx(ctx context.Context, tx *store.Tx, kind string, row *ent.Download, owner, reason string) error {
	target, err := tx.Catalog.DownloadTarget.Query().Where(downloadtarget.DownloadIDEQ(row.ID)).
		Order(ent.Asc(downloadtarget.FieldID)).WithItem().WithItemSlot().First(ctx)
	if err != nil {
		return err
	}
	subject := contract.Subject{Kind: "movie", ID: strconv.FormatInt(target.ItemID, 10), Slot: Slot}
	if target.Edges.Item != nil && target.Edges.Item.Kind == item.KindEpisode {
		subject = contract.Subject{Kind: access.KindTV, ID: strconv.FormatInt(target.ItemID, 10), Slot: target.SlotDefinitionID}
	}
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

// sweepStaging removes the staging directories of terminal downloads and of
// downloads that no longer exist (DLD-106 claims only non-terminal staging).
func (app *App) sweepStaging(ctx context.Context) error {
	staging := app.staging()
	ids, err := staging.Entries()
	if err != nil {
		return err
	}
	for _, id := range ids {
		row, err := app.store.Catalog.Download.Get(ctx, id)
		switch {
		case ent.IsNotFound(err):
		case err != nil:
			return err
		case !downloadrow.DownloadTerminal(row.Phase):
			continue
		}
		if err := staging.Remove(id); err != nil {
			return err
		}
	}
	return nil
}

// inspectStaged fingerprints the one supported video in a staging
// directory. Extraction output may keep the archive's folders, so the video
// may be in a subfolder; more than one video is ambiguous.
func (app *App) inspectStaged(ctx context.Context, id, storage string) (placement.Effect, error) {
	if filepath.Clean(storage) != app.staging().Dir(id) {
		return placement.Effect{}, errors.New("staging path is not this download's directory")
	}
	var source string
	err := filepath.WalkDir(storage, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		ext := strings.ToLower(filepath.Ext(name))
		if !entry.Type().IsRegular() || (ext != ".mkv" && ext != ".mp4") || fileclass.SampleName(filepath.Base(name)) {
			return nil
		}
		if source != "" {
			return errors.New("ambiguous video payload")
		}
		source = name
		return nil
	})
	if err != nil {
		return placement.Effect{}, err
	}
	if source == "" {
		return placement.Effect{}, errors.New("video payload not found")
	}
	rel, err := filepath.Rel(app.downloadDir, source)
	if err != nil {
		return placement.Effect{}, err
	}
	fingerprint, err := app.files.Inspect(ctx, rel)
	return placement.Effect{ID: id, Source: rel, Fingerprint: fingerprint}, err
}
