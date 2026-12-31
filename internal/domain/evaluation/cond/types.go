package cond

import (
	"slices"
	"strings"
)

// Type is a condition type of EVL-038.
type Type string

// Text pattern types.
const (
	ReleaseTitle Type = "release_title"
	ReleaseGroup Type = "release_group"
	Edition      Type = "edition"
	Description  Type = "description"
	Uploader     Type = "uploader"
	Category     Type = "category"
	TrackerTags  Type = "tracker_tags"
	RecordLabel  Type = "record_label"
	ParsedTitle  Type = "parsed_title"
)

// Enumerated set types.
const (
	Source          Type = "source"
	Resolution      Type = "resolution"
	QualityModifier Type = "quality_modifier"
	ReleaseType     Type = "release_type"
	Language        Type = "language"
	IndexerFlag     Type = "indexer_flag"
	Codec           Type = "codec"
	HDR             Type = "hdr"
	Audio           Type = "audio"
	Container       Type = "container"
	AnnounceType    Type = "announce_type"
	Origin          Type = "origin"
	Media           Type = "media"
	AudioFormat     Type = "audio_format"
	BitDepth        Type = "bit_depth"
	Quality         Type = "quality"
)

// Numeric range types.
const (
	Size             Type = "size"
	Year             Type = "year"
	Season           Type = "season"
	Episode          Type = "episode"
	Month            Type = "month"
	Day              Type = "day"
	FreeleechPercent Type = "freeleech_percent"
	Seeders          Type = "seeders"
	Leechers         Type = "leechers"
	LogScore         Type = "log_score"
	Age              Type = "age"
)

// Boolean types.
const (
	HasLog       Type = "has_log"
	HasCue       Type = "has_cue"
	Scene        Type = "scene"
	Hybrid       Type = "hybrid"
	LibraryMatch Type = "library_match"
)

// Source scope types.
const (
	Indexer  Type = "indexer"
	Protocol Type = "protocol"
)

// External types are asynchronous rule checks (EVL-038). The autograb
// package owns them; this engine rejects them at compile time.
const (
	ExternalExec    Type = "external_exec"
	ExternalWebhook Type = "external_webhook"
)

type class uint8

const (
	classText class = iota + 1
	classEnum
	classLanguage
	classIndexerFlag
	classRange
	classBool
	classIndexer
)

// spec describes how one type reads Facts.
type spec struct {
	class class
	fact  Fact
	// strings returns the text or enum values the condition reads.
	strings func(*Facts) ([]string, bool)
	// number returns the numeric value of a range type.
	number func(*Facts) (float64, bool)
	// boolean returns the value of a boolean type.
	boolean func(*Facts) (bool, bool)
	// exclusiveMin makes the lower bound exclusive (size: min < x <= max).
	exclusiveMin bool
}

func one(value Known[string]) ([]string, bool) {
	return []string{value.Value}, value.Known
}

func list(value Known[[]string]) ([]string, bool) { return value.Value, value.Known }

func integer(value Known[int]) (float64, bool) { return float64(value.Value), value.Known }

var specs = map[Type]spec{
	ReleaseTitle: {class: classText, fact: FactTitle, strings: func(f *Facts) ([]string, bool) {
		values := []string{f.Title}
		if f.FileName.Known && f.FileName.Value != "" {
			values = append(values, f.FileName.Value)
		}
		return values, true
	}},
	ReleaseGroup: {class: classText, fact: FactReleaseGroup, strings: func(f *Facts) ([]string, bool) { return one(f.ReleaseGroup) }},
	Edition:      {class: classText, fact: FactEditions, strings: func(f *Facts) ([]string, bool) { return list(f.Editions) }},
	Description:  {class: classText, fact: FactDescription, strings: func(f *Facts) ([]string, bool) { return one(f.Description) }},
	Uploader:     {class: classText, fact: FactUploader, strings: func(f *Facts) ([]string, bool) { return one(f.Uploader) }},
	Category:     {class: classText, fact: FactCategory, strings: func(f *Facts) ([]string, bool) { return one(f.Category) }},
	TrackerTags:  {class: classText, fact: FactTrackerTags, strings: func(f *Facts) ([]string, bool) { return list(f.TrackerTags) }},
	RecordLabel:  {class: classText, fact: FactRecordLabel, strings: func(f *Facts) ([]string, bool) { return one(f.RecordLabel) }},
	ParsedTitle:  {class: classText, fact: FactParsedTitle, strings: func(f *Facts) ([]string, bool) { return one(f.ParsedTitle) }},

	Source:          {class: classEnum, fact: FactSource, strings: func(f *Facts) ([]string, bool) { return one(f.Source) }},
	Resolution:      {class: classEnum, fact: FactResolution, strings: func(f *Facts) ([]string, bool) { return one(f.Resolution) }},
	QualityModifier: {class: classEnum, fact: FactQualityModifier, strings: func(f *Facts) ([]string, bool) { return one(f.QualityModifier) }},
	ReleaseType:     {class: classEnum, fact: FactReleaseType, strings: func(f *Facts) ([]string, bool) { return one(f.ReleaseType) }},
	Codec:           {class: classEnum, fact: FactCodec, strings: func(f *Facts) ([]string, bool) { return one(f.Codec) }},
	HDR:             {class: classEnum, fact: FactHDR, strings: func(f *Facts) ([]string, bool) { return list(f.HDR) }},
	Audio:           {class: classEnum, fact: FactAudio, strings: func(f *Facts) ([]string, bool) { return list(f.Audio) }},
	Container:       {class: classEnum, fact: FactContainer, strings: func(f *Facts) ([]string, bool) { return one(f.Container) }},
	AnnounceType:    {class: classEnum, fact: FactAnnounceType, strings: func(f *Facts) ([]string, bool) { return one(f.AnnounceType) }},
	Origin:          {class: classEnum, fact: FactOrigin, strings: func(f *Facts) ([]string, bool) { return one(f.Origin) }},
	Media:           {class: classEnum, fact: FactMedia, strings: func(f *Facts) ([]string, bool) { return one(f.Media) }},
	AudioFormat:     {class: classEnum, fact: FactAudioFormat, strings: func(f *Facts) ([]string, bool) { return one(f.AudioFormat) }},
	BitDepth:        {class: classEnum, fact: FactBitDepth, strings: func(f *Facts) ([]string, bool) { return one(f.BitDepth) }},
	Quality:         {class: classEnum, fact: FactQuality, strings: func(f *Facts) ([]string, bool) { return one(f.Quality) }},
	Protocol:        {class: classEnum, fact: FactProtocol, strings: func(f *Facts) ([]string, bool) { return one(f.Protocol) }},

	Language:    {class: classLanguage, fact: FactLanguages},
	IndexerFlag: {class: classIndexerFlag, fact: FactIndexerFlags},
	Indexer:     {class: classIndexer, fact: FactIndexer},

	Size: {class: classRange, fact: FactSize, exclusiveMin: true, number: func(f *Facts) (float64, bool) {
		return float64(f.Size.Value), f.Size.Known
	}},
	Year:     {class: classRange, fact: FactYear, number: func(f *Facts) (float64, bool) { return integer(f.Year) }},
	Season:   {class: classRange, fact: FactSeason, number: func(f *Facts) (float64, bool) { return integer(f.Season) }},
	Episode:  {class: classRange, fact: FactEpisode, number: func(f *Facts) (float64, bool) { return integer(f.Episode) }},
	Month:    {class: classRange, fact: FactMonth, number: func(f *Facts) (float64, bool) { return integer(f.Month) }},
	Day:      {class: classRange, fact: FactDay, number: func(f *Facts) (float64, bool) { return integer(f.Day) }},
	Seeders:  {class: classRange, fact: FactSeeders, number: func(f *Facts) (float64, bool) { return integer(f.Seeders) }},
	Leechers: {class: classRange, fact: FactLeechers, number: func(f *Facts) (float64, bool) { return integer(f.Leechers) }},
	LogScore: {class: classRange, fact: FactLogScore, number: func(f *Facts) (float64, bool) { return integer(f.LogScore) }},
	// Age is in minutes, like the Arr minimum-age setting.
	Age: {class: classRange, fact: FactAge, number: func(f *Facts) (float64, bool) {
		return f.Age.Value.Minutes(), f.Age.Known
	}},
	FreeleechPercent: {class: classRange, fact: FactIndexerFlags, number: func(f *Facts) (float64, bool) {
		return (1 - f.IndexerFlags.Value.DownloadFactor) * 100, f.IndexerFlags.Known && !f.IndexerFlags.Value.DownloadFactorUnknown
	}},

	HasLog:       {class: classBool, fact: FactHasLog, boolean: func(f *Facts) (bool, bool) { return f.HasLog.Value, f.HasLog.Known }},
	HasCue:       {class: classBool, fact: FactHasCue, boolean: func(f *Facts) (bool, bool) { return f.HasCue.Value, f.HasCue.Known }},
	Hybrid:       {class: classBool, fact: FactHybrid, boolean: func(f *Facts) (bool, bool) { return f.Hybrid.Value, f.Hybrid.Known }},
	LibraryMatch: {class: classBool, fact: FactInLibrary, boolean: func(f *Facts) (bool, bool) { return f.InLibrary.Value, f.InLibrary.Known }},
	Scene: {class: classBool, fact: FactIndexerFlags, boolean: func(f *Facts) (bool, bool) {
		if f.Scene.Known {
			return f.Scene.Value, true
		}
		return slices.Contains(f.IndexerFlags.Value.Set, "scene"), f.IndexerFlags.Known && !f.IndexerFlags.Value.SceneUnknown
	}},
}

// Types lists every type this engine evaluates, sorted.
func Types() []Type {
	types := make([]Type, 0, len(specs))
	for t := range specs {
		types = append(types, t)
	}
	slices.Sort(types)
	return types
}

// canonical folds an enumerated value for comparison: lower case without
// '-', '_' or spaces, so "WEB-DL", "web_dl" and "webdl" are equal.
func canonical(value string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(value) {
		if r != '-' && r != '_' && r != ' ' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// flagAliases maps Arr and PCD indexer flag names onto ACQ-061 names.
var flagAliases = map[string]string{
	"ptpgolden":     "golden",
	"ptpapproved":   "approved",
	"ginternal":     "internal",
	"gscene":        "scene",
	"gfreeleech":    "freeleech",
	"ghalfleech":    "halfleech",
	"gdoubleupload": "doubleupload",
	"gfreeleech25":  "freeleech25",
	"gfreeleech75":  "freeleech75",
}

func canonicalFlag(value string) string {
	value = canonical(value)
	if alias, ok := flagAliases[value]; ok {
		return alias
	}
	return value
}

// flagViews derive flags from the volume factors with the Torznab mapping
// the Arrs use (EVL-036).
var flagViews = map[string]func(IndexerFlags) bool{
	"freeleech":    func(f IndexerFlags) bool { return f.DownloadFactor == 0 },
	"halfleech":    func(f IndexerFlags) bool { return f.DownloadFactor == 0.5 },
	"freeleech25":  func(f IndexerFlags) bool { return f.DownloadFactor == 0.75 },
	"freeleech75":  func(f IndexerFlags) bool { return f.DownloadFactor == 0.25 },
	"doubleupload": func(f IndexerFlags) bool { return f.UploadFactor == 2 },
}

// RankScore is Radarr's score for the preferred indexer flags (EVL-081).
func (f IndexerFlags) RankScore() int {
	var internal, approved, golden bool
	for _, flag := range f.Set {
		switch canonicalFlag(flag) {
		case "internal":
			internal = true
		case "approved":
			approved = true
		case "golden":
			golden = true
		}
	}
	score := 0
	for _, preferred := range []bool{internal, approved, golden, flagViews["doubleupload"](f), flagViews["freeleech"](f)} {
		if preferred {
			score += 2
		}
	}
	if flagViews["halfleech"](f) {
		score++
	}
	return score
}
