package model

import "time"

type Limits struct {
	QueryLimit         int    `json:"queryLimit"`
	GrabLimit          int    `json:"grabLimit"`
	QueryWindow        string `json:"queryWindow"`
	GrabWindow         string `json:"grabWindow"`
	MinIntervalSeconds int    `json:"minIntervalSeconds"`
	// BacklogSharePercent caps the backlog class at this share of the query
	// budget left after the RSS and interactive reserves (ACQ-066). Zero
	// uses the default backlog share.
	BacklogSharePercent int `json:"backlogSharePercent,omitempty"`
}

type FacetState struct {
	State        string    `json:"state"`
	Class        string    `json:"class,omitempty"`
	Escalation   int       `json:"escalation,omitempty"`
	Until        time.Time `json:"until,omitzero"`
	LastSuccess  time.Time `json:"lastSuccess,omitzero"`
	FailingSince time.Time `json:"failingSince,omitzero"`
}

type Outcome struct {
	Outcome string    `json:"outcome"`
	Count   int       `json:"count"`
	Reason  string    `json:"reason,omitempty"`
	Class   string    `json:"errorClass,omitempty"`
	RetryAt time.Time `json:"retryAt,omitzero"`
}

type Category struct {
	ID       int        `xml:"id,attr" json:"id"`
	Name     string     `xml:"name,attr" json:"name"`
	Children []Category `xml:"subcat" json:"children,omitempty"`
}

type Caps struct {
	Modes      map[string][]string `json:"modes"`
	Categories []Category          `json:"categories"`
	MaxPage    int                 `json:"maxPage"`
}

type IndexerRelease struct {
	IndexerTags       []string          `json:"indexerTags"`
	IndexerDefinition string            `json:"indexerDefinition,omitempty"`
	MultiLanguages    []string          `json:"multiLanguages,omitempty"`
	Protocol          ReleaseProtocol   `json:"protocol,omitempty"`
	GUID              string            `json:"guid"`
	Key               string            `json:"key"`
	Title             string            `json:"title"`
	Size              int64             `json:"size,omitempty"`
	PublishedAt       time.Time         `json:"publishedAt,omitzero"`
	Categories        []int             `json:"categories,omitempty"`
	Attributes        map[string]string `json:"attributes,omitempty"`
	Priority          int               `json:"priority"`
	Download          string            `json:"download,omitempty"`
	// LinkGroups is a DDL release's download (ACQ-153), resolved at grab time
	// by the acquisition driver. Links carry secret URLs, so the field is never
	// serialised. No P1 driver sets it.
	LinkGroups []LinkGroup `json:"-"`
}

// TorrentPolicy holds optional indexer hints. Each nil field inherits the
// behaviour in effect without an indexer override.
type TorrentPolicy struct {
	MinSeeders       *int     `json:"minSeeders,omitempty"`
	SeedRatio        *float64 `json:"seedRatio,omitempty"`
	SeedSeconds      *int64   `json:"seedSeconds,omitempty"`
	PackSeedSeconds  *int64   `json:"packSeedSeconds,omitempty"`
	PreferMagnet     *bool    `json:"preferMagnet,omitempty"`
	RejectBlockedExt *bool    `json:"rejectBlockedExtensions,omitempty"`
}
