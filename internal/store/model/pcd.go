package model

// PcdAppliedOp identifies an operation or tweak by its replay path and content.
type PcdAppliedOp struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}
