package cond

import "time"

// Known carries whether a fact is known separately from its value
// (EVL-030). The zero value is Unknown.
type Known[T any] struct {
	Value T
	Known bool
}

// Is returns a known fact.
func Is[T any](value T) Known[T] { return Known[T]{Value: value, Known: true} }

// IndexerFlags are the canonical flags of ACQ-061. Freeleech, halfleech,
// freeleech 25/75 and double upload are views over the factors (EVL-036).
type IndexerFlags struct {
	// Set holds the boolean flags: internal, scene, nuked, has_subtitles,
	// golden, approved, exclusive.
	Set            []string
	DownloadFactor float64 // 1.0 is normal, 0 is freeleech
	UploadFactor   float64 // 1.0 is normal
	// An announce may supply just one factor or an unrelated flag.
	DownloadFactorUnknown bool
	SceneUnknown          bool
}

// Facts are the profile-independent observations about one release and its
// matched Items that conditions read (EVL-028). A field that the source
// could not provide stays Unknown (EVL-030). Enumerated values use the
// canonical names of 04-evaluation §3.5 and are compared after lower-casing
// and removing '-', '_' and spaces.
type Facts struct {
	// Title is the raw release title and is always known.
	Title string
	// FileName is set for import-time scoring. release_title also matches it
	// (EVL-040).
	FileName Known[string]

	ReleaseGroup Known[string]
	Editions     Known[[]string]
	ParsedTitle  Known[string]
	Description  Known[string]
	Uploader     Known[string]
	Category     Known[string]
	RecordLabel  Known[string]
	TrackerTags  Known[[]string]

	Source          Known[string] // cam … bluray, PCD names (web_dl, television, …)
	Resolution      Known[string] // "1080p"; empty when none was found
	QualityModifier Known[string] // none, regional, screener, rawhd, brdisk, remux
	ReleaseType     Known[string] // single_episode, multi_episode, season_pack; empty for movies
	Codec           Known[string]
	HDR             Known[[]string]
	Audio           Known[[]string]
	Container       Known[string]
	AnnounceType    Known[string]
	Origin          Known[string]
	Scene           Known[bool]
	Media           Known[string]
	AudioFormat     Known[string]
	BitDepth        Known[string]
	Quality         Known[string] // canonical quality id (EVL-032)
	Protocol        Known[string]

	// Languages are ISO 639 codes with optional region, or "Unknown"
	// (EVL-035), after aggregation (EVL-029). A known nil list is a
	// known-null value: no language condition matches it, even negated
	// (EVL-040).
	Languages        Known[[]string]
	OriginalLanguage Known[string] // the Item's original language

	IndexerFlags      Known[IndexerFlags]
	IndexerID         Known[string]
	IndexerTags       Known[[]string]
	IndexerDefinition Known[string]

	Size      Known[int64] // bytes of the whole release
	Year      Known[int]
	Season    Known[int]
	Episode   Known[int]
	Month     Known[int]
	Day       Known[int]
	Seeders   Known[int]
	Leechers  Known[int]
	LogScore  Known[int]
	Age       Known[time.Duration]
	HasLog    Known[bool]
	HasCue    Known[bool]
	Hybrid    Known[bool]
	InLibrary Known[bool]
}

// Fact names one field of Facts. Traces and enrichment requests use it.
type Fact string

const (
	FactTitle            Fact = "title"
	FactFileName         Fact = "file_name"
	FactReleaseGroup     Fact = "release_group"
	FactEditions         Fact = "editions"
	FactParsedTitle      Fact = "parsed_title"
	FactDescription      Fact = "description"
	FactUploader         Fact = "uploader"
	FactCategory         Fact = "category"
	FactRecordLabel      Fact = "record_label"
	FactTrackerTags      Fact = "tracker_tags"
	FactSource           Fact = "source"
	FactResolution       Fact = "resolution"
	FactQualityModifier  Fact = "quality_modifier"
	FactReleaseType      Fact = "release_type"
	FactCodec            Fact = "codec"
	FactHDR              Fact = "hdr"
	FactAudio            Fact = "audio"
	FactContainer        Fact = "container"
	FactAnnounceType     Fact = "announce_type"
	FactOrigin           Fact = "origin"
	FactMedia            Fact = "media"
	FactAudioFormat      Fact = "audio_format"
	FactBitDepth         Fact = "bit_depth"
	FactQuality          Fact = "quality"
	FactProtocol         Fact = "protocol"
	FactLanguages        Fact = "languages"
	FactOriginalLanguage Fact = "original_language"
	FactIndexerFlags     Fact = "indexer_flags"
	FactIndexer          Fact = "indexer"
	FactSize             Fact = "size"
	FactYear             Fact = "year"
	FactSeason           Fact = "season"
	FactEpisode          Fact = "episode"
	FactMonth            Fact = "month"
	FactDay              Fact = "day"
	FactSeeders          Fact = "seeders"
	FactLeechers         Fact = "leechers"
	FactLogScore         Fact = "log_score"
	FactAge              Fact = "age"
	FactHasLog           Fact = "has_log"
	FactHasCue           Fact = "has_cue"
	FactHybrid           Fact = "hybrid"
	FactInLibrary        Fact = "library_match"
)

// enrichFields maps facts to acquisition's Enrich FieldSet (ACQ-146).
var enrichFields = map[Fact]string{
	FactSize:         "size",
	FactUploader:     "uploader",
	FactRecordLabel:  "record_label",
	FactLogScore:     "log_score",
	FactHasLog:       "log_score",
	FactHasCue:       "cue",
	FactTrackerTags:  "tags",
	FactIndexerFlags: "freeleech",
}

// EnrichField returns the acquisition Enrich field that can fill this fact,
// or "" when enrichment cannot (EVL-043, ACQ-146).
func (f Fact) EnrichField() string { return enrichFields[f] }
