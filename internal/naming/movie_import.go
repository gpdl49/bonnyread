package naming

import (
	"strings"
	"unicode/utf8"
)

const movieImportComponent = "{Movie Title} ({Release Year})"

// RenderBuiltInMovie renders Bonnyread's built-in movie naming scheme, the
// last fallback in DOM-044. Its folder and file stem use the catalog title and
// release year with the spelling used by imports before naming integration.
func RenderBuiltInMovie(movie Movie, extension string) (string, []Warning) {
	if strings.ContainsAny(movie.Title, "/\\\x00") || !utf8.ValidString(movie.Title) {
		return "", []Warning{{Code: CodeEmptyPath, Component: -1}}
	}
	return Render(movieImportComponent+"/"+movieImportComponent, Context{
		Slot: SlotFile, Movie: movie, Extension: extension, preserveMovieSpelling: true,
	})
}
