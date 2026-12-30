package model

// IntentOverrides are per-intent choices that override slot defaults and
// routing rules at fulfilment (DOM-066, DOM-068). Tags are labels stamped on
// the Title the intent creates (DOM-101); there is no Tag table yet.
type IntentOverrides struct {
	QualityProfileID *int64   `json:"quality_profile_id,omitempty"`
	RootFolderID     *string  `json:"root_folder_id,omitempty"`
	Tags             []string `json:"tags,omitempty"`
}

// ImportListSlotTemplate is an import list's per-slot template (DOM-096): the
// slot its intents target and optional quality profile and root folder
// overrides for the Titles they create.
type ImportListSlotTemplate struct {
	SlotDefinitionID string  `json:"slot_definition_id"`
	QualityProfileID *int64  `json:"quality_profile_id,omitempty"`
	RootFolderID     *string `json:"root_folder_id,omitempty"`
}

// ImportListFollowPolicy is the optional follow an import list creates for
// its targets, for example "entire artist" (DOM-096). Add and Monitor use the
// Follow vocabulary of DOM-073.
type ImportListFollowPolicy struct {
	Add     string `json:"add"`
	Monitor string `json:"monitor"`
}

// FileWitness records the identity of a verified regular file.
type FileWitness struct {
	Key        string
	Size       int64
	ModifiedNS int64
}

// RetiredFile is one entry of an import's retire set (06-import.md IMP-041,
// IMP-044): an existing library file that the placement replaces. The set is
// journaled before any file is touched, so a crash between Retire and Record
// can roll forward or restore the file.
type RetiredFile struct {
	// FileID is the replaced MediaFile.
	FileID int64 `json:"fileId"`
	Extra  bool  `json:"extra,omitempty"`
	// RootID and RelPath locate the file before it was retired.
	RootID  string `json:"rootId"`
	RelPath string `json:"relPath"`
	// SizeBytes is the file's size when the set was planned.
	SizeBytes int64        `json:"sizeBytes"`
	SHA256    string       `json:"sha256,omitempty"`
	Witness   *FileWitness `json:"witness,omitempty"`
	// Bin and BinPath are the recycle bin and the absolute path in it,
	// planned in the Record transaction; empty when the root has no recycle
	// bin and Clean deletes the file.
	RetiredSize *int64 `json:"retiredSize,omitempty"`
	RetiredKey  string `json:"retiredKey,omitempty"`
	Bin         string `json:"bin,omitempty"`
	BinPath     string `json:"binPath,omitempty"`
}

// DownloadTitleRemoved identifies a detached client-owned download.
const DownloadTitleRemoved = "title_removed"
