package naming

// MaxComponentBytes is the longest path component Render produces.
const MaxComponentBytes = 255

// Slot is a template slot of a naming scheme (IMP-064).
type Slot string

const (
	SlotContainerFolder   Slot = "container_folder"
	SlotFile              Slot = "file"
	SlotFileStandard      Slot = "file.standard"
	SlotFileDaily         Slot = "file.daily"
	SlotFileAnime         Slot = "file.anime"
	SlotSubFolderSeason   Slot = "sub_folder.season"
	SlotSubFolderSpecials Slot = "sub_folder.specials"
)

// ColonMode says what replaces ":" (IMP-062).
type ColonMode string

const (
	ColonDelete         ColonMode = "delete"
	ColonDash           ColonMode = "dash"
	ColonSpaceDash      ColonMode = "space_dash"
	ColonSpaceDashSpace ColonMode = "space_dash_space"
	// ColonSmart turns ": " into " - " and any other ":" into "-".
	ColonSmart ColonMode = "smart"
	// ColonCustom uses Options.CustomColon, itself sanitised.
	ColonCustom ColonMode = "custom"
)

// IllegalMode says what happens to \ / < > ? * | and ".
type IllegalMode string

const (
	// IllegalReplace maps \ and / to "+", ? to "!", * to "-", and deletes
	// < > | and ".
	IllegalReplace IllegalMode = "replace"
	IllegalDelete  IllegalMode = "delete"
)

// Options are the scheme options that affect rendering. The zero value means
// ColonSmart and IllegalReplace. An unrecognised mode behaves as the default.
type Options struct {
	Colon       ColonMode
	CustomColon string
	Illegal     IllegalMode
	RangeStyle  RangeStyle
}

// Movie holds the values movie tokens read. Zero values mean "unknown".
type Movie struct {
	Title string
	// TitleTranslations maps upper-case language codes ("DE") to translated
	// titles, for "{Movie Title:DE}".
	TitleTranslations map[string]string
	OriginalTitle     string
	Collection        string
	Certification     string
	Year              int
	IMDbID            string
	TMDbID            int

	// File properties. Tokens reading these are file-scoped.
	EditionTags          string
	QualityTitle         string // "Bluray-1080p"
	QualityProper        bool   // renders "Proper"
	QualityReal          bool   // renders "REAL"
	ReleaseGroup         string
	CustomFormats        []string
	OriginalReleaseTitle string
	OriginalFilename     string
	// MediaInfo is nil when the file has not been probed.
	MediaInfo *MediaInfo
}

// MediaInfo holds what a probe found, already formatted for display. The
// engine does no codec or language mapping of its own.
type MediaInfo struct {
	VideoCodec            string // "x264"
	VideoBitDepth         int    // 10
	VideoDynamicRange     string // "HDR" or ""
	VideoDynamicRangeType string // "DV HDR10", "HDR10", "HLG", ...
	AudioCodec            string // "DTS"
	AudioChannels         string // "5.1"
	// Languages are two-letter codes; they are upper-cased and de-duplicated,
	// and blank and "und" entries are dropped.
	AudioLanguages    []string
	SubtitleLanguages []string
	ThreeD            bool
}

// Context is everything Render reads besides the template.
type Context struct {
	Slot    Slot
	Options Options
	Movie   Movie
	// TV selects the TV token set and supplies its naming values.
	TV *TV
	// Extension is appended to the last component of a file template and
	// counts towards its 255 bytes. It is a dot followed by 1 to 16 ASCII
	// letters or digits, or empty. It is ignored for container templates.
	Extension string
	// preserveMovieSpelling is reserved for the built-in import scheme.
	preserveMovieSpelling bool
}

// Code identifies a warning or a validation issue.
type Code string

const (
	// Reported by both Render and Validate.
	CodeUnknownToken         Code = "unknown_token"
	CodeStrayBrace           Code = "stray_brace"
	CodeFileTokenInContainer Code = "file_token_in_container"
	CodeInvalidArgs          Code = "invalid_args"

	// Reported by Render only.
	CodeMissingValue       Code = "missing_value"
	CodeReservedName       Code = "reserved_name_escaped"
	CodeTokenShortened     Code = "token_shortened"
	CodeComponentTruncated Code = "component_truncated"
	CodeEmptyComponent     Code = "empty_component"
	CodeInvalidExtension   Code = "invalid_extension"
	CodeEmptyPath          Code = "empty_path"

	// Reported by Validate only.
	CodeEmptyTemplate    Code = "empty_template"
	CodeUnknownSlot      Code = "unknown_slot"
	CodeBackslash        Code = "backslash"
	CodeIllegalLiteral   Code = "illegal_literal_character"
	CodeTraversal        Code = "traversal"
	CodeMissingIdentity  Code = "missing_identity"
	CodeMissingYear      Code = "missing_year"
	CodeControlCharacter Code = "control_character"

	// Reported by ValidateOptions only.
	CodeUnknownRangeStyle  Code = "unknown_range_style"
	CodeUnknownColonMode   Code = "unknown_colon_mode"
	CodeUnknownIllegalMode Code = "unknown_illegal_mode"
	CodeInvalidCustomColon Code = "invalid_custom_colon"
)

// Warning is one thing Render changed or could not do.
type Warning struct {
	Code Code
	// Component is the zero-based index of the template component the warning
	// is about, counted by the "/" and "\" separators in the template. It is -1 for
	// warnings about the whole path (invalid_extension, empty_path).
	Component int
	// Token is the token's template text, braces included, for token
	// warnings; "{" or "}" for a stray brace; otherwise empty.
	Token string
}

// Severity of a validation issue. A template with an error must not be saved.
type Severity string

const (
	SeverityError   Severity = "error"
	SeverityWarning Severity = "warning"
)

// Issue is one finding of Validate.
type Issue struct {
	Code     Code
	Severity Severity
	// Offset is the byte offset in the template of the token, brace,
	// character or component the issue is about; 0 for whole-template issues.
	Offset int
	// Token is as in Warning; for character issues it is the character.
	Token string
}

// Scope says which templates may use a token (IMP-065).
type Scope string

const (
	ScopeContainer Scope = "container"
	ScopeSeason    Scope = "season"
	ScopeFile      Scope = "file"
)

// ValueKind is the type of a token's value.
type ValueKind string

const (
	KindText   ValueKind = "text"
	KindNumber ValueKind = "number"
	KindList   ValueKind = "list"
)

// ArgSpec says which argument a token accepts.
type ArgSpec string

const (
	ArgNone     ArgSpec = "none"
	ArgPad      ArgSpec = "pad"      // ":00"
	ArgTruncate ArgSpec = "truncate" // ":30" keeps the start, ":-30" the end
	// ArgTitle is ArgTruncate or a translation: ":DE", or ":JP|FR" for the
	// first of those the movie has. Without one the title itself is used.
	ArgTitle ArgSpec = "title"
	// ArgLanguage is the translation part of ArgTitle alone.
	ArgLanguage ArgSpec = "language"
	// ArgFormats filters a custom format list: ":A,B" keeps those names and
	// ":-A,B" drops them.
	ArgFormats ArgSpec = "formats"
	// ArgFormat names one custom format and is mandatory: ":HDR".
	ArgFormat ArgSpec = "format"
	// ArgLanguages filters a language list: ":EN+DE" keeps those codes in
	// that order and ":-EN-DE" drops them.
	ArgLanguages ArgSpec = "languages"
)

// TokenDef describes one token (IMP-065).
type TokenDef struct {
	// Name is the canonical spelling, for example "Movie CleanTitle".
	Name    string
	Aliases []string
	Scope   Scope
	Kind    ValueKind
	Args    ArgSpec
	// Truncatable tokens are shortened first when a component is too long.
	Truncatable bool
	// Required tokens warn (missing_value) when their value is empty.
	Required bool
	// Identity tokens are the title tokens validation wants in a template.
	Identity bool

	// value reads the token's naming value with its validated arguments.
	value func(Context, tokenArgs) string
	// episodeTitle is set for the two TV title-list tokens.
	episodeTitle func([]Episode) ([]string, string)
}
