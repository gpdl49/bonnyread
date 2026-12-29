package model

// DefinitionMeta is the definition metadata stored beside the body (03-acquisition §18).
type DefinitionMeta struct {
	ID           string   `json:"id,omitempty"`
	Name         string   `json:"name,omitempty"`
	Type         string   `json:"type,omitempty"`
	Language     string   `json:"language,omitempty"`
	Links        []string `json:"links,omitempty"`
	LegacyLinks  []string `json:"legacylinks,omitempty"`
	Replaces     []string `json:"replaces,omitempty"`
	RequestDelay float64  `json:"requestDelay,omitempty"`
	// Tombstone is set for an IRC definition that retires its id (ACQ-051).
	Tombstone *DefinitionTombstone `json:"tombstone,omitempty"`
}

// DefinitionTombstone records why an IRC definition id was retired and its successor.
type DefinitionTombstone struct {
	Reason  string `json:"reason,omitempty"`
	AliasOf string `json:"aliasOf,omitempty"`
}

// DefinitionResult is the validation outcome of one file. Errors and warnings are
// fixed codes, so reports never echo definition text.
type DefinitionResult struct {
	DefID    string         `json:"id"`
	Valid    bool           `json:"valid"`
	Errors   []string       `json:"errors,omitempty"`
	Warnings []string       `json:"warnings,omitempty"`
	Meta     DefinitionMeta `json:"meta"`
}

// DefinitionReport summarises one definition set (ACQ-046). Only files with errors or
// warnings are listed.
type DefinitionReport struct {
	Definitions int                `json:"definitions"`
	Valid       int                `json:"valid"`
	Issues      []DefinitionResult `json:"issues,omitempty"`
}

// Add records one validation result.
func (r *DefinitionReport) Add(result DefinitionResult) {
	r.Definitions++
	if result.Valid {
		r.Valid++
	}
	if !result.Valid || len(result.Warnings) > 0 {
		result.Meta = DefinitionMeta{}
		r.Issues = append(r.Issues, result)
	}
}
