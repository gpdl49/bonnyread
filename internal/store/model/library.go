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
