package api

import (
	"errors"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	requestpolicy "github.com/gpdl49/bonnyread/internal/domain/request"
)

const requestCreate = "request:create"

type RequestSlotRights = requestpolicy.RequestSlotRights
type RequestWrite = requestpolicy.RequestWrite

func DefaultRequestSlotRights(defaultSlot bool) RequestSlotRights {
	return requestpolicy.DefaultRequestSlotRights(defaultSlot)
}

// PermissionDenied is a 403 for a permission that the principal lacks. The
// backend records it once any transaction has rolled back (IAM-091).
type PermissionDenied struct {
	*Problem
	Permission string
}

func (e *PermissionDenied) Unwrap() error { return e.Problem }

func requestAccessProblem(err error) error {
	if denied, ok := errors.AsType[*requestpolicy.PermissionDenied](err); ok {
		return &PermissionDenied{Permission: denied.Permission, Problem: &Problem{
			Status: denied.Status, Code: denied.Code, Detail: denied.Detail,
		}}
	}
	return AccessProblem(err)
}

func checkRequestGrant(p access.Principal, permission string) error {
	return requestAccessProblem(requestpolicy.CheckRequestGrant(p, permission))
}

func RequestReadScope(p access.Principal) (access.Scope, error) {
	scope, err := requestpolicy.RequestReadScope(p)
	return scope, requestAccessProblem(err)
}

func AuthorizeRequestRead(p access.Principal, target *access.Target) error {
	return requestAccessProblem(requestpolicy.AuthorizeRequestRead(p, target))
}

func WithAuthorizedRequestWrite(p access.Principal, write RequestWrite, work func(bool) error) error {
	auto, err := requestpolicy.AuthorizeRequestWrite(p, write)
	if err != nil {
		return requestAccessProblem(err)
	}
	return work(auto)
}

func RequestCreateRoles(p access.Principal, kind string) []string {
	return requestpolicy.RequestCreateRoles(p, kind)
}
