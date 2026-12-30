package scanning

const (
	ScanCompletedEvent        = "library.scan_completed"
	UnmappedFoundEvent        = "library.unmapped_found"
	FileMovedEvent            = "file.moved"
	FileDeletedEvent          = "file.deleted"
	LibraryFileDeletedMissing = "missing_from_disk"
)

type scanEvent struct {
	Counts      *eventCounts `json:"counts,omitempty"`
	Folders     *[]string    `json:"folders,omitempty"`
	From        *string      `json:"from,omitempty"`
	ItemId      *string      `json:"itemId,omitempty"`
	MediaFileId *string      `json:"mediaFileId,omitempty"`
	Mode        *string      `json:"mode,omitempty"`
	Path        *string      `json:"path,omitempty"`
	Reason      *string      `json:"reason,omitempty"`
	RootId      string       `json:"rootId"`
	Scope       *string      `json:"scope,omitempty"`
	Status      *string      `json:"status,omitempty"`
	To          *string      `json:"to,omitempty"`
	Type        string       `json:"type"`
}

type eventCounts struct {
	Changed       int `json:"changed"`
	Deleted       int `json:"deleted"`
	ExtrasAdded   int `json:"extrasAdded"`
	ExtrasRemoved int `json:"extrasRemoved"`
	Missing       int `json:"missing"`
	Moved         int `json:"moved"`
	New           int `json:"new"`
	Reappeared    int `json:"reappeared"`
	Scanned       int `json:"scanned"`
	Unmapped      int `json:"unmapped"`
}
