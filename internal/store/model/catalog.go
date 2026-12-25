package model

// Medium is one disc or other carrier of an album release (DOM-020).
type Medium struct {
	Number int    `json:"number"`
	Format string `json:"format,omitempty"`
	Name   string `json:"name,omitempty"`
}

// LinkCoverage is the part of an item that a file covers beyond one plain
// item: a comic issue range or a special version (DOM-058).
type LinkCoverage struct {
	From           *float64 `json:"from,omitempty"`
	To             *float64 `json:"to,omitempty"`
	SpecialVersion string   `json:"special_version,omitempty"`
}
