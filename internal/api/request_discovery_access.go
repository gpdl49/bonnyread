package api

import (
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	"github.com/gpdl49/bonnyread/internal/domain/request"
)

// AuthorizeRequestHandoff checks, before any catalog lookup, that some
// assignment grants request:create for the kind.
func AuthorizeRequestHandoff(p access.Principal, kind string) error {
	return requestAccessProblem(request.AuthorizeRequestHandoff(p, kind))
}

func AuthorizeDiscover(p access.Principal, kind string) error {
	return requestAccessProblem(request.AuthorizeDiscover(p, kind))
}

type RequestProbe = request.RequestProbe

const (
	RequestHidden      = request.RequestHidden
	RequestSlotRefused = request.RequestSlotRefused
	RequestCreatable   = request.RequestCreatable
)

func ProbeRequestCreate(p access.Principal, target *access.Target, rights RequestSlotRights) (RequestProbe, error) {
	probe, err := request.ProbeRequestCreate(p, target, rights)
	return probe, requestAccessProblem(err)
}
