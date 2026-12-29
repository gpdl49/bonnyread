// SPDX-License-Identifier: GPL-3.0-only
//
// Adapted from Radarr's Parser.ParseMoviePath. See NOTICE.arr.md.

package movie

import (
	"strings"
	"unicode/utf8"
)

// PathRelease is the result of ParsePath. Name is the text the release was
// read from: the file name, the directory and file names joined by a space,
// or the directory name with the file's extension.
type PathRelease struct {
	Release
	Name string
}

// ParsePath parses a file path as Radarr's ParseMoviePath does. Both '/' and
// '\' separate path components. The file name is parsed in folder mode
// first; while the result is rejected, the directory and file names joined
// by a space and then the directory name with the file's extension are
// parsed. The last attempt is returned, so a path that parses nowhere is
// Rejected. A path without a parent directory has no fallback: unlike .NET,
// it is never resolved against the working directory.
func ParsePath(path string) (PathRelease, error) {
	if len(path) > MaxTitleBytes || !utf8.ValidString(path) {
		return PathRelease{}, ErrInvalidTitle
	}
	directory, file := splitPath(path)
	if file == "" {
		return PathRelease{Release: Release{Rejected: true}}, nil
	}
	release, err := parse(file, mode{folder: true})
	result := PathRelease{Release: release, Name: file}
	if err != nil || directory == "" {
		return result, err
	}
	for n, name := range []string{directory + " " + file, directory + extensionOf(file)} {
		if !result.Rejected {
			break
		}
		release, err := parse(name, mode{})
		if err != nil {
			return PathRelease{}, err
		}
		if n == 0 {
			// Radarr takes the last "-group" followed by a word boundary
			// anywhere in the name, so the file stem after the directory
			// name does not hide the directory's group, and strips repost
			// tags only at the very end. The runtime's group rule is
			// anchored at the end of the name, so the group is read from
			// the directory name alone, followed by the stem; a dash group
			// inside the stem is not read.
			dir, err := parse(directory, mode{followed: true})
			if err != nil {
				return PathRelease{}, err
			}
			release.Attributes.Group = dir.Attributes.Group
		}
		result = PathRelease{Release: release, Name: name}
	}
	return result, nil
}

// splitPath returns the last directory name and the file name of path.
// A drive ("C:") or the root is not a directory name.
func splitPath(path string) (string, string) {
	parts := strings.FieldsFunc(path, func(r rune) bool { return r == '/' || r == '\\' })
	if len(parts) == 0 || strings.HasSuffix(path, "/") || strings.HasSuffix(path, `\`) {
		return "", ""
	}
	file := parts[len(parts)-1]
	if len(parts) < 2 {
		return "", file
	}
	directory := parts[len(parts)-2]
	if len(parts) == 2 && strings.HasSuffix(directory, ":") {
		directory = ""
	}
	return directory, file
}

// extensionOf returns the file name's extension with its dot, like .NET's
// Path.GetExtension: empty when the name has no dot or ends with one.
func extensionOf(file string) string {
	at := strings.LastIndexByte(file, '.')
	if at < 0 || at == len(file)-1 {
		return ""
	}
	return file[at:]
}
