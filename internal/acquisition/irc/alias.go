package irc

import (
	_ "embed"
	"errors"
	"fmt"
	"regexp"
	"sync"

	"go.yaml.in/yaml/v4"
)

// TrackerAlias links one tracker's ids across definition sources
// (ACQ-057). It is shipped data, loaded read-only.
type TrackerAlias struct {
	Cardigann  string   `yaml:"cardigann" json:"cardigannId,omitempty"`
	IRC        string   `yaml:"irc" json:"ircId,omitempty"`
	Native     string   `yaml:"native" json:"nativeId,omitempty"`
	Extractors []string `yaml:"torrent_id_extractors" json:"torrentIdExtractors,omitempty"`

	compiled []*regexp.Regexp
}

//go:embed trackeralias.yaml
var trackerAliasData []byte

var (
	aliasOnce sync.Once
	aliases   []TrackerAlias
	aliasErr  error
)

// ParseAliases parses and checks an alias file: every entry names at least
// two ids, no id appears twice in a column, and every extractor compiles
// with a named "id" group.
func ParseAliases(data []byte) ([]TrackerAlias, error) {
	var file struct {
		Aliases []TrackerAlias `yaml:"aliases"`
	}
	if err := yaml.Unmarshal(data, &file); err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for i := range file.Aliases {
		a := &file.Aliases[i]
		ids := 0
		for column, id := range map[string]string{"cardigann": a.Cardigann, "irc": a.IRC, "native": a.Native} {
			if id == "" {
				continue
			}
			ids++
			if seen[column+":"+id] {
				return nil, fmt.Errorf("tracker alias %d: duplicate %s id %q", i, column, id)
			}
			seen[column+":"+id] = true
		}
		if ids < 2 {
			return nil, fmt.Errorf("tracker alias %d: needs at least two ids", i)
		}
		for _, pattern := range a.Extractors {
			re, err := regexp.Compile(pattern)
			if err != nil || re.SubexpIndex("id") < 0 {
				return nil, fmt.Errorf("tracker alias %d: extractor needs a valid pattern with an id group", i)
			}
			a.compiled = append(a.compiled, re)
		}
	}
	return file.Aliases, nil
}

// Aliases returns the shipped TrackerAlias map.
func Aliases() []TrackerAlias {
	aliasOnce.Do(func() { aliases, aliasErr = ParseAliases(trackerAliasData) })
	if aliasErr != nil {
		panic(aliasErr) // the shipped file is checked by tests
	}
	return aliases
}

// ErrNoAlias is returned when no alias matches.
var ErrNoAlias = errors.New("no tracker alias")

// AliasForIRC finds the alias of an autobrr identifier.
func AliasForIRC(id string) (TrackerAlias, bool) {
	for _, a := range Aliases() {
		if a.IRC != "" && a.IRC == id {
			return a, true
		}
	}
	return TrackerAlias{}, false
}

// AliasForCardigann finds the alias of a Cardigann definition id.
func AliasForCardigann(id string) (TrackerAlias, bool) {
	for _, a := range Aliases() {
		if a.Cardigann != "" && a.Cardigann == id {
			return a, true
		}
	}
	return TrackerAlias{}, false
}

// TorrentID extracts the tracker torrent id from the first of values (a
// GUID, info URL or download URL) that an extractor matches.
func (a TrackerAlias) TorrentID(values ...string) (string, bool) {
	for _, re := range a.compiled {
		for _, v := range values {
			if m := re.FindStringSubmatch(v); m != nil && m[re.SubexpIndex("id")] != "" {
				return m[re.SubexpIndex("id")], true
			}
		}
	}
	return "", false
}
