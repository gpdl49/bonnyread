package service

import (
	"time"

	"github.com/oapi-codegen/nullable"
)

type NamingAssignment struct {
	EffectiveSchemeId string
	SchemeId          nullable.Nullable[string]
	Scope             NamingAssignmentScope
}

type NamingAssignmentInput struct {
	SchemeId nullable.Nullable[string]
}

type NamingAssignmentScope string

type NamingEvent struct {
	SchemeId string          `json:"schemeId"`
	Type     NamingEventType `json:"type"`
	Version  int             `json:"version"`
}

type NamingEventType string

type NamingFieldOutcome struct {
	Detail *string
	Status NamingFieldOutcomeStatus
	Target string
}

type NamingFieldOutcomeStatus string

type NamingIssue struct {
	Code     string
	Detail   *string
	Field    *NamingIssueField
	Severity NamingIssueSeverity
}

type NamingIssueField string

type NamingIssueSeverity string

type NamingOptions struct {
	ColonCustom *string
	ColonMode   NamingOptionsColonMode
	IllegalMode NamingOptionsIllegalMode
	RangeStyle  *NamingOptionsRangeStyle
	Rename      bool
}

type NamingOptionsColonMode string

type NamingOptionsIllegalMode string

type NamingOptionsRangeStyle string

type NamingPresetSource struct {
	AppVersion *string
	CapturedAt *time.Time
	Commit     *string
	Database   *string
	EntityId   *int64
	OriginHost *string
	PresetName *string
	Source     NamingPresetSourceSource
}

type NamingPresetSourceSource string

type NamingPreview struct {
	Issues  []NamingIssue
	Samples []PreviewSample
}

type NamingPreviewRequest struct {
	Kind      *NamingPreviewRequestKind
	Options   NamingOptions
	Templates NamingTemplates
}

type NamingPreviewRequestKind string

type NamingPreviewSamplesSource string

type NamingScheme struct {
	Builtin      bool
	CreatedAt    *time.Time
	Id           string
	Kind         NamingSchemeKind
	Name         string
	Options      NamingOptions
	SourcePreset *NamingPresetSource
	Templates    NamingTemplates
	UpdatedAt    *time.Time
	Version      int
}

type NamingSchemeFromPreview struct {
	AcceptDefaults *bool
	Name           string
}

type NamingSchemeImport struct {
	Fields []NamingFieldOutcome
	Scheme NamingScheme
}

type NamingSchemeInput struct {
	Kind      *NamingSchemeInputKind
	Name      string
	Options   NamingOptions
	Templates NamingTemplates
}

type NamingSchemeInputKind string

type NamingSchemeKind string

type NamingSchemes struct {
	Schemes []NamingScheme
}

type NamingTemplates struct {
	ContainerFolder string
	File            string
	FileAnime       *string
	FileDaily       *string
	SeasonFolder    *string
	SpecialsFolder  *string
}

type RenamePlan struct {
	Entries  []RenamePlanEntry
	SchemeId string
}

type RenamePlanApplyRequest struct {
	MediaFileIds *[]int
}

type RenamePlanApplyResult struct {
	Renamed []RenamedFile
	Skipped []RenameSkip
}

type RenameFolder struct {
	SlotID   int64
	From, To string
}

type RenamePlanEntry struct {
	Folder       *RenameFolder
	CurrentPath  string
	EpisodeIds   *[]int
	Kind         RenamePlanEntryKind
	MediaFileId  int
	MovieId      int
	ProposedPath string
	Reason       *RenamePlanEntryReason
	RootId       string
	SchemeId     *string
	SeriesId     *int
	Status       RenamePlanEntryStatus
}

type RenamePlanEntryKind string

type RenamePlanEntryReason string

type RenamePlanEntryStatus string

type RenameSkip struct {
	MediaFileId int
	Reason      RenameSkipReason
}

type RenameSkipReason string

type RenamedFile struct {
	Extras      int
	From        string
	MediaFileId int
	RootId      string
	To          string
}

const (
	AdoptedReadOnly                 RenamePlanEntryReason      = "adopted_read_only"
	AssignmentUpdated               NamingEventType            = "assignment.updated"
	Blocked                         RenamePlanEntryStatus      = "blocked"
	Catalog                         NamingPreviewSamplesSource = "catalog"
	Collision                       RenamePlanEntryReason      = "collision"
	ContainerFolder                 NamingIssueField           = "containerFolder"
	EmptyPath                       RenamePlanEntryReason      = "empty_path"
	Error                           NamingIssueSeverity        = "error"
	File                            NamingIssueField           = "file"
	FileAnime                       NamingIssueField           = "fileAnime"
	FileDaily                       NamingIssueField           = "fileDaily"
	InvalidScheme                   RenamePlanEntryReason      = "invalid_scheme"
	Missing                         RenamePlanEntryReason      = "missing"
	Movie                           NamingSchemeKind           = "movie"
	NamingFieldDefaulted            NamingFieldOutcomeStatus   = "defaulted"
	NamingFieldManual               NamingFieldOutcomeStatus   = "manual"
	NamingFieldMapped               NamingFieldOutcomeStatus   = "mapped"
	NamingOptionsColonModeSmart     NamingOptionsColonMode     = "smart"
	NamingOptionsIllegalModeDelete  NamingOptionsIllegalMode   = "delete"
	NamingOptionsIllegalModeReplace NamingOptionsIllegalMode   = "replace"
	NamingSchemeKindTV              NamingSchemeKind           = "tv"
	Options                         NamingIssueField           = "options"

	RadarrSettingsPreview     NamingPresetSourceSource   = "radarr_settings_preview"
	Rename                    RenamePlanEntryStatus      = "rename"
	RenamePlanEntryMovie      RenamePlanEntryKind        = "movie"
	RenamePlanEntryTV         RenamePlanEntryKind        = "tv"
	RenameSkipChanged         RenameSkipReason           = "changed"
	RenameSkipFailed          RenameSkipReason           = "failed"
	RenameSkipNotPlanned      RenameSkipReason           = "not_planned"
	RenameSkipOccupied        RenameSkipReason           = "occupied"
	RenameSkipRootUnavailable RenameSkipReason           = "root_unavailable"
	RootFolder                NamingAssignmentScope      = "root_folder"
	Sample                    NamingPreviewSamplesSource = "sample"
	SchemeCreated             NamingEventType            = "scheme.created"
	SchemeDeleted             NamingEventType            = "scheme.deleted"
	SchemeUpdated             NamingEventType            = "scheme.updated"
	SeasonFolder              NamingIssueField           = "seasonFolder"
	SpecialsFolder            NamingIssueField           = "specialsFolder"
	Unchanged                 RenamePlanEntryStatus      = "unchanged"
)
