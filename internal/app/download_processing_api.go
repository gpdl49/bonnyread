package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/extract"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/processing"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/processingrule"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// GetProcessingRules serves GET /settings/processing-rules (DLD-075).
func (app *App) GetProcessingRules(ctx context.Context) (gen.ProcessingRules, error) {
	rows, err := app.store.Catalog.ProcessingRule.Query().
		Order(ent.Asc(processingrule.FieldPosition), ent.Asc(processingrule.FieldID)).All(ctx)
	if err != nil {
		return gen.ProcessingRules{}, err
	}
	out := gen.ProcessingRules{Items: make([]gen.ProcessingRule, 0, len(rows))}
	for _, row := range rows {
		out.Items = append(out.Items, processingRuleToGen(processingRuleFromRow(row)))
	}
	return out, nil
}

// ReplaceProcessingRules serves PUT /settings/processing-rules. Holds
// already running keep the deadline they started with.
func (app *App) ReplaceProcessingRules(ctx context.Context, input gen.ProcessingRules) (gen.ProcessingRules, error) {
	rules := make([]processing.Rule, 0, len(input.Items))
	seen := map[string]bool{}
	for _, item := range input.Items {
		rule := processingRuleFromGen(item)
		if seen[rule.ID] {
			return gen.ProcessingRules{}, problem(http.StatusUnprocessableEntity, "validation_failed", fmt.Sprintf("Rule id %q appears more than once.", rule.ID))
		}
		seen[rule.ID] = true
		if err := rule.Validate(); err != nil {
			return gen.ProcessingRules{}, problem(http.StatusUnprocessableEntity, "validation_failed", fmt.Sprintf("%s: %s", rule.Name, err))
		}
		rules = append(rules, rule)
	}
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		if _, err := tx.Catalog.ProcessingRule.Delete().Exec(ctx); err != nil {
			return err
		}
		for position, rule := range rules {
			scope, err := encodeJSON(rule.Scope)
			if err != nil {
				return err
			}
			if err := tx.Catalog.ProcessingRule.Create().SetID(rule.ID).SetName(rule.Name).SetEnabled(rule.Enabled).
				SetPriority(rule.Priority).SetScope(scope).SetTimeoutSeconds(rule.TimeoutSeconds).
				SetOnTimeout(processingrule.OnTimeout(rule.OnTimeout)).SetOnFailed(processingrule.OnFailed(rule.OnFailed)).
				SetPosition(position).Exec(ctx); err != nil {
				return err
			}
		}
		return outboundSettingsChange(audit, "processing_rules", "updated", "processing_rules")
	})
	if err != nil {
		return gen.ProcessingRules{}, err
	}
	return app.GetProcessingRules(ctx)
}

func processingRuleFromGen(item gen.ProcessingRule) processing.Rule {
	rule := processing.Rule{ID: item.Id, Name: strings.TrimSpace(item.Name), Enabled: item.Enabled, Priority: item.Priority,
		TimeoutSeconds: item.TimeoutSeconds, OnTimeout: processing.OnTimeout(item.OnTimeout), OnFailed: processing.OnFailed(item.OnFailed)}
	if scope := item.Scope; scope != nil {
		deref := func(list *[]string) []string {
			if list == nil {
				return nil
			}
			return *list
		}
		rule.Scope = processing.Scope{SlotIDs: deref(scope.SlotIds), Tags: deref(scope.Tags),
			IndexerIDs: deref(scope.IndexerIds), ClientIDs: deref(scope.ClientIds)}
		if scope.MediaKinds != nil {
			for _, kind := range *scope.MediaKinds {
				rule.Scope.MediaKinds = append(rule.Scope.MediaKinds, string(kind))
			}
		}
		if scope.Protocols != nil {
			for _, protocol := range *scope.Protocols {
				rule.Scope.Protocols = append(rule.Scope.Protocols, string(protocol))
			}
		}
	}
	return rule
}

func processingRuleToGen(rule processing.Rule) gen.ProcessingRule {
	out := gen.ProcessingRule{Id: rule.ID, Name: rule.Name, Enabled: rule.Enabled, Priority: rule.Priority,
		TimeoutSeconds: rule.TimeoutSeconds, OnTimeout: gen.ProcessingRuleOnTimeout(rule.OnTimeout), OnFailed: gen.ProcessingRuleOnFailed(rule.OnFailed)}
	scope := gen.ProcessingRuleScope{}
	set := func(values []string) *[]string {
		if len(values) == 0 {
			return nil
		}
		return &values
	}
	scope.SlotIds, scope.Tags, scope.IndexerIds, scope.ClientIds = set(rule.Scope.SlotIDs), set(rule.Scope.Tags), set(rule.Scope.IndexerIDs), set(rule.Scope.ClientIDs)
	if len(rule.Scope.MediaKinds) > 0 {
		kinds := make([]gen.ProcessingRuleScopeMediaKinds, 0, len(rule.Scope.MediaKinds))
		for _, kind := range rule.Scope.MediaKinds {
			kinds = append(kinds, gen.ProcessingRuleScopeMediaKinds(kind))
		}
		scope.MediaKinds = &kinds
	}
	if len(rule.Scope.Protocols) > 0 {
		protocols := make([]gen.ProcessingRuleScopeProtocols, 0, len(rule.Scope.Protocols))
		for _, protocol := range rule.Scope.Protocols {
			protocols = append(protocols, gen.ProcessingRuleScopeProtocols(protocol))
		}
		scope.Protocols = &protocols
	}
	if scope != (gen.ProcessingRuleScope{}) {
		out.Scope = &scope
	}
	return out
}

// authorizeDownloadActivity checks a permission against the download's media
// kind; activity is scoped by kind only (IAM-062). A download outside the
// principal's scope reads as not found.
func (app *App) authorizeDownloadActivity(ctx context.Context, catalog *ent.Client, id, permission string) (*ent.Download, error) {
	if _, err := uuid.Parse(id); err != nil {
		return nil, problem(http.StatusNotFound, "not_found", "Download not found")
	}
	row, err := catalog.Download.Get(ctx, id)
	if ent.IsNotFound(err) {
		return nil, problem(http.StatusNotFound, "not_found", "Download not found")
	}
	if err != nil {
		return nil, err
	}
	kind, err := downloadMediaKind(ctx, catalog, id)
	if err != nil {
		return nil, err
	}
	target := access.Target{Kind: access.KindMovie}
	if kind == extract.KindTV {
		target = access.Target{Kind: access.KindTV}
	}
	if !access.ScopeFilter(requestPrincipal(ctx), permission).Contains(target) {
		return nil, problem(http.StatusNotFound, "not_found", "Download not found")
	}
	return row, nil
}

// GetDownloadProcessing serves GET /downloads/{id}/processing.
func (app *App) GetDownloadProcessing(ctx context.Context, id string) (gen.ProcessingHold, error) {
	row, err := app.authorizeDownloadActivity(ctx, app.store.Catalog, id, "activity:read")
	if err != nil {
		return gen.ProcessingHold{}, err
	}
	return processingHold(row), nil
}

func processingHold(row *ent.Download) gen.ProcessingHold {
	out := gen.ProcessingHold{DownloadId: uuid.MustParse(row.ID), Phase: string(row.Phase), Detail: row.Detail,
		RuleId: row.ProcessingRuleID, ProcessingAt: row.ProcessingAt, Deadline: row.ProcessingDeadline,
		Files: make([]gen.ProcessingFile, 0, len(row.ProcessingFiles))}
	if row.StagingPath != "" && row.ProcessingAt != nil {
		dir := row.StagingPath
		out.WorkingDirectory = &dir
	}
	for _, f := range row.ProcessingFiles {
		file := gen.ProcessingFile{Path: f.Path, Size: f.Size, Class: f.Class, Result: gen.ProcessingFileResult(f.Result)}
		if f.Detail != "" {
			detail := f.Detail
			file.Detail = &detail
		}
		out.Files = append(out.Files, file)
	}
	return out
}

// ResolveDownloadProcessing serves POST /downloads/{id}/processing
// (DLD-079, DLD-081). It records the callback; once every held file is
// resolved, the processing_resume job applies the outcome.
func (app *App) ResolveDownloadProcessing(ctx context.Context, id string, input gen.ProcessingCallback) (gen.ProcessingHold, error) {
	callback, manual, err := processingCallbackFromGen(input)
	if err != nil {
		return gen.ProcessingHold{}, err
	}
	var out gen.ProcessingHold
	err = app.store.Transact(ctx, func(tx *store.Tx) error {
		row, err := app.authorizeDownloadActivity(ctx, tx.Catalog, id, "activity:update:processing")
		if err != nil {
			return err
		}
		if row.Phase != download.PhaseProcessing {
			return problem(http.StatusConflict, "not_processing", "The download is not held for processing.")
		}
		files := heldFiles(row.ProcessingFiles)
		switch manual {
		case gen.ProcessingManualImport:
			files, err = processing.Apply(files, processing.Callback{Result: processing.Ready, Detail: processingManualImport})
		case gen.ProcessingManualFail:
			// A user fail resolves the hold as failed, overriding results
			// already reported.
			for i := range files {
				files[i].Result, files[i].Detail = processing.Failed, processingManualFail
			}
		default:
			files, err = processing.Apply(files, callback)
		}
		if err != nil {
			return problem(http.StatusUnprocessableEntity, "validation_failed", err.Error())
		}
		held := make([]model.ProcessingFile, 0, len(files))
		for _, f := range files {
			held = append(held, model.ProcessingFile{Path: f.Path, Size: f.Size, Class: f.Class, Result: string(f.Result), Detail: f.Detail})
		}
		updated, err := tx.Catalog.Download.UpdateOneID(row.ID).Where(download.VersionEQ(row.Version), download.PhaseEQ(download.PhaseProcessing)).
			SetProcessingFiles(held).AddVersion(1).Save(ctx)
		if ent.IsNotFound(err) {
			return problem(http.StatusConflict, "not_processing", "The download changed; read it again.")
		}
		if err != nil {
			return err
		}
		if err := publishDownloadRow(ctx, tx, updated, updated.Version); err != nil {
			return err
		}
		if done, _ := processing.Resolved(files); done {
			args, err := app.processingJobArgs(ctx, tx, updated)
			if err != nil {
				return err
			}
			args.Action = processingResumeAction
			if _, err := app.enqueue(ctx, tx, args, 0); err != nil {
				return err
			}
		}
		out = processingHold(updated)
		return nil
	})
	return out, err
}

func processingCallbackFromGen(input gen.ProcessingCallback) (processing.Callback, gen.ProcessingCallbackManual, error) {
	var callback processing.Callback
	given := 0
	if input.Result != nil {
		given++
		callback.Result = processing.Result(*input.Result)
	}
	if input.Detail != nil {
		callback.Detail = *input.Detail
	}
	if input.Files != nil {
		given++
		for _, f := range *input.Files {
			entry := processing.FileResult{Path: f.Path, Result: processing.Result(f.Result)}
			if f.Detail != nil {
				entry.Detail = *f.Detail
			}
			callback.Files = append(callback.Files, entry)
		}
	}
	var manual gen.ProcessingCallbackManual
	if input.Manual != nil {
		given++
		manual = *input.Manual
	}
	if given != 1 {
		return callback, manual, problem(http.StatusUnprocessableEntity, "validation_failed", "Send exactly one of result, files or manual.")
	}
	return callback, manual, nil
}

// processingJobArgs copies the arguments of the hold's timeout job, which
// carry the download workflow's owner and requester; without one it derives
// them from the Download.
func (app *App) processingJobArgs(ctx context.Context, tx *store.Tx, row *ent.Download) (workArgs, error) {
	params := river.NewJobListParams().Kinds(workArgs{}.Kind()).First(1).
		Where(`args ->> 'action' = @action AND args ->> 'target' = @target`,
			river.NamedArgs{"action": processingTimeoutAction, "target": row.ID}).
		States(rivertype.JobStateScheduled, rivertype.JobStateAvailable, rivertype.JobStateRetryable, rivertype.JobStatePending)
	jobs, err := app.store.Queue.JobListTx(ctx, tx.SQL, params)
	if err != nil {
		return workArgs{}, err
	}
	if len(jobs.Jobs) > 0 {
		var args workArgs
		if err := json.Unmarshal(jobs.Jobs[0].EncodedArgs, &args); err == nil && args.Target == row.ID {
			args.AfterJobID = 0
			return args, nil
		}
	}
	args := workArgs{Target: row.ID, Owner: app.server.OwnerName, TorrentTarget: row.TorrentTarget}
	kind, err := downloadMediaKind(ctx, tx.Catalog, row.ID)
	if err != nil {
		return workArgs{}, err
	}
	if kind == extract.KindMovie {
		if args.ItemID, err = downloadrow.DownloadItemID(ctx, tx.Catalog, row.ID); err != nil {
			return workArgs{}, err
		}
	}
	return args, nil
}
