package profiles

// Error describes a policy refusal that the adapter renders as a problem.
type Error struct {
	Code   string
	Detail string
}

func (e *Error) Error() string { return e.Detail }

func profileError(code, detail string) error { return &Error{Code: code, Detail: detail} }
