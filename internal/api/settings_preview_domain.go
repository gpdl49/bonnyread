package api

import (
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/settingspreview"
)

func SettingsPreviewToWire(preview settingspreview.Preview) gen.SettingsPreview {
	result := gen.SettingsPreview{
		Source: gen.SettingsSource(preview.Source), Version: preview.Version,
		Fields: make([]gen.SettingsPreviewField, 0, len(preview.Fields)),
	}
	type issue = struct {
		Code     string `json:"code"`
		Endpoint string `json:"endpoint"`
	}
	result.Issues = make([]issue, 0, len(preview.Issues))
	for _, value := range preview.Fields {
		result.Fields = append(result.Fields, gen.SettingsPreviewField{
			Endpoint: value.Endpoint, Field: value.Field, Status: gen.SettingsPreviewFieldStatus(value.Status),
			RequiresCredential: value.RequiresCredential, Target: value.Target, Value: value.Value,
		})
	}
	for _, value := range preview.Issues {
		result.Issues = append(result.Issues, issue(value))
	}
	return result
}
