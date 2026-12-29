package irc

import (
	"embed"
	"io/fs"
	"slices"
	"strings"
)

// baselineFS holds a small set of unmodified autobrr announce definitions
// (GPL-2.0-or-later; see baseline/NOTICE). They are imported as the first
// definition set of the autobrr feed and superseded by any fetched set
// (OPN-002, ACQ-043).
//
//go:embed baseline/*.yaml baseline/NOTICE baseline/LICENSE.autobrr
var baselineFS embed.FS

// BaselineCommit is the autobrr commit the baseline files were copied from.
const BaselineCommit = "95d87276de7232208b8741396c04bc9a8dc64eb4"

// BaselineFile is one embedded definition file.
type BaselineFile struct {
	Name string
	Data []byte
}

// Baseline returns the embedded definitions in name order.
func Baseline() []BaselineFile {
	entries, err := fs.ReadDir(baselineFS, "baseline")
	if err != nil {
		panic(err)
	}
	var out []BaselineFile
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".yaml") {
			continue
		}
		data, err := baselineFS.ReadFile("baseline/" + e.Name())
		if err != nil {
			panic(err)
		}
		out = append(out, BaselineFile{Name: e.Name(), Data: data})
	}
	slices.SortFunc(out, func(a, b BaselineFile) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// BaselineNotice is the licence notice shipped with the baseline.
func BaselineNotice() []byte {
	data, err := baselineFS.ReadFile("baseline/NOTICE")
	if err != nil {
		panic(err)
	}
	return data
}
