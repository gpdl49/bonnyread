package api

import (
	"errors"
	"slices"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/gpdl49/bonnyread/internal/api/gen"
)

const (
	requestCreate  = "request:create"
	requestRead    = "request:read"
	requestUpdate  = "request:update"
	requestApprove = "request:approve"
)

// RequestSlotRights are the resolved settings of the selected slot (IAM-068).
// An explicitly empty role list grants no access.
type RequestSlotRights struct {
	RequestableBy  []string
	AutoApproveFor []string
}

// DefaultRequestSlotRights supplies IAM-069 defaults for unconfigured slots.
func DefaultRequestSlotRights(defaultSlot bool) RequestSlotRights {
	auto := []string{string(gen.RoleOwner), string(gen.RoleAdmin), string(gen.RoleManager)}
	if defaultSlot {
		auto = append(auto, string(gen.RoleMember))
	}
	allowed := slices.Clone(auto)
	if defaultSlot {
		allowed = append(allowed, string(gen.RoleRequester))
	}
	return RequestSlotRights{RequestableBy: allowed, AutoApproveFor: auto}
}

// PermissionDenied is a 403 for a permission that the principal lacks. The
// backend records it once any transaction has rolled back (IAM-091).
type PermissionDenied struct {
	*Problem
	Permission string
}

func (e *PermissionDenied) Unwrap() error { return e.Problem }

// authorizeRequest is Authorize with a 403 that names the missing permission.
func authorizeRequest(p access.Principal, perm string, t *access.Target) error {
	err := AccessProblem(access.Authorize(p, perm, t))
	var problem *Problem
	if errors.As(err, &problem) && problem.Status == 403 {
		return &PermissionDenied{Problem: problem, Permission: perm}
	}
	return err
}

// checkRequestGrant checks the principal before revealing whether a target
// exists. A route guard will audit denials it makes before the handler runs.
func checkRequestGrant(p access.Principal, perm string) error {
	if !p.Authenticated() {
		return &Problem{Status: 401, Code: "unauthenticated", Detail: "Authentication required."}
	}
	if err := checkTOTPEnrolment(p, false); err != nil {
		return err
	}
	// The legacy CLI grants-only representation has no assignment roles or
	// ownership. Draft request access requires the backend-resolved assignments.
	if len(p.Assignments) == 0 {
		return &PermissionDenied{Problem: &Problem{Status: 403, Code: "forbidden", Detail: "No request role assignment."}, Permission: perm}
	}
	return authorizeRequest(p, perm, nil)
}

// RequestReadScope is the scope to apply before list pagination (IAM-064).
func RequestReadScope(p access.Principal) (access.Scope, error) {
	if err := checkRequestGrant(p, requestRead); err != nil {
		return access.Scope{}, err
	}
	return access.ScopeFilter(p, requestRead), nil
}

// AuthorizeRequestRead uses the original requester and current placement of
// the resolved row. Pass nil for a missing row.
func AuthorizeRequestRead(p access.Principal, target *access.Target) error {
	if err := checkRequestGrant(p, requestRead); err != nil {
		return err
	}
	return authorizeRequestRow(p, requestRead, target)
}

func authorizeRequestRow(p access.Principal, perm string, target *access.Target) error {
	if target == nil || target.Kind == "" || target.OwnerID == "" {
		return &Problem{Status: 404, Code: "not_found", Detail: "Not found."}
	}
	return authorizeRequest(p, perm, target)
}

// RequestWrite names the write to authorize. Targets and slot rights must be
// resolved by the backend in the write transaction, never taken from the wire.
// Target is nil for an absent record. For creation its owner is always derived
// from the principal. Replacement is the destination placement on a slot change,
// or the placement that a retried request was approved for.
type RequestWrite struct {
	Operation   string
	Target      *access.Target
	SlotRights  RequestSlotRights
	Replacement *access.Target
	BypassQuota bool
}

// WithAuthorizedRequestWrite runs replay lookup or new work only after current
// permissions have passed. autoApprove reports slot eligibility at creation;
// on a replay miss the callback calls the atomic quota/overlap store API
// in the same transaction. Any returned existing row must remain in read scope.
func WithAuthorizedRequestWrite(p access.Principal, w RequestWrite, work func(autoApprove bool) error) error {
	var perm string
	switch w.Operation {
	case "createUserRequest":
		perm = requestCreate
	case "withdrawUserRequest":
		perm = requestUpdate
	case "approveUserRequest", "declineUserRequest", "retryUserRequest":
		perm = requestApprove
	default:
		return errors.New("unknown request write operation")
	}
	if err := checkRequestGrant(p, perm); err != nil {
		return err
	}
	target := w.Target
	if perm == requestCreate && target != nil {
		owned := *target
		owned.OwnerID = p.UserID
		target = &owned
	}
	if err := authorizeRequestRow(p, perm, target); err != nil {
		return err
	}
	if w.Replacement != nil {
		if w.Operation != "approveUserRequest" && w.Operation != "retryUserRequest" {
			return errors.New("another destination requires approval or a retry")
		}
		dst := *w.Replacement
		dst.OwnerID = target.OwnerID
		if err := authorizeRequestRow(p, perm, &dst); err != nil {
			return err
		}
		if dst.Kind != target.Kind {
			return errors.New("incompatible replacement slot kind")
		}
	}
	autoApprove := false
	if perm == requestCreate {
		roles := access.ScopeFilter(p, perm)
		if !roles.HasRole(*target, w.SlotRights.RequestableBy) {
			return &PermissionDenied{Problem: &Problem{Status: 403, Code: "slot_not_requestable", Detail: "This slot is not requestable by the principal."}, Permission: perm}
		}
		autoApprove = roles.HasRole(*target, w.SlotRights.AutoApproveFor)
	}
	if w.BypassQuota {
		if perm != requestCreate && w.Operation != "approveUserRequest" {
			return errors.New("quota bypass requires creation or approval")
		}
		if err := authorizeRequest(p, requestApprove, target); err != nil {
			return err
		}
	}
	return work(autoApprove)
}

// RequestCreateRoles resolves the roles used for quota defaults (IAM-081).
func RequestCreateRoles(p access.Principal, kind string) []string {
	return access.RolesForKind(p, requestCreate, kind)
}
