package api

import (
	"errors"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	namingsvc "github.com/gpdl49/bonnyread/internal/domain/naming/service"
)

func NamingProblem(err error) error {
	if refusal, ok := errors.AsType[*namingsvc.Problem](err); ok {
		response := &Problem{Status: refusal.Status, Code: refusal.Code, Detail: refusal.Detail}
		if refusal.Issues != nil {
			response.Issues = mapNamingSlice(refusal.Issues, namingIssueToWire)
		}
		if refusal.Fields != nil {
			response.Fields = mapNamingSlice(refusal.Fields, namingFieldOutcomeToWire)
		}
		return response
	}
	return RootProblem(err)
}

func mapNamingSlice[T, U any](values []T, convert func(T) U) []U {
	if values == nil {
		return nil
	}
	out := make([]U, 0, len(values))
	for _, value := range values {
		out = append(out, convert(value))
	}
	return out
}

func mapNamingPointer[T, U any](value *T, convert func(T) U) *U {
	if value == nil {
		return nil
	}
	result := convert(*value)
	return &result
}

type wireNamingSample = struct {
	Path     string                         `json:"path"`
	Source   gen.NamingPreviewSamplesSource `json:"source"`
	Title    string                         `json:"title"`
	Warnings []string                       `json:"warnings"`
	Year     int                            `json:"year"`
}

func namingSampleToWire(value namingsvc.PreviewSample) wireNamingSample {
	return wireNamingSample{Path: value.Path, Source: gen.NamingPreviewSamplesSource(value.Source),
		Title: value.Title, Warnings: value.Warnings, Year: value.Year}
}
func NamingAssignmentToWire(value namingsvc.NamingAssignment) gen.NamingAssignment {
	return gen.NamingAssignment{
		EffectiveSchemeId: value.EffectiveSchemeId,
		SchemeId:          value.SchemeId,
		Scope:             gen.NamingAssignmentScope(value.Scope),
	}
}

func namingFieldOutcomeToWire(value namingsvc.NamingFieldOutcome) gen.NamingFieldOutcome {
	return gen.NamingFieldOutcome{
		Detail: value.Detail,
		Status: gen.NamingFieldOutcomeStatus(value.Status),
		Target: value.Target,
	}
}

func namingIssueToWire(value namingsvc.NamingIssue) gen.NamingIssue {
	return gen.NamingIssue{
		Code:     value.Code,
		Detail:   value.Detail,
		Field:    (*gen.NamingIssueField)(value.Field),
		Severity: gen.NamingIssueSeverity(value.Severity),
	}
}

func namingOptionsFromWire(value gen.NamingOptions) namingsvc.NamingOptions {
	return namingsvc.NamingOptions{
		ColonCustom: value.ColonCustom,
		ColonMode:   namingsvc.NamingOptionsColonMode(value.ColonMode),
		IllegalMode: namingsvc.NamingOptionsIllegalMode(value.IllegalMode),
		RangeStyle:  (*namingsvc.NamingOptionsRangeStyle)(value.RangeStyle),
		Rename:      value.Rename,
	}
}

func namingOptionsToWire(value namingsvc.NamingOptions) gen.NamingOptions {
	return gen.NamingOptions{
		ColonCustom: value.ColonCustom,
		ColonMode:   gen.NamingOptionsColonMode(value.ColonMode),
		IllegalMode: gen.NamingOptionsIllegalMode(value.IllegalMode),
		RangeStyle:  (*gen.NamingOptionsRangeStyle)(value.RangeStyle),
		Rename:      value.Rename,
	}
}

func namingPresetSourceToWire(value namingsvc.NamingPresetSource) gen.NamingPresetSource {
	return gen.NamingPresetSource{
		AppVersion: value.AppVersion,
		CapturedAt: value.CapturedAt,
		Commit:     value.Commit,
		Database:   value.Database,
		EntityId:   value.EntityId,
		OriginHost: value.OriginHost,
		PresetName: value.PresetName,
		Source:     gen.NamingPresetSourceSource(value.Source),
	}
}

func NamingPreviewToWire(value namingsvc.NamingPreview) gen.NamingPreview {
	return gen.NamingPreview{
		Issues:  mapNamingSlice(value.Issues, namingIssueToWire),
		Samples: mapNamingSlice(value.Samples, namingSampleToWire),
	}
}

func NamingPreviewRequestFromWire(value gen.NamingPreviewRequest) namingsvc.NamingPreviewRequest {
	return namingsvc.NamingPreviewRequest{
		Kind:      (*namingsvc.NamingPreviewRequestKind)(value.Kind),
		Options:   namingOptionsFromWire(value.Options),
		Templates: namingTemplatesFromWire(value.Templates),
	}
}

func NamingSchemeToWire(value namingsvc.NamingScheme) gen.NamingScheme {
	return gen.NamingScheme{
		Builtin:      value.Builtin,
		CreatedAt:    value.CreatedAt,
		Id:           value.Id,
		Kind:         gen.NamingSchemeKind(value.Kind),
		Name:         value.Name,
		Options:      namingOptionsToWire(value.Options),
		SourcePreset: mapNamingPointer(value.SourcePreset, namingPresetSourceToWire),
		Templates:    namingTemplatesToWire(value.Templates),
		UpdatedAt:    value.UpdatedAt,
		Version:      value.Version,
	}
}

func NamingSchemeImportToWire(value namingsvc.NamingSchemeImport) gen.NamingSchemeImport {
	return gen.NamingSchemeImport{
		Fields: mapNamingSlice(value.Fields, namingFieldOutcomeToWire),
		Scheme: NamingSchemeToWire(value.Scheme),
	}
}

func NamingSchemeInputFromWire(value gen.NamingSchemeInput) namingsvc.NamingSchemeInput {
	return namingsvc.NamingSchemeInput{
		Kind:      (*namingsvc.NamingSchemeInputKind)(value.Kind),
		Name:      value.Name,
		Options:   namingOptionsFromWire(value.Options),
		Templates: namingTemplatesFromWire(value.Templates),
	}
}

func NamingSchemesToWire(value namingsvc.NamingSchemes) gen.NamingSchemes {
	return gen.NamingSchemes{
		Schemes: mapNamingSlice(value.Schemes, NamingSchemeToWire),
	}
}

func namingTemplatesFromWire(value gen.NamingTemplates) namingsvc.NamingTemplates {
	return namingsvc.NamingTemplates{
		ContainerFolder: value.ContainerFolder,
		File:            value.File,
		FileAnime:       value.FileAnime,
		FileDaily:       value.FileDaily,
		SeasonFolder:    value.SeasonFolder,
		SpecialsFolder:  value.SpecialsFolder,
	}
}

func namingTemplatesToWire(value namingsvc.NamingTemplates) gen.NamingTemplates {
	return gen.NamingTemplates{
		ContainerFolder: value.ContainerFolder,
		File:            value.File,
		FileAnime:       value.FileAnime,
		FileDaily:       value.FileDaily,
		SeasonFolder:    value.SeasonFolder,
		SpecialsFolder:  value.SpecialsFolder,
	}
}

func RenamePlanToWire(value namingsvc.RenamePlan) gen.RenamePlan {
	return gen.RenamePlan{
		Entries:  mapNamingSlice(value.Entries, renamePlanEntryToWire),
		SchemeId: value.SchemeId,
	}
}

func RenamePlanApplyResultToWire(value namingsvc.RenamePlanApplyResult) gen.RenamePlanApplyResult {
	return gen.RenamePlanApplyResult{
		Renamed: mapNamingSlice(value.Renamed, renamedFileToWire),
		Skipped: mapNamingSlice(value.Skipped, renameSkipToWire),
	}
}

func renamePlanEntryToWire(value namingsvc.RenamePlanEntry) gen.RenamePlanEntry {
	return gen.RenamePlanEntry{
		CurrentPath:  value.CurrentPath,
		EpisodeIds:   value.EpisodeIds,
		Kind:         gen.RenamePlanEntryKind(value.Kind),
		MediaFileId:  value.MediaFileId,
		MovieId:      value.MovieId,
		ProposedPath: value.ProposedPath,
		Reason:       (*gen.RenamePlanEntryReason)(value.Reason),
		RootId:       value.RootId,
		SchemeId:     value.SchemeId,
		SeriesId:     value.SeriesId,
		Status:       gen.RenamePlanEntryStatus(value.Status),
	}
}

func renameSkipToWire(value namingsvc.RenameSkip) gen.RenameSkip {
	return gen.RenameSkip{
		MediaFileId: value.MediaFileId,
		Reason:      gen.RenameSkipReason(value.Reason),
	}
}

func renamedFileToWire(value namingsvc.RenamedFile) gen.RenamedFile {
	return gen.RenamedFile{
		Extras:      value.Extras,
		From:        value.From,
		MediaFileId: value.MediaFileId,
		RootId:      value.RootId,
		To:          value.To,
	}
}
