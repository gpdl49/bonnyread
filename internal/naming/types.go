package naming

// MaxComponentBytes is the longest path component Render produces.
const MaxComponentBytes = 255

// Slot is a template slot of the movie naming scheme (IMP-064).
type Slot string

const (
	SlotContainerFolder Slot = "container_folder"
	SlotFile            Slot = "file"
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
}

// Movie holds the values movie tokens read. Zero values mean "unknown".
type Movie struct {
	Title         string
	OriginalTitle string
	Collection    string
	Certification string
	Year          int
	IMDbID        string
	TMDbID        int

	// File properties. Tokens reading these are file-scoped.
	EditionTags          string
	QualityTitle         string // "Bluray-1080p"
	QualityRevision      string // "Proper", "Repack" or ""
	ReleaseGroup         string
	CustomFormats        []string
	OriginalReleaseTitle string
	OriginalFilename     string
}

// Context is everything Render reads besides the template.
type Context struct {
	Slot    Slot
	Options Options
	Movie   Movie
	// Extension is appended to the last component of a file template and
	// counts towards its 255 bytes. It is a dot followed by 1 to 16 ASCII
	// letters or digits, or empty. It is ignored for container templates.
	Extension string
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
	CodeControlCharacter Code = "control_character"
)

// Warning is one thing Render changed or could not do.
type Warning struct {
	Code Code
	// Component is the zero-based index of the template component the warning
	// is about, counted by the "/" separators in the template. It is -1 for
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
	ArgTruncate ArgSpec = "truncate" // ":30"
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
	// Identity tokens tell one movie from another. Validate wants at least
	// one in every template.
	Identity bool

	value func(Movie) string
}
