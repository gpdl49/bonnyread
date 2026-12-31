// Package model contains values stored in the first-live catalog.
package model

import (
	"time"

	"github.com/google/uuid"
)

type ReleaseProtocol string

const (
	ProtocolUsenet  ReleaseProtocol = "usenet"
	ProtocolTorrent ReleaseProtocol = "torrent"
)

type ReleaseMetadata struct {
	IndexerTags       []string          `json:"indexerTags"`
	IndexerDefinition string            `json:"indexerDefinition,omitempty"`
	OriginalLanguage  string            `json:"originalLanguage,omitempty"`
	Languages         []string          `json:"languages,omitempty"`
	PublishedAt       time.Time         `json:"publishedAt,omitzero"`
	Attributes        map[string]string `json:"attributes,omitempty"`
}

type Release struct {
	Metadata          *ReleaseMetadata `json:"metadata,omitempty"`
	TVPack            *TVPackOffer     `json:"tvPack,omitempty"` // Private to expiring season search rows.
	Protocol          ReleaseProtocol  `json:"protocol,omitempty"`
	ID                string           `json:"id"`
	Title             string           `json:"title"`
	NZBURL            string           `json:"nzbUrl"`
	Accepted          bool             `json:"accepted"`
	Reasons           []string         `json:"reasons"`
	Matched           bool             `json:"matched,omitempty"`
	SizeBytes         int64            `json:"sizeBytes,omitempty"`
	ProfileGeneration int64            `json:"profileGeneration,omitempty"`
	LibraryGeneration int64            `json:"libraryGeneration,omitempty"`
	// Evaluation is the profile evaluation of the release for its movie slot
	// (EVL-097 to EVL-100). Records written before profiles existed have none.
	Evaluation *ReleaseEvaluation `json:"evaluation,omitempty"`
	// Seed contains the torrent release's advertised policy. The grab captures
	// its minimums and any declared privacy on the Download (DLD-011/012).
	Seed *SeedPolicy `json:"seed,omitempty"`
}

// BlocklistTarget is one (item, slot) target of the Download that
// blocklisted a release; it is recorded for display only (DLD-090).
type BlocklistTarget struct {
	ItemID           int64  `json:"itemId"`
	SlotDefinitionID string `json:"slotDefinitionId,omitempty"`
}

// SeedPolicy holds the seed requirements an indexer advertised. Nil fields
// were not advertised.
type SeedPolicy struct {
	MinRatio   *float64 `json:"minRatio,omitempty"`
	MinSeconds *int64   `json:"minSeconds,omitempty"`
	Private    *bool    `json:"private,omitempty"`
}

// Seed obligation modes (DLD-099).
const (
	SeedRatioOrTime  = "ratio_or_time"
	SeedRatioAndTime = "ratio_and_time"
	SeedTimeOnly     = "time_only"
)

// SeedObligation is the seeding requirement captured at grab (DLD-011). A
// zero ratio or zero seconds means that component does not apply.
type SeedObligation struct {
	Mode       string  `json:"mode"`
	MinRatio   float64 `json:"minRatio"`
	MinSeconds int64   `json:"minSeconds"`
	// Source is "indexer" when any value came from the indexer, otherwise
	// "default".
	Source string `json:"source"`
}

// TorrentObservation is the latest torrent state bonnyread read from the
// client. It is display state; behaviour reads the typed Download fields.
type TorrentObservation struct {
	State          string  `json:"state"`
	Progress       float64 `json:"progress"`
	Ratio          float64 `json:"ratio"`
	SeedingSeconds int64   `json:"seedingSeconds"`
	Seeds          int64   `json:"seeds"`
	Peers          int64   `json:"peers"`
	Downloaded     int64   `json:"downloaded"`
	Size           int64   `json:"size"`
	// Rates, ETA and the classified tracker status, where the client
	// reports them (DLD-021).
	DownRate   int64  `json:"downRate,omitempty"`
	UpRate     int64  `json:"upRate,omitempty"`
	ETASeconds int64  `json:"etaSeconds,omitempty"`
	Tracker    string `json:"tracker,omitempty"`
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
	QualityIndex int `json:"qualityIndex"`
	// RevisionReal and RevisionVersion are zero when the propers policy is
	// DoNotPrefer (EVL-070).
	RevisionReal     int    `json:"revisionReal"`
	RevisionVersion  int    `json:"revisionVersion"`
	Score            int    `json:"score"`
	Preferred        bool   `json:"preferredProtocol"`
	FullSeason       bool   `json:"fullSeason,omitempty"`
	CoverageCount    int    `json:"coverageCount,omitempty"`
	FirstEpisode     int    `json:"firstEpisode,omitempty"`
	IndexerFlagScore int    `json:"indexerFlagScore,omitempty"`
	IndexerPriority  int    `json:"indexerPriority"`
	Torrent          bool   `json:"torrent"`
	Seeders          int    `json:"seeders"`
	Peers            int    `json:"peers"`
	AgeBucket        int    `json:"ageBucket"`
	SizeBucket       int64  `json:"sizeBucket"`
	ReleaseID        string `json:"releaseId"`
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

// NamingTemplates holds a naming scheme's templates (IMP-064). For a TV
// scheme File is the standard episode template and the other fields are the
// sub-folder and daily/anime templates (IMP-097); they are empty for movies.
type NamingTemplates struct {
	ContainerFolder string `json:"containerFolder"`
	File            string `json:"file"`
	SeasonFolder    string `json:"seasonFolder,omitempty"`
	SpecialsFolder  string `json:"specialsFolder,omitempty"`
	FileDaily       string `json:"fileDaily,omitempty"`
	FileAnime       string `json:"fileAnime,omitempty"`
}

// NamingOptions holds a naming scheme's options (IMP-062, IMP-067).
type NamingOptions struct {
	Rename      bool   `json:"rename"`
	ColonMode   string `json:"colonMode"`
	ColonCustom string `json:"colonCustom,omitempty"`
	IllegalMode string `json:"illegalMode"`
	// RangeStyle is the TV multi-episode style (IMP-063); empty is the default.
	RangeStyle string `json:"rangeStyle,omitempty"`
}

// NamingPresetSource records where an imported scheme came from. It never
// carries credentials.
type NamingPresetSource struct {
	Source     string `json:"source"`
	PreviewID  string `json:"previewId,omitempty"`
	OriginHost string `json:"originHost,omitempty"`
	AppVersion string `json:"appVersion,omitempty"`
	CapturedAt string `json:"capturedAt,omitempty"`
	// Set when the scheme was copied from a profile database preset.
	Database   string `json:"database,omitempty"`
	PresetName string `json:"presetName,omitempty"`
	EntityID   int64  `json:"entityId,omitempty"`
	Commit     string `json:"commit,omitempty"`
}

// TVPackOffer pins the placement and episode identities evaluated by the search.
type TVPackOffer struct {
	TitleSlotID      int64
	SeasonID         int64
	SeasonNumber     int
	TVDBID           int64
	RootID           string
	RootPath         string
	Path             string
	SlotDefinitionID string
	QualityProfileID int64
	FullSeason       bool
	Targets          []TVPackTarget
	// Some originally selected gains became unavailable at reservation.
	// Revalidation still checks the footprint and every retained gain.
	DroppedAtGrab bool `json:",omitempty"`
	// IdentityFolded means the catalogue rewired a reservation after its grab.
	IdentityFolded bool   `json:",omitempty"`
	IdentityTitle  string `json:",omitempty"`

	Metadata *ReleaseMetadata `json:"metadata,omitempty"`

	// Advertised facts used by the evaluator. Keep the rest of the provider payload out of the offer.
	PublishedAt time.Time
	Seeders     string
	Peers       string
}

type TVPackTarget struct {
	ItemSlotID int64
	Episode    int
	Gain       bool
	Replaces   []int64 `json:",omitempty"`
}

// BlackholeClient is the saved torrent blackhole configuration (DLD-030).
// Node and Namespace identify the node that saved it and owns both folders;
// the pins are the folders' device and inode numbers on that node.
type BlackholeClient struct {
	WatchDir      string    `json:"watchDir"`
	CompletedDir  string    `json:"completedDir"`
	SettleSeconds int64     `json:"settleSeconds"`
	Node          uuid.UUID `json:"node"`
	Namespace     uuid.UUID `json:"namespace"`
	WatchPin      FileID    `json:"watchPin"`
	CompletedPin  FileID    `json:"completedPin"`
	// MaxAgeSeconds is the max_age policy threshold (DLD-054, DLD-059):
	// wall time since the grab. Nil means the default of 7 days; zero turns
	// the policy off.
	MaxAgeSeconds *int64 `json:"maxAgeSeconds,omitempty"`
	// MaxAgeAction is notify (the default when empty) or fail.
	MaxAgeAction string `json:"maxAgeAction,omitempty"`
	// SaveMagnetFiles writes a magnet as <UUID>.magnet instead of
	// rejecting it.
	SaveMagnetFiles bool `json:"saveMagnetFiles,omitempty"`
}

// FileID is a device and inode pair.
type FileID struct {
	Device uint64 `json:"device"`
	Inode  uint64 `json:"inode"`
}
