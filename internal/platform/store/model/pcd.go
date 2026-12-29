package model

import (
	"encoding/json"
	"time"
)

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

// PcdUpdatePreview is what pulling a commit would change (07-profiles
// PRF-094), computed by applying the pull in a transaction that is rolled
// back. Error is set when the commit could not be prepared.
type PcdUpdatePreview struct {
	Commit     string                  `json:"commit"`
	FromCommit string                  `json:"fromCommit,omitempty"`
	BuiltAt    time.Time               `json:"builtAt"`
	Error      string                  `json:"error,omitempty"`
	Blocked    bool                    `json:"blocked,omitempty"`
	Stats      PcdPullStats            `json:"stats"`
	Changes    []PcdPreviewChange      `json:"changes"`
	Conflicts  []PcdPreviewConflict    `json:"conflicts"`
	Profiles   []PcdPreviewProfileSlot `json:"profiles"`
	// Truncated reports that Changes was cut at the preview limit.
	Truncated bool `json:"truncated,omitempty"`
}

// PcdPreviewChange is one aggregate a pull adds, changes, renames or removes.
type PcdPreviewChange struct {
	EntityID int64             `json:"entityId"`
	Kind     string            `json:"kind"`
	Name     string            `json:"name"`
	OldName  string            `json:"oldName,omitempty"`
	Change   string            `json:"change"` // added, changed, removed, detached
	Fields   []PcdPreviewField `json:"fields,omitempty"`
}

// PcdPreviewField is one upstream path whose value changes; an absent side
// is omitted.
type PcdPreviewField struct {
	Path   string          `json:"path"`
	Before json.RawMessage `json:"before,omitempty"`
	After  json.RawMessage `json:"after,omitempty"`
}

// PcdPreviewConflict is a patch the pull would newly leave pending under the
// database's strategy.
type PcdPreviewConflict struct {
	EntityID int64  `json:"entityId"`
	Kind     string `json:"kind"`
	Name     string `json:"name"`
	Layer    string `json:"layer"`
	Path     string `json:"path"`
	Reason   string `json:"reason,omitempty"`
}

// PcdPreviewProfileSlot counts, for one bound materialised profile, the
// item slots whose cutoff-met state would change.
type PcdPreviewProfileSlot struct {
	ProfileID   int64  `json:"profileId"`
	Name        string `json:"name"`
	MediaKind   string `json:"mediaKind"`
	EntityID    int64  `json:"entityId"`
	Slots       int    `json:"slots"` // covered item slots evaluated
	BecomeMet   int    `json:"becomeMet"`
	BecomeUnmet int    `json:"becomeUnmet"`
}

// QualitySize is the size limits of one quality in a quality-size preset, in
// MB per minute as PCD stores them; a zero maximum means unlimited.
type QualitySize struct {
	Quality   string  `json:"quality"`
	Min       float64 `json:"min"`
	Max       float64 `json:"max"`
	Preferred float64 `json:"preferred"`
}
