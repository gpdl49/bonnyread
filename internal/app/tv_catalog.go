package app

import (
	"errors"

	"github.com/gpdl49/bonnyread/internal/kinds/tv"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
)

func tvProblem(err error) error {
	if p, ok := errors.AsType[*tv.Problem](err); ok {
		if p.Candidates != nil {
			return &httpapi.Problem{Status: p.Status, Code: p.Code, Detail: p.Detail, Candidates: httpapi.TVMetadataCandidates(p.Candidates)}
		}
		return problem(p.Status, p.Code, p.Detail)
	}
	return err
}

func tvProviderProblem(err error) error {
	return tvProblem(tv.ProviderProblem(err))
}
