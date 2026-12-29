package model

// ProcessingFile is one file held by an external processing hold
// (05-downloads DLD-077–DLD-079). Path is relative to the working directory;
// Result is pending, ready or failed.
type ProcessingFile struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	Class  string `json:"class"`
	Result string `json:"result"`
	Detail string `json:"detail,omitempty"`
}
