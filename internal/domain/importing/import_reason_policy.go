package importing

import (
	"context"
	"fmt"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	importpipeline "github.com/gpdl49/bonnyread/internal/domain/importing/pipeline"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/importreasonpolicy"
)

// The import reason policy (05-downloads.md DLD-084, DLD-085): the user's
// ImportReasonPolicy rows override the class or action of single rejection
// codes. Every node reads them from the shared catalog.

// ImportOverridable lists the overridable codes the movie and TV importers
// can honour in an ImportRequest's Overrides: SampleIndeterminate, whose
// sample check an accepted override skips (checkSample). The others'
// identification does not consult overrides, so they need the user
// (importpipeline.Policy.Honours).
func ImportOverridable(code importpipeline.Code) bool {
	return code == importpipeline.SampleIndeterminate
}

// LoadReasonPolicy reads the effective reason policy. A stored row
// that no longer validates is skipped.
func LoadReasonPolicy(ctx context.Context, catalog *ent.Client) (importpipeline.Policy, error) {
	rows, err := catalog.ImportReasonPolicy.Query().Order(importreasonpolicy.ByID()).All(ctx)
	if err != nil {
		return importpipeline.Policy{}, err
	}
	p := importpipeline.Policy{Honours: ImportOverridable}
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

// ReplaceReasonPolicy validates the whole replacement before writing it.
func ReplaceReasonPolicy(ctx context.Context, transact identity.AuditTransaction, rows []importpipeline.ReasonPolicy, auditChange func(*identity.AuditSink, string, string, string) error) error {
	seen := map[string]bool{}
	for _, r := range rows {
		if seen[string(r.Code)] {
			return problem(http.StatusUnprocessableEntity, "validation_failed", fmt.Sprintf("Code %q appears more than once.", string(r.Code)))
		}
		seen[string(r.Code)] = true
		if !importpipeline.Known(r.Code) {
			return problem(http.StatusUnprocessableEntity, "validation_failed", fmt.Sprintf("%q is not an import rejection code.", string(r.Code)))
		}
		if !r.Valid() {
			return problem(http.StatusUnprocessableEntity, "validation_failed", fmt.Sprintf("%s: set a class, an action or both.", string(r.Code)))
		}
	}
	return transact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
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
		return auditChange(audit, "import_reason_policies", "updated", "import_reason_policies")
	})
}

// ReasonClassifier reads the same policy in the caller's catalogue and
// classifies each detail without a dependency from downloads to importing.
func ReasonClassifier(ctx context.Context, catalog *ent.Client) (func(string) string, error) {
	reasons, err := LoadReasonPolicy(ctx, catalog)
	if err != nil {
		return nil, err
	}
	return func(detail string) string { return string(reasons.DetailClass(detail)) }, nil
}

type Problem struct {
	Status int
	Code   string
	Detail string
}

func (err *Problem) Error() string { return err.Code }

func problem(status int, code, detail string) error {
	return &Problem{Status: status, Code: code, Detail: detail}
}
