package api

import (
	"errors"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
)

const discoverRead = "discover:read"

// AuthorizeDiscover checks that a discover:read grant covers the media kind.
// Discovery is scoped by kind alone (IAM-062), so a kind outside every
// assignment is a missing permission: 403, not a hidden row.
func AuthorizeDiscover(p access.Principal, kind string) error {
	if !p.Authenticated() {
		return &Problem{Status: 401, Code: "unauthenticated", Detail: "Authentication required."}
	}
	if err := checkTOTPEnrolment(p, false); err != nil {
		return err
	}
	if !access.ScopeFilter(p, discoverRead).Contains(access.Target{Kind: kind}) {
		return &PermissionDenied{Problem: &Problem{Status: 403, Code: "forbidden", Detail: "This credential cannot discover this media kind."}, Permission: discoverRead}
	}
	return nil
}

// AuthorizeRequestHandoff checks, before any catalog lookup, that some
// assignment grants request:create for the kind.
func AuthorizeRequestHandoff(p access.Principal, kind string) error {
	if err := checkRequestGrant(p, requestCreate); err != nil {
		return err
	}
	if len(RequestCreateRoles(p, kind)) == 0 {
		return &PermissionDenied{Problem: &Problem{Status: 403, Code: "forbidden", Detail: "This credential cannot request this media kind."}, Permission: requestCreate}
	}
	return nil
}

// RequestProbe is what creating a request for a target would do.
type RequestProbe int

const (
	// RequestHidden: creation would refuse the target as absent. Callers
	// must report it exactly like a target that does not exist.
	RequestHidden RequestProbe = iota
	// RequestSlotRefused: the target is in scope, but no role of the
	// principal is in the slot's requestableBy (IAM-069).
	RequestSlotRefused
	// RequestCreatable: creation would pass authorization.
	RequestCreatable
)

// ProbeRequestCreate runs the createUserRequest authorization of
// WithAuthorizedRequestWrite without its work, so a read can tell a caller
// what creation would accept. Every refusal other than the slot's, including a
// 403 for a target the principal can see but not request, is RequestHidden, so
// the answer never depends on library groups outside the caller's request
// scope. Nothing is audited.
func ProbeRequestCreate(p access.Principal, target *access.Target, rights RequestSlotRights) (RequestProbe, error) {
	err := WithAuthorizedRequestWrite(p, RequestWrite{Operation: "createUserRequest", Target: target, SlotRights: rights},
		func(bool) error { return nil })
	if err == nil {
		return RequestCreatable, nil
	}
	if problem, ok := errors.AsType[*Problem](err); ok {
		if problem.Code == "slot_not_requestable" {
			return RequestSlotRefused, nil
		}
		if problem.Status == 403 || problem.Status == 404 {
			return RequestHidden, nil
		}
	}
	return RequestHidden, err
}
