package api

import (
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	requestpolicy "github.com/gpdl49/bonnyread/internal/domain/request"
)

// AuthorizeRequestHandoff checks, before any catalog lookup, that some
// assignment grants request:create for the kind.
func AuthorizeRequestHandoff(p access.Principal, kind string) error {
	return requestAccessProblem(requestpolicy.AuthorizeRequestHandoff(p, kind))
}

func AuthorizeDiscover(p access.Principal, kind string) error {
	return requestAccessProblem(requestpolicy.AuthorizeDiscover(p, kind))
}

type RequestProbe = requestpolicy.RequestProbe

const (
	RequestHidden      = requestpolicy.RequestHidden
	RequestSlotRefused = requestpolicy.RequestSlotRefused
	RequestCreatable   = requestpolicy.RequestCreatable
)

func ProbeRequestCreate(p access.Principal, target *access.Target, rights RequestSlotRights) (RequestProbe, error) {
	probe, err := requestpolicy.ProbeRequestCreate(p, target, rights)
	return probe, requestAccessProblem(err)
}
