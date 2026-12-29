package irc

import (
	"errors"
	"path"
	"strings"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/cardigann/feed"
)

// IsDefinition reports whether a feed file is an autobrr definition. Files
// under deprecated/ are tombstones.
func IsDefinition(name string) bool {
	return strings.HasSuffix(name, ".yaml") || strings.HasSuffix(name, ".yml")
}

// DefID is a feed file's base name without the extension. Definitions are
// keyed by their identifier, which can differ (iptorrents.yaml is "ipt");
// DefID is the fallback for files that fail to parse.
func DefID(name string) string {
	base := path.Base(name)
	return strings.TrimSuffix(strings.TrimSuffix(base, ".yaml"), ".yml")
}

// Validate checks one IRC definition file (ACQ-046): strict single-document
// YAML, every pattern compiling with Go regexp (D1c), every template
// compiling, and the definition's own sample lines matching.
func Validate(name string, data []byte) feed.Result {
	r := feed.Result{DefID: DefID(name)}
	def, err := Load(data)
	if errors.Is(err, ErrIRC) {
		// Matrix-only and generic feed definitions are not IRC definitions.
		r.Errors = append(r.Errors, "not-irc")
		return r
	}
	if err != nil {
		r.Errors = append(r.Errors, err.Error())
		return r
	}
	// autobrr keys definitions by identifier, as do indexers'
	// irc_definition_id values.
	r.DefID = def.Identifier
	r.Meta = feed.Meta{ID: def.Identifier, Name: def.Name, Type: def.Privacy, Language: def.Language, Links: def.URLs}
	if def.Tombstoned() {
		r.Meta.Tombstone = &feed.Tombstone{Reason: def.Reason, AliasOf: def.AliasOf}
		r.Valid = true
		return r
	}
	r.Errors = append(r.Errors, def.RunTests()...)
	r.Valid = len(r.Errors) == 0
	return r
}
