package downloads

import (
	"errors"

	"context"
	"encoding/json"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/processing"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/processingrule"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

var ErrNotProcessing = errors.New("the download is not held for processing")
var ErrProcessingChanged = errors.New("the download changed while held for processing")

type ProcessingCallbackError struct{ Cause error }

func (err ProcessingCallbackError) Error() string { return err.Cause.Error() }
func (err ProcessingCallbackError) Unwrap() error { return err.Cause }

func ProcessingRules(ctx context.Context, catalog *ent.Client) ([]*ent.ProcessingRule, error) {
	return catalog.ProcessingRule.Query().
		Order(ent.Asc(processingrule.FieldPosition), ent.Asc(processingrule.FieldID)).All(ctx)
}

func ReplaceProcessingRules(ctx context.Context, tx *store.Tx, rules []processing.Rule) error {

	if _, err := tx.Catalog.ProcessingRule.Delete().Exec(ctx); err != nil {
		return err
	}
	for position, rule := range rules {
		scope, err := json.Marshal(rule.Scope)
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
	return nil
}

func ResolveProcessing(ctx context.Context, tx *store.Tx, row *ent.Download, callback processing.Callback, manual string,
	publish func(context.Context, *store.Tx, *ent.Download, int64) error,
	enqueueResume func(context.Context, *store.Tx, *ent.Download) error) (*ent.Download, error) {
	var err error

	if row.Phase != download.PhaseProcessing {
		return nil, ErrNotProcessing
	}
	files := HeldFiles(row.ProcessingFiles)
	switch manual {
	case "import":
		files, err = processing.Apply(files, processing.Callback{Result: processing.Ready, Detail: ProcessingManualImport})
	case "fail":
		// A user fail resolves the hold as failed, overriding results
		// already reported.
		for i := range files {
			files[i].Result, files[i].Detail = processing.Failed, ProcessingManualFail
		}
	default:
		files, err = processing.Apply(files, callback)
	}
	if err != nil {
		return nil, ProcessingCallbackError{Cause: err}
	}
	held := make([]model.ProcessingFile, 0, len(files))
	for _, f := range files {
		held = append(held, model.ProcessingFile{Path: f.Path, Size: f.Size, Class: f.Class, Result: string(f.Result), Detail: f.Detail})
	}
	updated, err := tx.Catalog.Download.UpdateOneID(row.ID).Where(download.VersionEQ(row.Version), download.PhaseEQ(download.PhaseProcessing)).
		SetProcessingFiles(held).AddVersion(1).Save(ctx)
	if ent.IsNotFound(err) {
		return nil, ErrProcessingChanged
	}
	if err != nil {
		return nil, err
	}
	if err := publish(ctx, tx, updated, updated.Version); err != nil {
		return nil, err
	}
	if done, _ := processing.Resolved(files); done {
		if err := enqueueResume(ctx, tx, updated); err != nil {
			return nil, err
		}
	}

	return updated, nil
}
