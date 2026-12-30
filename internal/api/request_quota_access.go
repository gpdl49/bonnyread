package api

import "github.com/gpdl49/bonnyread/internal/domain/identity/access"

// RequestQuotaReadKinds authorizes the lookup before the backend checks
// subject existence. A named-user aggregate spans all library groups. Its
// user:read grant must cover the entire kind.
func RequestQuotaReadKinds(p access.Principal, subjectID string, named bool) ([]string, error) {
	if !p.Authenticated() {
		return nil, &Problem{Status: 401, Code: "unauthenticated", Detail: "Authentication required."}
	}
	if err := checkTOTPEnrolment(p, false); err != nil {
		return nil, err
	}
	kinds := []string{access.KindMovie, access.KindTV, access.KindMusic, access.KindBook, access.KindComic}
	if !named && subjectID == p.UserID {
		return kinds, nil
	}
	denied := &PermissionDenied{Permission: "user:read", Problem: &Problem{Status: 403, Code: "forbidden", Detail: "This credential cannot read the requested user's quota."}}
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
