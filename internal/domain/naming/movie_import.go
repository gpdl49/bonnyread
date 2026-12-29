package naming

import (
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"
)

// BuiltInMovieTemplate is the folder and file template of the built-in scheme.
const BuiltInMovieTemplate = "{Movie Title} ({Release Year})"

// RenderBuiltInMovie renders Bonnyread's built-in movie naming scheme, the
// last fallback in DOM-044. Its folder and file stem use the catalog title and
// release year with the spelling used by imports before naming integration.
func RenderBuiltInMovie(movie Movie, extension string) (string, []Warning) {
	if strings.ContainsAny(movie.Title, "/\\\x00") || !utf8.ValidString(movie.Title) {
		return "", []Warning{{Code: CodeEmptyPath, Component: -1}}
	}
	return Render(BuiltInMovieTemplate+"/"+BuiltInMovieTemplate, Context{
		Slot: SlotFile, Movie: movie, Extension: extension, preserveMovieSpelling: true,
	})
}

// RenderMoviePath renders the folder and either the file template or the
// original basename. The payload extension is lower-cased in either mode.
// originalName must be a basename from discovery, never a release title.
func RenderMoviePath(folderTemplate, fileTemplate string, options Options, rename bool, movie Movie, originalName string) (string, []Warning) {
	extension := strings.ToLower(filepath.Ext(originalName))
	movie.OriginalFilename = strings.TrimSuffix(originalName, filepath.Ext(originalName))
	folder, warnings := Render(folderTemplate, Context{Slot: SlotContainerFolder, Options: options, Movie: movie})
	var file string
	if rename {
		var fileWarnings []Warning
		file, fileWarnings = Render(fileTemplate, Context{Slot: SlotFile, Options: options, Movie: movie, Extension: extension})
		warnings = append(warnings, fileWarnings...)
	} else if originalName != "" && len(originalName) <= MaxComponentBytes && utf8.ValidString(originalName) &&
		stripControl(originalName) == originalName && !strings.ContainsAny(originalName, "/\\") && validExtension(extension) {
		file = movie.OriginalFilename + extension
	}
	if folder == "" || file == "" {
		if !slices.ContainsFunc(warnings, func(warning Warning) bool { return warning.Code == CodeEmptyPath }) {
			warnings = append(warnings, Warning{Code: CodeEmptyPath, Component: -1})
		}
		return "", warnings
	}
	return folder + "/" + file, warnings
}
