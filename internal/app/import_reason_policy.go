package app

import (
	"context"
	"fmt"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	importpipeline "github.com/gpdl49/bonnyread/internal/domain/importing/pipeline"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/importreasonpolicy"
)

// The import reason policy (05-downloads.md DLD-084, DLD-085): the user's
// ImportReasonPolicy rows override the class or action of single rejection
// codes. Every node reads them from the shared catalog.

// importOverridable lists the overridable codes the movie and TV importers
// can honour in an ImportRequest's Overrides: SampleIndeterminate, whose
// sample check an accepted override skips (checkSample). The others'
// identification does not consult overrides, so they need the user
// (importpipeline.Policy.Honours).
func importOverridable(code importpipeline.Code) bool {
	return code == importpipeline.SampleIndeterminate
}

// loadImportReasonPolicy reads the effective reason policy. A stored row
// that no longer validates is skipped.
func loadImportReasonPolicy(ctx context.Context, catalog *ent.Client) (importpipeline.Policy, error) {
	rows, err := catalog.ImportReasonPolicy.Query().Order(importreasonpolicy.ByID()).All(ctx)
	if err != nil {
		return importpipeline.Policy{}, err
	}
	p := importpipeline.Policy{Honours: importOverridable}
	for _, row := range rows {
		r := importpipeline.ReasonPolicy{Code: importpipeline.Code(row.ID)}
		if row.Class != nil {
			r.Class = importpipeline.ReasonClass(*row.Class)
		}
		if row.Action != nil {
			r.Action = importpipeline.Action(*row.Action)
		}
		if r.Valid() {
			p.Rows = append(p.Rows, r)
		}
	}
	return p, nil
}

func importReasonPoliciesToGen(p importpipeline.Policy) gen.ImportReasonPolicies {
	out := gen.ImportReasonPolicies{Items: make([]gen.ImportReasonPolicy, 0, len(p.Rows))}
	for _, r := range p.Rows {
		item := gen.ImportReasonPolicy{Code: string(r.Code)}
		if r.Class != "" {
			class := gen.ImportReasonClass(r.Class)
			item.Class = &class
		}
		if r.Action != "" {
			action := gen.ImportReasonAction(r.Action)
			item.Action = &action
		}
		out.Items = append(out.Items, item)
	}
	defaults := importpipeline.Policy{Honours: importOverridable}
	codes := importpipeline.Codes()
	out.Defaults = make([]gen.ImportReasonDefault, 0, len(codes))
	for _, code := range codes {
		class := importpipeline.DefaultClass(code)
		out.Defaults = append(out.Defaults, gen.ImportReasonDefault{Code: string(code),
			Class: gen.ImportReasonClass(class), Action: gen.ImportReasonAction(defaults.Action(code))})
	}
	return out
}

// GetImportReasonPolicies serves GET /settings/import-reason-policies.
func (app *App) GetImportReasonPolicies(ctx context.Context) (gen.ImportReasonPolicies, error) {
	p, err := loadImportReasonPolicy(ctx, app.store.Catalog)
	if err != nil {
		return gen.ImportReasonPolicies{}, err
	}
	return importReasonPoliciesToGen(p), nil
}

// ReplaceImportReasonPolicies serves PUT /settings/import-reason-policies.
func (app *App) ReplaceImportReasonPolicies(ctx context.Context, input gen.ImportReasonPoliciesInput) (gen.ImportReasonPolicies, error) {
	rows := make([]importpipeline.ReasonPolicy, 0, len(input.Items))
	seen := map[string]bool{}
	for _, item := range input.Items {
		r := importpipeline.ReasonPolicy{Code: importpipeline.Code(item.Code)}
		if item.Class != nil {
			r.Class = importpipeline.ReasonClass(*item.Class)
		}
		if item.Action != nil {
			r.Action = importpipeline.Action(*item.Action)
		}
		if seen[item.Code] {
			return gen.ImportReasonPolicies{}, problem(http.StatusUnprocessableEntity, "validation_failed", fmt.Sprintf("Code %q appears more than once.", item.Code))
		}
		seen[item.Code] = true
		if !importpipeline.Known(r.Code) {
			return gen.ImportReasonPolicies{}, problem(http.StatusUnprocessableEntity, "validation_failed", fmt.Sprintf("%q is not an import rejection code.", item.Code))
		}
		if !r.Valid() {
			return gen.ImportReasonPolicies{}, problem(http.StatusUnprocessableEntity, "validation_failed", fmt.Sprintf("%s: set a class, an action or both.", item.Code))
		}
		rows = append(rows, r)
	}
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		if _, err := tx.Catalog.ImportReasonPolicy.Delete().Exec(ctx); err != nil {
			return err
		}
		for _, r := range rows {
			create := tx.Catalog.ImportReasonPolicy.Create().SetID(string(r.Code))
			if r.Class != "" {
				create.SetClass(importreasonpolicy.Class(r.Class))
			}
			if r.Action != "" {
				create.SetAction(importreasonpolicy.Action(r.Action))
			}
			if err := create.Exec(ctx); err != nil {
				return err
			}
		}
		return outboundSettingsChange(audit, "import_reason_policies", "updated", "import_reason_policies")
	})
	if err != nil {
		return gen.ImportReasonPolicies{}, err
	}
	return app.GetImportReasonPolicies(ctx)
}
