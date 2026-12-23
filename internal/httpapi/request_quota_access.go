package httpapi

// RequestQuotaReadKinds authorizes the lookup before the backend checks
// subject existence. A named-user aggregate spans all library groups. Its
// user:read grant must cover the entire kind, including adult opt-in.
func RequestQuotaReadKinds(p Principal, subjectID string, named bool) ([]string, error) {
	if !p.Authenticated() {
		return nil, &Problem{Status: 401, Code: "unauthenticated", Detail: "Authentication required."}
	}
	if err := p.checkTOTPEnrolment(false); err != nil {
		return nil, err
	}
	kinds := []string{KindMovie, KindTV, KindMusic, KindBook, KindAdult, KindComic}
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

// CanAccessWholeKindQuota requires one assignment covering the whole kind. Quotas
// span all library groups. Ownership applies only to an individual override.
func (p Principal) CanAccessWholeKindQuota(permission, kind, subject string) bool {
	for _, a := range p.Assignments {
		if p.grants(a, permission) && a.coversKind(kind) && len(a.LibraryGroups) == 0 &&
			(a.Ownership != OwnershipOwn || subject != "" && p.UserID == subject) {
			return true
		}
	}
	return false
}
