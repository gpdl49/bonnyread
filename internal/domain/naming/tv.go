package naming

import (
	"cmp"
	"slices"
	"strings"
)

// SeriesType selects the file template for a series (IMP-097).
type SeriesType string

const (
	SeriesStandard SeriesType = "standard"
	SeriesDaily    SeriesType = "daily"
	SeriesAnime    SeriesType = "anime"
)

// Series holds series-level naming values.
type Series struct {
	Type     SeriesType
	Title    string
	Year     int
	IMDbID   string
	TMDbID   int
	TVDBID   int
	TVMazeID int
}

// Episode contains canonical numbers and the network-local air date.
// AirDate is YYYY-MM-DD from the metadata provider, or empty if unknown.
type Episode struct {
	Season   int
	Number   int
	Absolute *int
	Title    string
	AirDate  string
}

// EpisodeFile contains the file facts used for naming. QualityRevision and
// MediaInfo are display-ready values supplied by the caller.
type EpisodeFile struct {
	QualityTitle         string
	QualityProper        bool
	QualityReal          bool
	QualityRevision      string
	ReleaseGroup         string
	ReleaseHash          string
	CustomFormats        []string
	OriginalReleaseTitle string
	OriginalFilename     string
	MediaInfo            *MediaInfo
}

// TV is the naming context for a series or a file linked to its episodes.
type TV struct {
	Series   Series
	Episodes []Episode
	File     EpisodeFile
}

func (ctx Context) file() EpisodeFile {
	if ctx.TV != nil {
		return ctx.TV.File
	}
	m := ctx.Movie
	return EpisodeFile{
		QualityTitle: m.QualityTitle, QualityProper: m.QualityProper, QualityReal: m.QualityReal,
		ReleaseGroup: m.ReleaseGroup, CustomFormats: m.CustomFormats,
		OriginalReleaseTitle: m.OriginalReleaseTitle, OriginalFilename: m.OriginalFilename,
		MediaInfo: m.MediaInfo,
	}
}

func orderedTV(tv TV) TV {
	compare := func(a, b Episode) int {
		return cmp.Or(cmp.Compare(a.Season, b.Season), cmp.Compare(a.Number, b.Number))
	}
	if !slices.IsSortedFunc(tv.Episodes, compare) {
		tv.Episodes = slices.Clone(tv.Episodes)
		slices.SortStableFunc(tv.Episodes, compare)
	}
	return tv
}

func (tv TV) hasAbsoluteNumbers() bool {
	return tv.Series.Type == SeriesAnime && len(tv.Episodes) != 0 &&
		!slices.ContainsFunc(tv.Episodes, func(e Episode) bool { return e.Absolute == nil })
}

func isSubFolder(slot Slot) bool {
	return slot == SlotSubFolderSeason || slot == SlotSubFolderSpecials
}

func isContainer(slot Slot) bool { return slot == SlotContainerFolder || isSubFolder(slot) }

func allowsScope(slot Slot, scope Scope) bool {
	return scope == ScopeContainer || scope == ScopeSeason && slot != SlotContainerFolder ||
		scope == ScopeFile && !isContainer(slot)
}

// TVTemplates contains the series, sub-folder and episode file templates.
type TVTemplates struct {
	ContainerFolder string
	SeasonFolder    string
	SpecialsFolder  string
	FileStandard    string
	FileDaily       string
	FileAnime       string
}

// BuiltInTVTemplates is the built-in TV scheme (DOM-044 fallback). Its
// series folder is informational: a TitleSlot's path is the series folder.
// Empty sub-folder templates select "Season {season}" and "Specials".
var BuiltInTVTemplates = TVTemplates{
	ContainerFolder: "{Series Title}",
	FileStandard:    "{Series Title} - S{season:00}E{episode:00} - {Episode Title}",
	FileDaily:       "{Series Title} - {Air-Date} - {Episode Title}",
	FileAnime:       "{Series Title} - S{season:00}E{episode:00} - {Episode Title}",
}

// WithBuiltIn fills empty file and series folder templates from
// BuiltInTVTemplates, so a stored scheme may omit its daily and anime
// templates.
func (templates TVTemplates) WithBuiltIn() TVTemplates {
	fill := func(value *string, fallback string) {
		if *value == "" {
			*value = fallback
		}
	}
	fill(&templates.ContainerFolder, BuiltInTVTemplates.ContainerFolder)
	fill(&templates.FileStandard, BuiltInTVTemplates.FileStandard)
	fill(&templates.FileDaily, BuiltInTVTemplates.FileDaily)
	fill(&templates.FileAnime, BuiltInTVTemplates.FileAnime)
	return templates
}

func (templates TVTemplates) fileTemplate(tv TV) (string, Slot) {
	switch {
	case tv.Series.Type == SeriesDaily && tv.Episodes[0].Season != 0:
		return templates.FileDaily, SlotFileDaily
	case tv.Series.Type == SeriesAnime && (tv.hasAbsoluteNumbers() || !requiresAbsolute(templates.FileAnime)):
		return templates.FileAnime, SlotFileAnime
	default:
		return templates.FileStandard, SlotFileStandard
	}
}

func (templates TVTemplates) subFolderTemplate(season int) (string, Slot) {
	if season == 0 {
		if templates.SpecialsFolder == "" {
			return "Specials", SlotSubFolderSpecials
		}
		return templates.SpecialsFolder, SlotSubFolderSpecials
	}
	if templates.SeasonFolder == "" {
		return "Season {season}", SlotSubFolderSeason
	}
	return templates.SeasonFolder, SlotSubFolderSeason
}

// RenderTVFile chooses and renders the episode file template, including extension.
func RenderTVFile(templates TVTemplates, tv TV, options Options, extension string) (string, []Warning) {
	if len(tv.Episodes) == 0 {
		return "", []Warning{{Code: CodeEmptyPath, Component: -1}}
	}
	tv = orderedTV(tv)
	template, slot := templates.fileTemplate(tv)
	return Render(template, Context{Slot: slot, TV: &tv, Options: options, Extension: extension})
}

// RenderTVSubFolder chooses and renders the sub-folder for a canonical season.
// A caller with season folders disabled can omit this component.
func RenderTVSubFolder(templates TVTemplates, series Series, season int, options Options) (string, []Warning) {
	template, slot := templates.subFolderTemplate(season)
	tv := TV{Series: series, Episodes: []Episode{{Season: season}}}
	return Render(template, Context{Slot: slot, TV: &tv, Options: options})
}

// RenderTVPath renders a complete TV destination. Set seasonFolder according
// to the TitleSlot (whose default is true).
func RenderTVPath(templates TVTemplates, tv TV, seasonFolder bool, options Options, extension string) (string, []Warning) {
	if len(tv.Episodes) == 0 {
		return "", []Warning{{Code: CodeEmptyPath, Component: -1}}
	}
	tv = orderedTV(tv)
	folder, warnings := Render(templates.ContainerFolder, Context{Slot: SlotContainerFolder, TV: &tv, Options: options})
	path := []string{folder}
	if seasonFolder {
		season, issues := RenderTVSubFolder(templates, tv.Series, tv.Episodes[0].Season, options)
		path = append(path, season)
		warnings = append(warnings, issues...)
	}
	template, slot := templates.fileTemplate(tv)
	file, issues := Render(template, Context{Slot: slot, TV: &tv, Options: options, Extension: extension})
	path = append(path, file)
	warnings = append(warnings, issues...)
	if slices.Contains(path, "") {
		return "", warnings
	}
	return strings.Join(path, "/"), warnings
}
