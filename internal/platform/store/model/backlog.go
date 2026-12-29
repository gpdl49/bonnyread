package model

// FilterNode is one node of a BacklogRule filter in Profilarr's upgrade
// filter shape (05-downloads.md DLD-114): a group combines its children
// with match "all" (AND) or "any" (OR); a rule compares one library field
// with an operator and a value. internal/domain/acquisition/backlog evaluates and validates it.
type FilterNode struct {
	Type     string       `json:"type"`
	Match    string       `json:"match,omitempty"`
	Children []FilterNode `json:"children,omitempty"`
	Field    string       `json:"field,omitempty"`
	Operator string       `json:"operator,omitempty"`
	Value    any          `json:"value,omitempty"`
}

// SearchOutcome is the result a dispatched SearchIntent ends with
// (DLD-118).
type SearchOutcome struct {
	// Result is searched, failed, dropped or superseded.
	Result string `json:"result"`
	// Reason details a drop or failure, such as recurrence.
	Reason string `json:"reason,omitempty"`
	// Grabbed lists the downloads committed for the search once the
	// evaluation signal reports them (OPN-209).
	Grabbed []string `json:"grabbed,omitempty"`
}
