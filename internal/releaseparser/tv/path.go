// SPDX-License-Identifier: GPL-3.0-or-later
//
// Adapted from Sonarr's Parser.ParsePath. See NOTICE.arr.md.

package tv

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

var (
	// pathEpisodeSpace joins a season and episode separated by a space
	// (S02 01) in a file name, as Sonarr's path pre-substitution does.
	pathEpisodeSpace = ignoreCase(`(?<separator>^|[-_. ])S(?<season>(?<!\d+)\d{1,2}(?!\d+)) (?<episode>(?<!\d+)\d{1,2}(?!\d+))(?!\d+)`)
	// seasonDirectory reads the season number of a season folder name.
	seasonDirectory = ignoreCase(`^(?:S|Season|Saison|Series|Stagione|Sezon)[-_. ]*(?<season>(?<!\d+)\d{1,4}(?!\d+))(?:[_. ]+(?!\d+)|$)`)
	// bareEpisodeFile reads a file name that starts with episode numbers
	// only (01 Pilot, E05-06 Title, 1x02).
	bareEpisodeFile = ignoreCase(`^[ex]?(?<episode>(?<!\d+)\d{1,3}(?!\d+))(?:[ex-](?<episode>(?<!\d+)\d{1,3}(?!\d+)))?(?:[_. ](?!\d+)(?<remaining>.+)|$)`)
)

// PathRelease is the result of ParsePath. Name is the release name the
// result was read from (see Release.Name): the file name, a title built from
// the season folder and file name, the directory name, or the directory and
// file names joined. It is the file name when nothing parses. Release
// attributes (quality, group, languages) are read from Name, as Sonarr reads
// them from the title it finally parsed.
type PathRelease struct {
	Release
	Name string
}

// ParsePath parses a file path as Sonarr's ParsePath does. Both '/' and '\'
// separate path components. The file name is parsed first. When it does not
// parse, the season folder, the directory name, the directory and file names
// joined by a space, and the directory name with the file's extension are
// tried in that order. A path that parses nowhere returns ErrNotParsed, with
// Name set to the file name. Unlike .NET, a path without a parent directory
// is never resolved against the working directory: it has no fallback.
func ParsePath(path string) (PathRelease, error) {
	if len(path) > maxTitleBytes || !utf8.ValidString(path) {
		return PathRelease{}, ErrInvalidTitle
	}
	directory, file := splitPath(path)
	if file == "" {
		return PathRelease{}, ErrNotParsed
	}
	m := &matcher{}
	file = m.replace(pathEpisodeSpace, file, "${separator}S${season}E${episode}")
	if m.err != nil {
		return PathRelease{}, m.err
	}

	result, err := parseName(file)
	if err != nil {
		return PathRelease{}, err
	}
	if directory == "" {
		if result == nil {
			return PathRelease{Name: file}, ErrNotParsed
		}
		return *result, nil
	}

	// A bare episode file in a season folder is read from both names.
	if episode := m.find(bareEpisodeFile, file); episode != nil &&
		(result == nil || result.MiniSeries || len(result.AbsoluteNumbers) > 0) {
		if season := group(m.find(seasonDirectory, directory), "season"); season != nil {
			numbers := episode.GroupByName("episode").Captures
			first, err := parseNumber(numbers[0].String())
			if err != nil {
				return PathRelease{}, ErrNotParsed
			}
			last, err := parseNumber(numbers[len(numbers)-1].String())
			if err != nil {
				return PathRelease{}, ErrNotParsed
			}
			name := fmt.Sprintf("S%sE%02d", season.String(), first)
			if first != last {
				name += fmt.Sprintf("-E%02d", last)
			}
			if remaining := value(episode, "remaining"); remaining != "" {
				name += " " + remaining
			}
			// Sonarr returns this parse even when it fails.
			return orNotParsed(parseName(name))
		}
	}
	if m.err != nil {
		return PathRelease{}, m.err
	}

	// A numbered file (123.mkv) selects one episode of the directory's release.
	if number, ok := integer(strings.TrimSuffix(file, extensionOf(file))); result == nil && ok {
		result, err = parseName(directory)
		if err != nil {
			return PathRelease{}, err
		}
		switch {
		case result != nil && slices.Contains(result.AbsoluteNumbers, number):
			result.AbsoluteNumbers = []int{number}
		case result != nil && slices.Contains(result.Episodes, number):
			result.Episodes = []int{number}
		default:
			result = nil
		}
	}
	for _, name := range []string{directory + " " + file, directory + extensionOf(file)} {
		if result != nil {
			break
		}
		if result, err = parseName(name); err != nil {
			return PathRelease{}, err
		}
	}
	if result == nil {
		return PathRelease{Name: file}, ErrNotParsed
	}
	return *result, nil
}

// parseName returns nil without an error when name is not a TV release.
func parseName(name string) (*PathRelease, error) {
	release, err := Parse(name)
	if errors.Is(err, ErrNotParsed) || errors.Is(err, ErrInvalidTitle) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &PathRelease{Release: release, Name: release.Name}, nil
}

func orNotParsed(result *PathRelease, err error) (PathRelease, error) {
	if err != nil {
		return PathRelease{}, err
	}
	if result == nil {
		return PathRelease{}, ErrNotParsed
	}
	return *result, nil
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

// integer parses a file stem as .NET's int.TryParse does with its default
// style: optional surrounding white space and sign, ASCII digits only.
func integer(text string) (int, bool) {
	text = strings.TrimSpace(text)
	digits := strings.TrimLeft(text, "+-")
	if len(text)-len(digits) > 1 || digits == "" || strings.Trim(digits, "0123456789") != "" {
		return 0, false
	}
	n, err := strconv.ParseInt(text, 10, 32)
	return int(n), err == nil
}
