// Package importpipeline holds the kind-neutral contract of the import
// pipeline (06-import.md §1, §7, §12): the typed rejections every decision
// spec returns, the ImportRequest and ImportOutcome, the outcome status, and
// the download lifecycle's reason policy that turns an outcome into a
// download phase (05-downloads.md §12, DLD-082–DLD-088).
//
// The package is pure: it reads no clock, filesystem or database. Movie, TV
// episode and TV pack imports call it to classify what they refused, so the
// three paths share one decision framework and one reason policy.
package importpipeline

import (
	"maps"
	"slices"
)

// Code is a stable rejection code (IMP-030). Codes are part of the API and
// event contract: new codes may be added, existing codes never change
// meaning.
type Code string

// Class is the importer's own classification of a rejection (IMP-029).
type Class string

const (
	Transient Class = "transient"
	Permanent Class = "permanent"
	NeedsUser Class = "needs_user"
)

// Scope is what a rejection applies to (IMP-029).
type Scope string

const (
	ScopeFile      Scope = "file"
	ScopeUnit      Scope = "unit"
	ScopePlacement Scope = "placement"
	ScopeRequest   Scope = "request"
)

// Rejection is the result of a decision spec that refuses (IMP-029).
// User-visible text is rendered from Code and Params; there is no free-text
// reason.
type Rejection struct {
	Code   Code              `json:"code"`
	Class  Class             `json:"class"`
	Scope  Scope             `json:"scope"`
	Benign bool              `json:"benign,omitempty"`
	Params map[string]string `json:"params,omitempty"`
}

// Source codes (IMP-030).
const (
	FileLocked            Code = "FileLocked"
	SourceMissing         Code = "SourceMissing"
	SourceNotAccessible   Code = "SourceNotAccessible"
	Unpacking             Code = "Unpacking"
	UnsupportedExtension  Code = "UnsupportedExtension"
	UserRejectedExtension Code = "UserRejectedExtension"
	DangerousFile         Code = "DangerousFile"
	ExecutableFile        Code = "ExecutableFile"
	ArchiveFile           Code = "ArchiveFile"
	NoMediaFiles          Code = "NoMediaFiles"
	ProbeFailed           Code = "ProbeFailed"
	NoAudioTrack          Code = "NoAudioTrack"
	Sample                Code = "Sample"
	SampleIndeterminate   Code = "SampleIndeterminate"
)

// Identification codes (IMP-030).
const (
	Unparseable              Code = "Unparseable"
	UnknownItem              Code = "UnknownItem"
	AmbiguousMatch           Code = "AmbiguousMatch"
	GrabMismatch             Code = "GrabMismatch"
	FolderMismatch           Code = "FolderMismatch"
	UnverifiedSceneNumbering Code = "UnverifiedSceneNumbering"
	MissingAbsoluteNumber    Code = "MissingAbsoluteNumber"
	TitleRequired            Code = "TitleRequired"
	PartialSeason            Code = "PartialSeason"
	FullSeasonRequired       Code = "FullSeasonRequired"
	MultiSeason              Code = "MultiSeason"
	SplitEpisode             Code = "SplitEpisode"
	DistanceTooHigh          Code = "DistanceTooHigh"
	MissingTracks            Code = "MissingTracks"
	UnmatchedFiles           Code = "UnmatchedFiles"
	FewerTracksThanExisting  Code = "FewerTracksThanExisting"
	WrongMedium              Code = "WrongMedium"
)

// Slot codes (IMP-030).
const (
	NoSlotAccepts Code = "NoSlotAccepts"
	SlotAmbiguous Code = "SlotAmbiguous"
)

// Upgrade codes (IMP-030).
const (
	AlreadyImported             Code = "AlreadyImported"
	NotQualityUpgrade           Code = "NotQualityUpgrade"
	NotRevisionUpgrade          Code = "NotRevisionUpgrade"
	NotCustomFormatUpgrade      Code = "NotCustomFormatUpgrade"
	ExistingFileCoversMoreItems Code = "ExistingFileCoversMoreItems"
)

// Destination codes (IMP-030). DestinationInvalid is an additive code (A7):
// the naming engine rendered no usable library path for the placement.
const (
	MinimumFreeSpace    Code = "MinimumFreeSpace"
	RootFolderMissing   Code = "RootFolderMissing"
	DestinationOccupied Code = "DestinationOccupied"
	DestinationInvalid  Code = "DestinationInvalid"
)

// Lifecycle codes that are not importer rejections but share the reason
// policy (DLD-084, DLD-085): extraction and processing-hold failures written
// by the download lifecycle, and the budget of a transient rejection running
// out.
const (
	ExtractCorrupt          Code = "extract_corrupt"
	ExtractLimitExceeded    Code = "extract_limit_exceeded"
	ExtractPasswordRequired Code = "extract_password_required"
	ExtractUnsupported      Code = "extract_unsupported"
	ProcessingFailed        Code = "processing_failed"
	ProcessingTimeout       Code = "processing_timeout"
	TransientExhausted      Code = "transient_exhausted"
)

type codeSpec struct {
	class  Class
	scope  Scope
	benign bool
}

// codes is the importer's classification of every known code (IMP-030).
// PartialSeason, FullSeasonRequired and MultiSeason carry no class in the
// IMP-030 table; they share SplitEpisode's needs_user.
var codes = map[Code]codeSpec{
	FileLocked:            {Transient, ScopeFile, false},
	SourceMissing:         {Permanent, ScopeFile, false},
	SourceNotAccessible:   {NeedsUser, ScopeRequest, false},
	Unpacking:             {Transient, ScopeRequest, false},
	UnsupportedExtension:  {Permanent, ScopeFile, false},
	UserRejectedExtension: {Permanent, ScopeFile, false},
	DangerousFile:         {Permanent, ScopeFile, false},
	ExecutableFile:        {Permanent, ScopeFile, false},
	ArchiveFile:           {Permanent, ScopeFile, false},
	NoMediaFiles:          {Permanent, ScopeRequest, false},
	ProbeFailed:           {NeedsUser, ScopeFile, false},
	NoAudioTrack:          {Permanent, ScopeFile, false},
	Sample:                {Permanent, ScopeFile, true},
	SampleIndeterminate:   {NeedsUser, ScopeFile, false},

	Unparseable:              {NeedsUser, ScopeUnit, false},
	UnknownItem:              {NeedsUser, ScopeUnit, false},
	AmbiguousMatch:           {NeedsUser, ScopeUnit, false},
	GrabMismatch:             {NeedsUser, ScopeUnit, false},
	FolderMismatch:           {NeedsUser, ScopeUnit, false},
	UnverifiedSceneNumbering: {NeedsUser, ScopeUnit, false},
	MissingAbsoluteNumber:    {NeedsUser, ScopeUnit, false},
	TitleRequired:            {Transient, ScopeUnit, false},
	PartialSeason:            {NeedsUser, ScopeUnit, false},
	FullSeasonRequired:       {NeedsUser, ScopeUnit, false},
	MultiSeason:              {NeedsUser, ScopeUnit, false},
	SplitEpisode:             {NeedsUser, ScopeUnit, false},
	DistanceTooHigh:          {NeedsUser, ScopeUnit, false},
	MissingTracks:            {NeedsUser, ScopeUnit, false},
	UnmatchedFiles:           {NeedsUser, ScopeUnit, false},
	FewerTracksThanExisting:  {NeedsUser, ScopeUnit, false},
	WrongMedium:              {Permanent, ScopeUnit, false},

	NoSlotAccepts: {Permanent, ScopePlacement, false},
	SlotAmbiguous: {NeedsUser, ScopeUnit, false},

	AlreadyImported:             {Permanent, ScopePlacement, true},
	NotQualityUpgrade:           {Permanent, ScopePlacement, false},
	NotRevisionUpgrade:          {Permanent, ScopePlacement, false},
	NotCustomFormatUpgrade:      {Permanent, ScopePlacement, false},
	ExistingFileCoversMoreItems: {Permanent, ScopePlacement, false},

	MinimumFreeSpace:    {Transient, ScopePlacement, false},
	RootFolderMissing:   {Transient, ScopePlacement, false},
	DestinationOccupied: {NeedsUser, ScopePlacement, false},
	DestinationInvalid:  {NeedsUser, ScopePlacement, false},

	ExtractCorrupt:          {Permanent, ScopeRequest, false},
	ExtractLimitExceeded:    {Permanent, ScopeRequest, false},
	ExtractPasswordRequired: {NeedsUser, ScopeRequest, false},
	ExtractUnsupported:      {NeedsUser, ScopeRequest, false},
	ProcessingFailed:        {NeedsUser, ScopeRequest, false},
	ProcessingTimeout:       {NeedsUser, ScopeRequest, false},
	TransientExhausted:      {NeedsUser, ScopeRequest, false},
}

// Known reports whether code is a defined rejection code.
func Known(code Code) bool {
	_, ok := codes[code]
	return ok
}

// Codes returns every defined code in sorted order.
func Codes() []Code {
	return slices.Sorted(maps.Keys(codes))
}

// Reject returns the rejection for code with its defined class, scope and
// benign flag. An unknown code needs the user, so a new refusal is never
// silently retried or failed.
func Reject(code Code, params map[string]string) Rejection {
	spec, ok := codes[code]
	if !ok {
		spec = codeSpec{NeedsUser, ScopeUnit, false}
	}
	return Rejection{Code: code, Class: spec.class, Scope: spec.scope, Benign: spec.benign, Params: params}
}

// WithScope returns a copy of r with another scope, for codes that apply at
// more than one scope (for example NoSlotAccepts at placement or unit).
func (r Rejection) WithScope(scope Scope) Rejection {
	r.Scope = scope
	return r
}
