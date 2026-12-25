package model

// PcdAppliedOp identifies an operation or tweak by its replay path and content.
type PcdAppliedOp struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

// PcdProblem is one problem recorded on an entity without failing the pull
// (07-profiles PRF-025): an unmapped value, a regex that does not compile, a
// name collision.
type PcdProblem struct {
	Code   string `json:"code"`
	Path   string `json:"path,omitempty"`
	Detail string `json:"detail"`
}

// PcdRename is one upstream rename applied by a pull (PRF-029, PRF-030).
type PcdRename struct {
	Kind    string `json:"kind"`
	OldName string `json:"oldName"`
	NewName string `json:"newName"`
	// Journal is false for a rename inferred from equal content.
	Journal bool `json:"journal"`
}

// PcdPullStats summarises one pull (07-profiles §4 PcdPull).
type PcdPullStats struct {
	Added     int         `json:"added"`
	Changed   int         `json:"changed"`
	Removed   int         `json:"removed"`
	Detached  int         `json:"detached"`
	Unchanged int         `json:"unchanged"`
	Conflicts int         `json:"conflicts"`
	Renames   []PcdRename `json:"renames,omitempty"`
	// Notices lists non-fatal findings: unknown tables, undecoded tables.
	Notices []string `json:"notices,omitempty"`
	// File and Error describe a blocked or failed pull (PRF-024).
	File  string `json:"file,omitempty"`
	Error string `json:"error,omitempty"`
}
