package app

import (
	"context"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	importing "github.com/gpdl49/bonnyread/internal/domain/importing"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	importpipeline "github.com/gpdl49/bonnyread/internal/domain/importing/pipeline"
)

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
	defaults := importpipeline.Policy{Honours: importing.ImportOverridable}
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
	p, err := importing.LoadReasonPolicy(ctx, app.store.Catalog)
	if err != nil {
		return gen.ImportReasonPolicies{}, err
	}
	return importReasonPoliciesToGen(p), nil
}

// ReplaceImportReasonPolicies serves PUT /settings/import-reason-policies.
func (app *App) ReplaceImportReasonPolicies(ctx context.Context, input gen.ImportReasonPoliciesInput) (gen.ImportReasonPolicies, error) {
	rows := make([]importpipeline.ReasonPolicy, 0, len(input.Items))
	for _, item := range input.Items {
		r := importpipeline.ReasonPolicy{Code: importpipeline.Code(item.Code)}
		if item.Class != nil {
			r.Class = importpipeline.ReasonClass(*item.Class)
		}
		if item.Action != nil {
			r.Action = importpipeline.Action(*item.Action)
		}
		rows = append(rows, r)
	}
	if err := importing.ReplaceReasonPolicy(ctx, app.auditTransact, rows, outboundSettingsChange); err != nil {
		return gen.ImportReasonPolicies{}, httpapi.ImportProblem(err)
	}
	return app.GetImportReasonPolicies(ctx)
}
