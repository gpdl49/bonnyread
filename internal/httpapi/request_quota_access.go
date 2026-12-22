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
		for _, a := range p.Assignments {
			if p.grants(a, "user:read") && len(a.LibraryGroups) == 0 && a.coversKind(kind) &&
				(a.Ownership != OwnershipOwn || p.UserID == subjectID) {
				readable = append(readable, kind)
				break
			}
		}
	}
	if len(readable) == 0 {
		return nil, denied
	}
	return readable, nil
}
