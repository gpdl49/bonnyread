package evaluate

// Stage is the pipeline stage of a finding (04-evaluation §2).
type Stage string

const (
	StageIntake    Stage = "intake"
	StageParse     Stage = "parse"
	StageMatch     Stage = "match"
	StageItem      Stage = "item"
	StageProfile   Stage = "profile"
	StageIncumbent Stage = "incumbent"
	StageTiming    Stage = "timing"
	StageSelection Stage = "selection"
)

// Outcome is a finding's outcome (04-evaluation §1).
type Outcome string

const (
	Pass         Outcome = "pass"
	Fail         Outcome = "fail"
	UnknownState Outcome = "unknown"
	Defer        Outcome = "defer"
)

// Code is a stable reason code (EVL-111). New codes are additive only.
type Code string

// Codes of EVL-111 that the evaluation pipeline reports.
const (
	Obfuscated Code = "Obfuscated"
	Sample     Code = "Sample"

	Unparseable Code = "Unparseable"

	NotWantedKind  Code = "NotWantedKind"
	UnknownTitle   Code = "UnknownTitle"
	SearchMismatch Code = "SearchMismatch"

	Blocklisted     Code = "Blocklisted"
	NotMonitored    Code = "NotMonitored"
	AlreadyImported Code = "AlreadyImported"
	SameItems       Code = "SameItems"

	QualityFamilyMismatch Code = "QualityFamilyMismatch"
	QualityNotAllowed     Code = "QualityNotAllowed"
	RawDisk               Code = "RawDisk"
	LanguageNotWanted     Code = "LanguageNotWanted"
	CFBelowMinimum        Code = "CFBelowMinimum"
	SizeUnknown           Code = "SizeUnknown"

	CutoffMet            Code = "CutoffMet"
	BetterQuality        Code = "BetterQuality"
	BetterRevision       Code = "BetterRevision"
	UpgradesNotAllowed   Code = "UpgradesNotAllowed"
	QualityCutoff        Code = "QualityCutoff"
	CustomFormatScore    Code = "CustomFormatScore"
	CustomFormatCutoff   Code = "CustomFormatCutoff"
	MinCustomFormatScore Code = "MinCustomFormatScore"
	RepackGroupMismatch  Code = "RepackGroupMismatch"
	RepackGroupUnknown   Code = "RepackGroupUnknown"
	ProperForOldFile     Code = "ProperForOldFile"
	PropersDisabled      Code = "PropersDisabled"

	Delay        Code = "Delay"
	Availability Code = "Availability"

	SupersededBy Code = "SupersededBy"
	HeldBy       Code = "HeldBy"
	DominatedBy  Code = "DominatedBy"

	IncumbentChanged Code = "IncumbentChanged"
)

// Bonnyread additions, additive under EVL-111: the pass outcome of stage 5b
// names the gain of an accepted candidate (04-evaluation §1, "Gain").
const (
	// Fill: the slot has no holder; the candidate fills it.
	Fill Code = "Fill"
	// Upgrade: the candidate beats every holder (EVL-063).
	Upgrade Code = "Upgrade"
)

// Finding is one typed check outcome (04-evaluation §1). Params carry
// values, never rendered text (EVL-099).
type Finding struct {
	Stage   Stage          `json:"stage"`
	Code    Code           `json:"code"`
	Outcome Outcome        `json:"outcome"`
	Params  map[string]any `json:"params,omitempty"`
}
