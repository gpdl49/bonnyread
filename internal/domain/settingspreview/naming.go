package settingspreview

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	namingengine "github.com/gpdl49/bonnyread/internal/domain/naming"
)

const TargetColonReplacement = "naming.colonReplacementFormat"

// RadarrNaming contains only the settings the naming importer can map.
// Nil fields need manual input or an explicitly accepted default.
type RadarrNaming struct {
	MovieFolderFormat   *string
	StandardMovieFormat *string
	RenameMovies        *bool
	ReplaceIllegal      *bool
	Colon               namingengine.ColonMode
	OriginHost          string
	AppVersion          string
}

// PreviewRadarrNaming uses the same version check, origin and credential
// withholding as Preview, with typed fields for the naming importer.
func (client *Client) PreviewRadarrNaming(ctx context.Context) (RadarrNaming, error) {
	var settings RadarrNaming
	_, err := client.preview(ctx, gen.Radarr, &settings)
	return settings, err
}

func (settings *RadarrNaming) read(b *builder, raw json.RawMessage) {
	var fields map[string]json.RawMessage
	if !object(raw, &fields) {
		return
	}
	for key, value := range fields {
		if sensitiveName.MatchString(key) {
			var credential string
			if json.Unmarshal(value, &credential) == nil {
				b.secret(credential)
			}
		}
	}
	settings.MovieFolderFormat = namingFormat(fields["movieFolderFormat"])
	settings.StandardMovieFormat = namingFormat(fields["standardMovieFormat"])
	_ = json.Unmarshal(fields["renameMovies"], &settings.RenameMovies)
	_ = json.Unmarshal(fields["replaceIllegalCharacters"], &settings.ReplaceIllegal)
	settings.Colon = radarrColonMode(fields["colonReplacementFormat"])
	// Radarr deletes colons when replacement is off, regardless of the enum.
	if settings.ReplaceIllegal != nil && !*settings.ReplaceIllegal {
		settings.Colon = namingengine.ColonDelete
	}
}

func (settings *RadarrNaming) finish(b *builder, host, version string) {
	if settings.MovieFolderFormat != nil && b.leaks(*settings.MovieFolderFormat) {
		settings.MovieFolderFormat = nil
	}
	if settings.StandardMovieFormat != nil && b.leaks(*settings.StandardMovieFormat) {
		settings.StandardMovieFormat = nil
	}
	if safeHost := hostValue(&host); safeHost != nil && !b.leaks(*safeHost) {
		settings.OriginHost = *safeHost
	}
	if !b.leaks(version) {
		settings.AppVersion = version
	}
}

func namingFormat(raw json.RawMessage) *string {
	var value string
	if json.Unmarshal(raw, &value) != nil || !printable(value, 1024) {
		return nil
	}
	return &value
}

func radarrColonMode(raw json.RawMessage) namingengine.ColonMode {
	var value string
	if json.Unmarshal(raw, &value) != nil {
		value = string(raw)
	}
	// Radarr's enum is serialized as camel case. The numeric form uses the
	// same pinned enum values.
	switch strings.ToLower(value) {
	case "delete", "0":
		return namingengine.ColonDelete
	case "dash", "1":
		return namingengine.ColonDash
	case "spacedash", "space_dash", "2":
		return namingengine.ColonSpaceDash
	case "spacedashspace", "space_dash_space", "3":
		return namingengine.ColonSpaceDashSpace
	case "smart", "4":
		return namingengine.ColonSmart
	default:
		return ""
	}
}
