package importpipeline

import "slices"

// Source is where an import request comes from (IMP-002).
type Source string

const (
	SourceDownload      Source = "download"
	SourceRescan        Source = "rescan"
	SourceLibraryImport Source = "library_import"
	SourceManual        Source = "manual"
	SourceWatch         Source = "watch"
)

// PayloadOwnership decides whether the transfer may give up the source
// (05-downloads.md DLD-083).
type PayloadOwnership string

const (
	// PayloadClientSeeding is a torrent still in its client: retain the
	// source.
	PayloadClientSeeding PayloadOwnership = "client_seeding"
	// PayloadClientDone is a finished Usenet or blackhole item whose client
	// copy is removed after import: move allowed.
	PayloadClientDone PayloadOwnership = "client_done"
	// PayloadOwned is extraction, DDL or processing-hold output: move within
	// the staging filesystem.
	PayloadOwned PayloadOwnership = "owned"
	// PayloadInPlace is a library file imported where it lies.
	PayloadInPlace PayloadOwnership = "in_place"
)

// RetainsSource reports whether the transfer must keep the source (IMP-049
// retain order).
func (p PayloadOwnership) RetainsSource() bool {
	return p == PayloadClientSeeding
}

// Mode is the requested import mode (IMP-002).
type Mode string

const (
	ModeAuto    Mode = "auto"
	ModeMove    Mode = "move"
	ModeCopy    Mode = "copy"
	ModeInPlace Mode = "in_place"
)

// Target is one (Item, SlotDefinition) a download is meant to fill (D20,
// DLD-047). TargetID is the DownloadTarget row when one exists.
type Target struct {
	TargetID int64  `json:"targetId,omitempty"`
	ItemID   int64  `json:"itemId"`
	SlotID   string `json:"slotId"`
}

// GrabContext is what the grab knew (IMP-002): its targets and release.
type GrabContext struct {
	Targets      []Target `json:"targets"`
	ReleaseTitle string   `json:"releaseTitle,omitempty"`
	ReleaseID    string   `json:"releaseId,omitempty"`
	IndexerID    string   `json:"indexerId,omitempty"`
}

// ItemRef restricts a manual import or rescan to one item or container.
type ItemRef struct {
	Kind string `json:"kind"`
	ID   int64  `json:"id"`
}

// Request is the ImportRequest (IMP-002, DLD-082). Paths are local; remote
// path mappings are already applied.
type Request struct {
	ID          string           `json:"id"`
	Source      Source           `json:"source"`
	Paths       []string         `json:"paths"`
	DownloadID  string           `json:"downloadId,omitempty"`
	Grab        *GrabContext     `json:"grab,omitempty"`
	Payload     PayloadOwnership `json:"payload"`
	Mode        Mode             `json:"mode"`
	Overrides   []Code           `json:"overrides,omitempty"`
	ScopeItem   *ItemRef         `json:"scopeItem,omitempty"`
	AllowRemote bool             `json:"allowRemote,omitempty"`
}

// Overridden reports whether the reason policy or the user accepted code
// for this request (DLD-085 overridable).
func (r Request) Overridden(code Code) bool {
	return slices.Contains(r.Overrides, code)
}

// Targets returns the grab's targets, or none for a non-download source.
// The importer resolves items from the targets, never from the title
// (DLD-082).
func (r Request) Targets() []Target {
	if r.Grab == nil {
		return nil
	}
	return r.Grab.Targets
}
