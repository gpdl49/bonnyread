// Package model contains values stored in the first-live catalog.
package model

type ReleaseProtocol string

const (
	ProtocolUsenet  ReleaseProtocol = "usenet"
	ProtocolTorrent ReleaseProtocol = "torrent"
)

type Release struct {
	Protocol          ReleaseProtocol `json:"protocol,omitempty"`
	ID                string          `json:"id"`
	Title             string          `json:"title"`
	NZBURL            string          `json:"nzbUrl"`
	Accepted          bool            `json:"accepted"`
	Reasons           []string        `json:"reasons"`
	Matched           bool            `json:"matched,omitempty"`
	SizeBytes         int64           `json:"sizeBytes,omitempty"`
	ProfileGeneration int64           `json:"profileGeneration,omitempty"`
	LibraryGeneration int64           `json:"libraryGeneration,omitempty"`
	// Evaluation is the profile evaluation of the release for its movie slot
	// (EVL-097 to EVL-100). Records written before profiles existed have none.
	Evaluation *ReleaseEvaluation `json:"evaluation,omitempty"`
}

// ReleaseEvaluation persists one explainable decision with its rank key, so
// releases stored in different batches can be ranked together.
type ReleaseEvaluation struct {
	Verdict        string              `json:"verdict"`
	Quality        string              `json:"quality"`
	Revision       EvaluationRevision  `json:"revision"`
	Score          int                 `json:"score"`
	Formats        []EvaluationFormat  `json:"formats"`
	Findings       []EvaluationFinding `json:"findings"`
	ProfileID      int64               `json:"profileId"`
	ProfileName    string              `json:"profileName"`
	ProfileVersion int64               `json:"profileVersion"`
	RankKey        RankKey             `json:"rankKey"`
}

type EvaluationRevision struct {
	Version int `json:"version"`
	Real    int `json:"real"`
}

type EvaluationFormat struct {
	Name  string `json:"name"`
	Score int    `json:"score"`
}

// EvaluationFinding is one typed check outcome with a stable reason code.
type EvaluationFinding struct {
	Stage   string         `json:"stage"`
	Code    string         `json:"code"`
	Outcome string         `json:"outcome"`
	Params  map[string]any `json:"params,omitempty"`
}

// RankKey mirrors evaluation/rank.Key (EVL-082).
type RankKey struct {
	QualityIndex    int    `json:"qualityIndex"`
	RevisionReal    int    `json:"revisionReal"`
	RevisionVersion int    `json:"revisionVersion"`
	Score           int    `json:"score"`
	Preferred       bool   `json:"preferredProtocol"`
	IndexerPriority int    `json:"indexerPriority"`
	Torrent         bool   `json:"torrent"`
	Seeders         int    `json:"seeders"`
	Peers           int    `json:"peers"`
	AgeBucket       int    `json:"ageBucket"`
	SizeBucket      int64  `json:"sizeBucket"`
	ReleaseID       string `json:"releaseId"`
}

// QualityProfileItem is one profile item: a quality, or a group of equal
// qualities. Profiles store items worst first.
type QualityProfileItem struct {
	Name      string   `json:"name"`
	Qualities []string `json:"qualities"`
	Allowed   bool     `json:"allowed"`
}

// ConditionPayload is the typed parameter set of one custom-format
// condition (07-profiles §4 CfCondition.payload).
type ConditionPayload struct {
	Patterns []string `json:"patterns,omitempty"`
	Values   []string `json:"values,omitempty"`
	Except   bool     `json:"except,omitempty"`
	Min      *float64 `json:"min,omitempty"`
	Max      *float64 `json:"max,omitempty"`
}

// NamingTemplates holds a movie naming scheme's templates (IMP-064).
type NamingTemplates struct {
	ContainerFolder string `json:"containerFolder"`
	File            string `json:"file"`
}

// NamingOptions holds a naming scheme's options (IMP-062, IMP-067).
type NamingOptions struct {
	Rename      bool   `json:"rename"`
	ColonMode   string `json:"colonMode"`
	ColonCustom string `json:"colonCustom,omitempty"`
	IllegalMode string `json:"illegalMode"`
}

// NamingPresetSource records where an imported scheme came from. It never
// carries credentials.
type NamingPresetSource struct {
	Source     string `json:"source"`
	PreviewID  string `json:"previewId,omitempty"`
	OriginHost string `json:"originHost,omitempty"`
	AppVersion string `json:"appVersion,omitempty"`
	CapturedAt string `json:"capturedAt,omitempty"`
}
