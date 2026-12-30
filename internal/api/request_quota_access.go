package api

import (
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	requestpolicy "github.com/gpdl49/bonnyread/internal/domain/request"
)

func RequestQuotaReadKinds(p access.Principal, subjectID string, named bool) ([]string, error) {
	kinds, err := requestpolicy.RequestQuotaReadKinds(p, subjectID, named)
	return kinds, requestAccessProblem(err)
}
