// Package naming is Bonnyread's single naming engine (IMP-059 to IMP-066,
// design/import.md §3.4). This first increment covers the movie kind only and
// is not wired into acquisition, import or the HTTP API.
//
// Render and Validate are pure: they read only their arguments, touch no
// filesystem, clock or global state, and return the same result for the same
// input.
//
// # Contract
//
// Render returns a root-relative path. Components are joined by "/". Every
// component of a non-empty result:
//
//   - is non-empty and is not "." or "..";
//   - contains no "/", "\", NUL, control character, or any of < > : " | ? *;
//   - does not start or end with a space or a dot;
//   - is not a reserved Windows device name;
//   - is at most 255 bytes of valid UTF-8, including the extension.
//
// The path never starts with "/". A value can never add a component: only a
// literal "/" in the template separates components. An empty result means the
// template produced nothing usable: every component was empty, a component
// holding a required token was empty, the last component of a file template
// was empty, a required value had to be cut to nothing, or the extension was
// invalid. It always
// comes with an empty_path warning and must not be used as a destination.
//
// # Grammar
//
//	template = { literal | escape | token } ;
//	escape   = "{{" | "}}" ;
//	token    = "{" prefix name [ ":" args ] suffix "}" ;
//	prefix   = { " " | "." | "-" | "_" | "[" | "(" } ;
//	suffix   = { " " | "." | "-" | "_" | "]" | ")" } ;
//	name     = word { sep word } ;
//	sep      = " " | "." | "-" | "_" ;
//	word     = alnum { alnum } ;            (ASCII letters and digits)
//	args     = argchar { argchar } ;        ([ ,a-zA-Z0-9+-], no trailing space or dash)
//
// At "{" the parser first tries a token, then the "{{" escape. A brace that is
// neither is a stray brace: Validate reports it as an error, Render emits it
// literally with a warning.
//
// # Rendering
//
// For each token, in template order:
//
//  1. Lookup. The name is case-folded and its separators removed
//     ("Movie Title", "movie.title" and "MOVIE_TITLE" are one token). An
//     unknown token renders as its literal template text, sanitised like any
//     other literal, with a warning.
//  2. Scope. A file-scoped token in a container template renders empty with a
//     warning, so a folder never depends on a file property (I15).
//  3. Value and args. Invalid UTF-8 and control characters are deleted first.
//     ":00" zero-pads a number to that width (at most nine
//     zeros). ":N" (N from 1 to 999)
//     truncates text to N characters, the last being "…" (U+2026).
//     Any other argument is ignored with a warning.
//  4. Sanitising. Invalid UTF-8, control characters, bidirectional controls
//     and line separators are deleted, every Unicode space becomes " ", colons are
//     replaced by the colon mode, and illegal characters are replaced or
//     deleted by the illegal-character mode. This is where "/" and "\" in a
//     value stop being path separators.
//  5. Separator. If the name contains a separator, the first one replaces the
//     spaces in the value ("{Movie.Title}" gives "The.Matrix").
//  6. Case. An all-lower-case name lower-cases the value and an all-upper-case
//     name upper-cases it.
//  7. Affixes. Prefix and suffix are emitted only for a non-empty value.
//
// Deletion comes first, so a tab or a newline is deleted, not turned into a
// space. Literal text is sanitised the same way as a value, except that "/" splits
// components. Then, for each component:
//
//  1. empty "()" and "[]" pairs are removed, innermost first, then runs of one
//     separator character are collapsed to a single one;
//  2. leading and trailing separators are trimmed (which also strips trailing
//     dots and spaces, and reduces "." and ".." to nothing);
//  3. a reserved device name (CON, PRN, AUX, NUL, CONIN$, CONOUT$, COM0-9,
//     LPT0-9, COM¹²³, LPT¹²³, compared
//     without case on the text before the first dot) gets "_" appended to
//     that text;
//  4. the component, plus the extension on the last component of a file
//     template, is cut to 255 bytes: first by shortening the longest
//     truncatable token value in that component, then by cutting the
//     component on a character boundary;
//  5. an empty component is dropped with a warning; the extension then goes
//     on the last component that is left. If it held a required
//     token the whole path is empty, because dropping it would move the rest
//     of the path up a level.
//
// # Warnings
//
// Warnings are data, not prose. They are ordered: token and brace warnings in
// template order, then component warnings in component order (reserved name,
// token shortened, component truncated, empty component), then the extension
// warning, then empty_path.
package naming
