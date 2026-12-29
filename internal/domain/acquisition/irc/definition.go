// Package irc is bonnyread's IRC announce ingest (03-acquisition §14): the
// autobrr announce-definition format and its validation, the announce
// processor that turns announce lines into Releases, the IRC client, the
// per-network supervisor and the TrackerAlias map (OPN-002, OPN-003).
//
// The definition format, the line-matching semantics and the variable
// mapping follow autobrr (https://github.com/autobrr/autobrr,
// GPL-2.0-or-later, used under GPL-3.0 terms per D5a). See NOTICE.
package irc

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"text/template"

	"go.yaml.in/yaml/v4"
)

// Definition is one autobrr announce definition (format version 1 or 2),
// reduced to what announce ingest reads. Unknown keys are ignored.
type Definition struct {
	Version     int       `yaml:"version"`
	Name        string    `yaml:"name"`
	Identifier  string    `yaml:"identifier"`
	Description string    `yaml:"description"`
	Language    string    `yaml:"language"`
	Privacy     string    `yaml:"privacy"`
	Protocol    string    `yaml:"protocol"`
	URLs        []string  `yaml:"urls"`
	Supports    []string  `yaml:"supports"`
	Settings    []Setting `yaml:"settings"`
	IRC         *IRC      `yaml:"irc"`

	// Tombstone fields (definitions/deprecated).
	Reason  string `yaml:"reason"`
	AliasOf string `yaml:"alias_of"`

	// Parse is the version 1 top-level parse block.
	Parse *Parse `yaml:"parse"`
}

// Setting is one user setting of a definition. Secret settings are stored
// in the indexer's settings (ACQ-005).
type Setting struct {
	Name     string `yaml:"name" json:"name"`
	Type     string `yaml:"type" json:"type"`
	Required bool   `yaml:"required" json:"required,omitempty"`
	Label    string `yaml:"label" json:"label,omitempty"`
	Help     string `yaml:"help" json:"help,omitempty"`
	Default  string `yaml:"default" json:"default,omitempty"`
}

// IRC is the network block of a definition.
type IRC struct {
	Network  string    `yaml:"network"`
	Server   string    `yaml:"server"`
	Port     int       `yaml:"port"`
	TLS      bool      `yaml:"tls"`
	Auth     *Auth     `yaml:"auth"`
	Settings []Setting `yaml:"settings"`
	Channels []Channel `yaml:"-"`

	// Version 1 shape.
	legacyChannels   []string
	legacyAnnouncers []string
}

// Auth declares the network's authentication mechanism.
type Auth struct {
	Mechanism string `yaml:"mechanism"`
}

// Channel is one announce channel with its announcers and parse rules.
type Channel struct {
	Name       string   `yaml:"name"`
	Announcers []string `yaml:"announcers"`
	Parse      *Parse   `yaml:"parse"`
}

// UnmarshalYAML accepts both the version 2 channel list and the version 1
// list of channel names with shared announcers.
func (i *IRC) UnmarshalYAML(node *yaml.Node) error {
	var raw struct {
		Network    string    `yaml:"network"`
		Server     string    `yaml:"server"`
		Port       int       `yaml:"port"`
		TLS        bool      `yaml:"tls"`
		Auth       *Auth     `yaml:"auth"`
		Settings   []Setting `yaml:"settings"`
		Channels   yaml.Node `yaml:"channels"`
		Announcers []string  `yaml:"announcers"`
	}
	if err := node.Decode(&raw); err != nil {
		return err
	}
	*i = IRC{Network: raw.Network, Server: raw.Server, Port: raw.Port, TLS: raw.TLS, Auth: raw.Auth, Settings: raw.Settings,
		legacyAnnouncers: raw.Announcers}
	if raw.Channels.Kind != yaml.SequenceNode {
		return nil
	}
	for _, item := range raw.Channels.Content {
		switch item.Kind {
		case yaml.ScalarNode:
			i.legacyChannels = append(i.legacyChannels, item.Value)
		case yaml.MappingNode:
			var channel Channel
			if err := item.Decode(&channel); err != nil {
				return err
			}
			i.Channels = append(i.Channels, channel)
		default:
			return errors.New("irc channel must be a name or a mapping")
		}
	}
	return nil
}

// Parse is a channel's parse block.
type Parse struct {
	Type          string                                  `yaml:"type"`
	ForceSizeUnit string                                  `yaml:"forcesizeunit"`
	SizeUnits     string                                  `yaml:"sizeunits"`
	Lines         []Line                                  `yaml:"lines"`
	Match         Match                                   `yaml:"match"`
	Mappings      map[string]map[string]map[string]string `yaml:"mappings"`
}

// Line is one announce line pattern with its sample tests.
type Line struct {
	Pattern string     `yaml:"pattern"`
	Vars    []string   `yaml:"vars"`
	Ignore  bool       `yaml:"ignore"`
	Tests   []LineTest `yaml:"tests"`

	re *regexp.Regexp
}

// LineTest is a sample announce line and the variables it must yield.
type LineTest struct {
	Line   string            `yaml:"line"`
	Expect map[string]string `yaml:"expect"`
}

// Match holds the URL and release-name templates.
type Match struct {
	InfoURL     string   `yaml:"infourl"`
	DownloadURL string   `yaml:"downloadurl"`
	TorrentURL  string   `yaml:"torrenturl"` // version 1 name of downloadurl
	TorrentName string   `yaml:"torrentname"`
	ReleaseName string   `yaml:"releasename"`
	MagnetURI   string   `yaml:"magneturi"`
	Encode      []string `yaml:"encode"`

	info, download, magnet, name *template.Template
}

// Tombstoned reports whether the file retires an identifier.
func (d *Definition) Tombstoned() bool { return d.IRC == nil && d.Reason != "" }

// BaseURL is the definition's first URL.
func (d *Definition) BaseURL() string {
	if len(d.URLs) == 0 {
		return ""
	}
	return d.URLs[0]
}

// Channel returns the channel config for name, ignoring case.
func (d *Definition) Channel(name string) (*Channel, bool) {
	if d.IRC == nil {
		return nil, false
	}
	for i := range d.IRC.Channels {
		if strings.EqualFold(d.IRC.Channels[i].Name, name) {
			return &d.IRC.Channels[i], true
		}
	}
	return nil, false
}

// SettingNames lists the definition's indexer and network setting names.
func (d *Definition) SettingNames() []string {
	var names []string
	for _, s := range d.Settings {
		names = append(names, s.Name)
	}
	if d.IRC != nil {
		for _, s := range d.IRC.Settings {
			names = append(names, s.Name)
		}
	}
	return names
}

// Secret reports whether the named setting is a secret.
func (d *Definition) Secret(name string) bool {
	for _, s := range d.Settings {
		if s.Name == name {
			return s.Type == "secret"
		}
	}
	if d.IRC != nil {
		for _, s := range d.IRC.Settings {
			if s.Name == name {
				return s.Type == "secret"
			}
		}
	}
	return false
}

// Errors returned by Load. Codes are fixed so reports never echo definition
// text.
var (
	ErrYAML       = errors.New("yaml")
	ErrIdentifier = errors.New("missing-identifier")
	ErrIRC        = errors.New("missing-irc")
	ErrChannel    = errors.New("channel")
	ErrPattern    = errors.New("regex")
	ErrTemplate   = errors.New("template")
	ErrParseType  = errors.New("parse-type")
	ErrURL        = errors.New("missing-urls")
)

// Load parses and compiles one definition. Patterns use Go regexp (D1c);
// templates use text/template without extra functions.
func Load(data []byte) (*Definition, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var def Definition
	if err := dec.Decode(&def); err != nil {
		return nil, ErrYAML
	}
	if err := dec.Decode(new(yaml.Node)); err != io.EOF {
		return nil, ErrYAML
	}
	if def.Identifier == "" {
		return nil, ErrIdentifier
	}
	if def.Tombstoned() {
		return &def, nil
	}
	if def.IRC == nil {
		return nil, ErrIRC
	}
	if len(def.URLs) == 0 {
		return nil, ErrURL
	}
	if len(def.IRC.Channels) == 0 && len(def.IRC.legacyChannels) > 0 {
		if def.Parse == nil {
			return nil, ErrChannel
		}
		for _, name := range def.IRC.legacyChannels {
			parse := *def.Parse
			parse.Lines = slices.Clone(def.Parse.Lines)
			def.IRC.Channels = append(def.IRC.Channels, Channel{Name: name, Announcers: def.IRC.legacyAnnouncers, Parse: &parse})
		}
	}
	if len(def.IRC.Channels) == 0 {
		return nil, ErrChannel
	}
	for i := range def.IRC.Channels {
		channel := &def.IRC.Channels[i]
		if channel.Name == "" || channel.Parse == nil || len(channel.Parse.Lines) == 0 {
			return nil, ErrChannel
		}
		if err := channel.Parse.compile(); err != nil {
			return nil, err
		}
	}
	return &def, nil
}

func (p *Parse) compile() error {
	switch p.Type {
	case "single", "multi", "":
	default:
		return ErrParseType
	}
	if p.Type == "single" && len(p.Lines) != 1 {
		return ErrParseType
	}
	switch p.SizeUnits {
	case "", "binary":
	default:
		return ErrParseType
	}
	for i := range p.Lines {
		line := &p.Lines[i]
		pattern := line.Pattern
		if len(line.Vars) == 0 && !hasNamed(pattern) {
			// autobrr matches unnamed patterns case-insensitively and
			// multi-line.
			pattern = "(?mi)" + pattern
		}
		re, err := regexp.Compile(pattern)
		if err != nil {
			return ErrPattern
		}
		line.re = re
	}
	m := &p.Match
	if m.DownloadURL == "" {
		m.DownloadURL = m.TorrentURL
	}
	if m.ReleaseName == "" {
		m.ReleaseName = m.TorrentName
	}
	for _, t := range []struct {
		text string
		out  **template.Template
	}{{m.InfoURL, &m.info}, {m.DownloadURL, &m.download}, {m.MagnetURI, &m.magnet}, {m.ReleaseName, &m.name}} {
		if t.text == "" {
			continue
		}
		tmpl, err := template.New("").Option("missingkey=zero").Parse(t.text)
		if err != nil {
			return ErrTemplate
		}
		*t.out = tmpl
	}
	return nil
}

var namedGroup = regexp.MustCompile(`\(\?P?<[A-Za-z_][A-Za-z0-9_]*>`)

func hasNamed(pattern string) bool { return namedGroup.MatchString(pattern) }

// Match applies the line to text and adds captured variables to vars. It
// reports whether the line matched. It follows autobrr's three modes: an
// explicit vars list maps groups by position; named groups map by name;
// otherwise the pattern is matched case-insensitively and every match's
// groups are recorded (and an ignore line always matches).
func (l *Line) Match(vars map[string]string, text string) bool {
	switch {
	case len(l.Vars) > 0:
		m := l.re.FindStringSubmatch(text)
		if m == nil || len(m)-1 < len(l.Vars) {
			return false
		}
		for i, name := range l.Vars {
			vars[name] = m[i+1]
		}
		return true
	case len(l.re.SubexpNames()) > 1 && hasNamed(l.Pattern):
		m := l.re.FindStringSubmatch(text)
		if m == nil {
			return false
		}
		for i, name := range l.re.SubexpNames() {
			if i > 0 && name != "" {
				vars[name] = m[i]
			}
		}
		return true
	default:
		if l.Ignore {
			return true
		}
		names := l.re.SubexpNames()
		for _, m := range l.re.FindAllStringSubmatch(text, -1) {
			for i, group := range m {
				name := names[i]
				if name == "" {
					name = "raw"
				}
				vars[name] = group
			}
		}
		return true
	}
}

// RunTests runs every line's sample tests (ACQ-046). It returns one fixed
// code per failing test, without definition text.
func (d *Definition) RunTests() []string {
	if d.IRC == nil {
		return nil
	}
	var failures []string
	for ci, channel := range d.IRC.Channels {
		for li := range channel.Parse.Lines {
			line := &channel.Parse.Lines[li]
			for ti, test := range line.Tests {
				vars := map[string]string{}
				if !line.Match(vars, test.Line) {
					failures = append(failures, fmt.Sprintf("test-nomatch:%d.%d.%d", ci, li, ti))
					continue
				}
				for name, want := range test.Expect {
					if vars[name] != want {
						failures = append(failures, fmt.Sprintf("test-mismatch:%d.%d.%d", ci, li, ti))
						break
					}
				}
			}
		}
	}
	return failures
}
