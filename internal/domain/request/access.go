package request

import (
	"errors"
	"slices"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/user"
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
	auto := []string{string(user.RoleOwner), string(user.RoleAdmin), string(user.RoleManager)}
	if defaultSlot {
		auto = append(auto, string(user.RoleMember))
	}
	allowed := slices.Clone(auto)
	if defaultSlot {
		allowed = append(allowed, string(user.RoleRequester))
	}
	return RequestSlotRights{RequestableBy: allowed, AutoApproveFor: auto}
}

// PermissionDenied is a 403 for a permission that the principal lacks. The
// backend records it once any transaction has rolled back (IAM-091).
type PermissionDenied struct {
	*access.Denial
	Permission string
}

func (e *PermissionDenied) Unwrap() error { return e.Denial }

// authorizeRequest is Authorize with a 403 that names the missing permission.
func authorizeRequest(p access.Principal, perm string, t *access.Target) error {
	err := access.Authorize(p, perm, t)
	var problem *access.Denial
	if errors.As(err, &problem) && problem.Status == 403 {
		return &PermissionDenied{Denial: problem, Permission: perm}
	}
	return err
}

// CheckRequestGrant checks the principal before revealing whether a target
// exists. A route guard will audit denials it makes before the handler runs.
func CheckRequestGrant(p access.Principal, perm string) error {
	if !p.Authenticated() {
		return &access.Denial{Status: 401, Code: "unauthenticated", Detail: "Authentication required."}
	}
	if p.TOTPEnrolmentRequired {
		return &access.Denial{Status: 403, Code: "totp_enrolment_required", Detail: "Set up two-step verification before using this server."}
	}
	// The legacy CLI grants-only representation has no assignment roles or
	// ownership. Draft request access requires the backend-resolved assignments.
	if len(p.Assignments) == 0 {
		return &PermissionDenied{Denial: &access.Denial{Status: 403, Code: "forbidden", Detail: "No request role assignment."}, Permission: perm}
	}
	return authorizeRequest(p, perm, nil)
}

// RequestReadScope is the scope to apply before list pagination (IAM-064).
func RequestReadScope(p access.Principal) (access.Scope, error) {
	if err := CheckRequestGrant(p, requestRead); err != nil {
		return access.Scope{}, err
	}
	return access.ScopeFilter(p, requestRead), nil
}

// AuthorizeRequestRead uses the original requester and current placement of
// the resolved row. Pass nil for a missing row.
func AuthorizeRequestRead(p access.Principal, target *access.Target) error {
	if err := CheckRequestGrant(p, requestRead); err != nil {
		return err
	}
	return authorizeRequestRow(p, requestRead, target)
}

func authorizeRequestRow(p access.Principal, perm string, target *access.Target) error {
	if target == nil || target.Kind == "" || target.OwnerID == "" {
		return &access.Denial{Status: 404, Code: "not_found", Detail: "Not found."}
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

// AuthorizeRequestWrite checks current permission before replay or mutation
// and returns the slot's auto-approval eligibility.
func AuthorizeRequestWrite(p access.Principal, w RequestWrite) (bool, error) {
	var perm string
	switch w.Operation {
	case "createUserRequest":
		perm = requestCreate
	case "withdrawUserRequest":
		perm = requestUpdate
	case "approveUserRequest", "declineUserRequest", "retryUserRequest":
		perm = requestApprove
	default:
		return false, errors.New("unknown request write operation")
	}
	if err := CheckRequestGrant(p, perm); err != nil {
		return false, err
	}
	target := w.Target
	if perm == requestCreate && target != nil {
		owned := *target
		owned.OwnerID = p.UserID
		target = &owned
	}
	if err := authorizeRequestRow(p, perm, target); err != nil {
		return false, err
	}
	if w.Replacement != nil {
		if w.Operation != "approveUserRequest" && w.Operation != "retryUserRequest" {
			return false, errors.New("another destination requires approval or a retry")
		}
		dst := *w.Replacement
		dst.OwnerID = target.OwnerID
		if err := authorizeRequestRow(p, perm, &dst); err != nil {
			return false, err
		}
		if dst.Kind != target.Kind {
			return false, errors.New("incompatible replacement slot kind")
		}
	}
	autoApprove := false
	if perm == requestCreate {
		roles := access.ScopeFilter(p, perm)
		if !roles.HasRole(*target, w.SlotRights.RequestableBy) {
			return false, &PermissionDenied{Denial: &access.Denial{Status: 403, Code: "slot_not_requestable", Detail: "This slot is not requestable by the principal."}, Permission: perm}
		}
		autoApprove = roles.HasRole(*target, w.SlotRights.AutoApproveFor)
	}
	if w.BypassQuota {
		if perm != requestCreate && w.Operation != "approveUserRequest" {
			return false, errors.New("quota bypass requires creation or approval")
		}
		if err := authorizeRequest(p, requestApprove, target); err != nil {
			return false, err
		}
	}
	return autoApprove, nil
}

// RequestCreateRoles resolves the roles used for quota defaults (IAM-081).
func RequestCreateRoles(p access.Principal, kind string) []string {
	return access.RolesForKind(p, requestCreate, kind)
}

// RequestQuotaReadKinds authorizes the lookup before the backend checks
// subject existence. A named-user aggregate spans all library groups. Its
// user:read grant must cover the entire kind.
func RequestQuotaReadKinds(p access.Principal, subjectID string, named bool) ([]string, error) {
	if !p.Authenticated() {
		return nil, &access.Denial{Status: 401, Code: "unauthenticated", Detail: "Authentication required."}
	}
	if p.TOTPEnrolmentRequired {
		return nil, NewProblem(403, "totp_enrolment_required", "Set up two-step verification before using this server.")
	}
	kinds := []string{access.KindMovie, access.KindTV, access.KindMusic, access.KindBook, access.KindComic}
	if !named && subjectID == p.UserID {
		return kinds, nil
	}
	denied := &PermissionDenied{Permission: "user:read", Denial: &access.Denial{Status: 403, Code: "forbidden", Detail: "This credential cannot read the requested user's quota."}}
	if !p.Can("user:read") {
		return nil, denied
	}
	var readable []string
	for _, kind := range kinds {
		if p.CanAccessWholeKindQuota("user:read", kind, subjectID) {
			readable = append(readable, kind)
		}
	}
	if len(readable) == 0 {
		return nil, denied
	}
	return readable, nil
}

// AuthorizeRequestHandoff checks, before any catalog lookup, that some
// assignment grants request:create for the kind.
func AuthorizeRequestHandoff(p access.Principal, kind string) error {
	if err := CheckRequestGrant(p, requestCreate); err != nil {
		return err
	}
	if len(RequestCreateRoles(p, kind)) == 0 {
		return &PermissionDenied{Denial: &access.Denial{Status: 403, Code: "forbidden", Detail: "This credential cannot request this media kind."}, Permission: requestCreate}
	}
	return nil
}
