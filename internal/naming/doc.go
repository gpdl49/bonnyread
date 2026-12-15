// Package naming is Bonnyread's single naming engine (IMP-059 to IMP-066,
// design/import.md §3.4). RenderBuiltInMovie supplies the built-in scheme for
// movie import. RenderTVFile and RenderTVPath select a TV template from
// series type and canonical episode order. SPEC.md records the package's
// relationship to the naming specs and the upstream suites.
//
// Render, Validate and ValidateOptions are pure: they read only their
// arguments, touch no filesystem, clock or global state, and return the same
// result for the same input.
//
// # Contract
//
// Render returns a root-relative path. Components are joined by "/". For
// regular templates every component of a non-empty result:
//
//   - is non-empty and is not "." or "..";
//   - contains no "/", "\", NUL, control or format character (the joiners
//     U+200C and U+200D excepted, inside a name), or any of < > : " | ? *;
//   - does not start or end with a space or a dot;
//   - is not a reserved Windows device name;
//   - is at most 255 bytes of valid UTF-8, including the extension.
//
// The path never starts with "/". A value can never add a component: only a
// literal "/" or "\" in the template separates components (Radarr accepts
// both; Validate warns about "\"). An empty result means the
// template produced nothing usable: every component was empty, a component
// holding a required token was empty, the last component of a file template
// was empty, a required value had to be cut to nothing, or the extension was
// invalid. It always comes with an empty_path warning and must not be used as
// a destination.
//
// # Grammar
//
//	template = { literal | escape | token | wrapper } ;
//	escape   = "{{" | "}}" ;
//	token    = "{" prefix name [ ":" args ] suffix "}" ;
//	wrapper  = "{" prefix label "-" token ;       ("{tmdb-{TmdbId}}")
//	prefix   = { " " | "." | "-" | "_" | "[" | "(" | "{" } ;
//	suffix   = { " " | "." | "-" | "_" | "]" | ")" | "}" } ;
//	name     = word { sep word } ;
//	label    = word ;
//	sep      = " " | "." | "-" | "_" ;
//	word     = alnum { alnum } ;            (ASCII letters and digits)
//	args     = argchar { argchar } ;        ([ ,a-zA-Z0-9+|-], no trailing space or dash)
//
// This is IMP-060 plus what Radarr's own grammar and the published presets
// need: braces as affix characters ("{{Edition Tags}}" is the edition in
// braces) and the wrapper ("{imdb-{ImdbId}}", "{edition-{Edition Tags}}"). The
// token inside a wrapper must have a "}" in its suffix to close it. A wrapper
// is an affix: it renders as "{label-VALUE}" and as nothing when the value is
// empty.
//
// At "{" the parser tries a token, then a wrapper, then the "{{" escape. A
// token ends at the last "}" of its suffix run. A brace that fits none of
// these is a stray brace: Validate reports it as an error, Render emits it
// literally with a warning.
//
// # Rendering
//
// For each token, in template order:
//
//  1. Lookup. The name is case-folded and its separators removed ("Movie
//     Title", "movie.title" and "MOVIE_TITLE" are one token). An unknown
//     token renders as its template text, sanitised like any literal, with a
//     warning.
//  2. Scope. A file-scoped token in a container template renders empty with a
//     warning, so a folder never depends on a file property (I15).
//  3. Value. The token's value for its argument, with invalid UTF-8, control
//     and format characters and line separators deleted, Unicode spaces
//     turned into " ", the text normalised to NFC, and surrounding spaces
//     trimmed. An argument the token does not accept is
//     ignored with a warning.
//  4. Text arguments. ":00" zero-pads a number to that width (at most nine
//     zeros). ":N" and ":-N" (N from 1 to 999) apply to a value longer than N
//     characters. As in Radarr, three of the N are set aside for the mark:
//     ":N" keeps the first N-3 characters, trims trailing spaces and dots and
//     appends "…" (U+2026, where Radarr writes "..."); ":-N" is "…" and the
//     last N-3 characters. "Dusk Tide Returning" with ":9" is "Dusk T…", with
//     ":-12" it is "…Returning", and with ":3" or less just "…".
//  5. Case. An all-lower-case name lower-cases the value and an all-upper-case
//     name upper-cases it.
//  6. Separator. If the name contains a separator other than a space, the
//     first one replaces the spaces in the value ("{Movie.Title}" gives
//     "The.Matrix").
//  7. Sanitising. Colons are replaced by the colon mode and illegal
//     characters replaced or deleted by the illegal-character mode. This is
//     where "/" and "\" in a value stop being path separators.
//  8. Affixes. Prefix, suffix and wrapper are emitted only for a non-empty
//     value.
//
// Literal text gets steps 3 (without the trimming) and 7, except that "/" and
// "\" split components. Then, for each component:
//
//  1. empty "()" and "[]" pairs are removed, innermost first, and runs of one
//     separator character are collapsed to a single one;
//  2. the ends are trimmed: spaces and dots always, "-" and "_" only when
//     they come from template text. A value keeps its own "-" and "_", so
//     "{Movie TitleFirstCharacter}" can be "_". This reduces "." and ".." to
//     nothing;
//  3. a reserved device name (CON, PRN, AUX, NUL, CONIN$, CONOUT$, COM0-9,
//     LPT0-9, COM¹²³, LPT¹²³, compared without case on the text before the
//     first dot, trailing spaces aside) is escaped with "_": in place of the
//     dot that follows it, as Radarr does ("con.backup" is "con_backup"), or
//     appended ("CON" is "CON_");
//  4. the component, plus the extension on the last component of a file
//     template, is cut to 255 bytes: first by shortening the longest
//     truncatable token value in that component, then by cutting the
//     component on a character boundary. A component cut that way is trimmed
//     and checked for reserved names again, all of it as template text;
//  5. an empty component is dropped with a warning, and the extension goes on
//     the last component that is left. The whole path is empty instead when
//     the component held a required token or was the last one of a file
//     template, because the rest of the path would move up a level.
//
// # Tokens
//
// MovieTokens lists them, with Radarr's semantics. The four "Movie Title"
// forms are required: they warn when empty. They and TitleFirstCharacter take
// a translation argument (":DE", or ":JP|FR" for the first the movie has, from
// Movie.TitleTranslations) and fall back to the title. The Clean forms and
// TitleFirstCharacter remove diacritics ("élan" gives "E"). Custom Formats takes ":A,B" (keep) and ":-A,B" (drop);
// "{Custom Format:Name}" is that format's name when the file has it. The
// MediaInfo language tokens render "[EN+DE]", brackets included, and take
// ":EN+DE" (keep, in that order) and ":-EN-DE" (drop); AudioLanguages is empty
// when English is the only language. MediaInfo tokens are empty when
// Movie.MediaInfo is nil. TVTokens lists the series and episode tokens plus
// common file and ID tokens. Render reads them when Context.TV is set.
//
// # Validation
//
// Validate reports, as errors: an empty template, an unknown slot, stray
// braces, unknown tokens, file-scoped tokens in a container template, bad
// arguments, control and format characters, and components Render would
// drop. As Radarr does, it wants a movie title token (Title, TitleThe,
// CleanTitle, CleanTitleThe, OriginalTitle or CleanOriginalTitle) in a
// container template and, in a file template, a title token and the year, or
// the original release title or file name. Characters Render will replace in
// literal text, and "\" used as a separator, are warnings. ValidateTV checks
// the corresponding TV rules, including file identity and season folders.
//
// # Warnings
//
// Warnings are data, not prose. They are ordered: token and brace warnings in
// template order, then component warnings in component order (reserved name,
// token shortened, component truncated, empty component), then the extension
// warning, then empty_path.
package naming
