package requestadapter

import (
	"errors"
	"net/http"
	"time"

	"github.com/oapi-codegen/nullable"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/request"
	"github.com/gpdl49/bonnyread/internal/domain/request/model"
)

// DomainProblem maps domain refusals while preserving the existing extension
// bodies and permission-denial marker consumed by RecordDenied.
func DomainProblem(err error) error {
	if selection, ok := errors.AsType[*model.MetadataSelection](err); ok {
		candidates := make([]gen.TVMetadataCandidate, 0, len(selection.Candidates))
		for _, candidate := range selection.Candidates {
			candidates = append(candidates, gen.TVMetadataCandidate{MetadataId: candidate.MetadataId, Title: candidate.Title})
		}
		return &httpapi.Problem{Status: http.StatusConflict, Code: "metadata_selection_required", Detail: selection.Detail, Candidates: candidates}
	}
	if refusal, ok := errors.AsType[*request.Refusal](err); ok {
		return &requestProblem{Problem: &httpapi.Problem{Status: refusal.Status, Code: refusal.Code, Detail: refusal.Detail}, quota: refusal.Quota, overlap: refusal.Overlap}
	}
	if denied, ok := errors.AsType[*request.PermissionDenied](err); ok {
		return &httpapi.PermissionDenied{Permission: denied.Permission, Problem: &httpapi.Problem{Status: denied.Status, Code: denied.Code, Detail: denied.Detail}}
	}
	return httpapi.AccessProblem(err)
}

type requestProblem struct {
	*httpapi.Problem
	quota   *model.QuotaError
	overlap []string
}

func (e *requestProblem) Unwrap() error { return e.Problem }

// ProblemBody implements httpapi.ExtendedProblem.
func (e *requestProblem) ProblemBody(instance string) any {
	uri, name := "https://bonnyread.dev/problems/"+e.Code, http.StatusText(e.Status)
	if e.quota == nil {
		return gen.RequestOverlapProblem{Type: uri, Title: name, Status: gen.RequestOverlapStatus(e.Status), Detail: e.Detail,
			Instance: instance, Code: gen.RequestOverlapCode(e.Code), RequestIds: e.overlap}
	}
	usage := e.quota.Usage
	resets := nullable.NewNullNullable[time.Time]()
	if usage.ResetsAt != nil {
		resets = nullable.NewNullableWithValue(usage.ResetsAt.UTC())
	}
	return gen.QuotaExceededProblem{Type: uri, Title: name, Status: gen.QuotaExceededStatus(e.Status), Detail: e.Detail, Instance: instance,
		Code: gen.QuotaExceededCode(e.Code), Limit: int(*usage.Limit), Used: int(usage.Used), Remaining: int(*usage.Remaining), ResetsAt: resets}
}
