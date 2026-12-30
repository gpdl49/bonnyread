package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/metadata"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/sources"
	"github.com/gpdl49/bonnyread/internal/platform/credentials"
)

func MetadataCredentialsBody(rows []sources.CredentialStatus) gen.MetadataCredentials {
	result := gen.MetadataCredentials{Sources: make([]gen.MetadataSourceCredentials, 0, len(rows))}
	for _, row := range rows {
		result.Sources = append(result.Sources, MetadataCredentialBody(row))
	}
	return result
}

func MetadataCredentialBody(row sources.CredentialStatus) gen.MetadataSourceCredentials {
	status, attribution := row.Status, row.Attribution
	return gen.MetadataSourceCredentials{
		Source:      gen.MetadataCredentialSource(row.Source),
		Attribution: gen.MetadataAttribution{Name: attribution.Name, Url: attribution.URL, Notice: attribution.Notice},
		ProjectKey:  status.ProjectKey, UserKey: status.UserKey, PinSupported: row.PINSupported, Pin: status.PIN,
		Origin: gen.MetadataCredentialOrigin(sources.OriginLabel(status.Origin)), Validation: gen.MetadataCredentialValidation(status.Validation),
		LastValidatedAt: status.LastValidatedAt,
	}
}

func MetadataCredentialTestBody(result sources.CredentialTest) gen.MetadataCredentialTest {
	return gen.MetadataCredentialTest{Source: gen.MetadataCredentialSource(result.Source), Outcome: gen.MetadataCredentialTestOutcome(result.Outcome),
		Origin: gen.MetadataCredentialOrigin(sources.OriginLabel(result.Origin)), CheckedAt: result.CheckedAt}
}

func MetadataSourcesBody(rows []sources.SourceStatus) gen.MetadataSources {
	result := gen.MetadataSources{Sources: make([]gen.MetadataSourceInfo, 0, len(rows))}
	for _, row := range rows {
		result.Sources = append(result.Sources, gen.MetadataSourceInfo{
			Source: gen.MetadataCredentialSource(row.Source), Attribution: attributionBody(row.Attribution),
			KeyOrigin: gen.MetadataCredentialOrigin(sources.OriginLabel(row.Credentials.Origin)), Health: sourceHealth(row.Credentials),
		})
	}
	return result
}

func attributionBody(attribution metadata.Attribution) gen.MetadataSourceAttribution {
	body := gen.MetadataSourceAttribution{Name: attribution.Name, Url: attribution.URL, Notice: attribution.Notice,
		Placement: make([]gen.MetadataSourceAttributionPlacement, 0, len(attribution.Placement))}
	if attribution.LogoAsset != "" {
		logo := attribution.LogoAsset
		body.LogoAsset = &logo
	}
	for _, placement := range attribution.Placement {
		body.Placement = append(body.Placement, gen.MetadataSourceAttributionPlacement(placement))
	}
	return body
}

func sourceHealth(status credentials.Status) gen.MetadataSourceInfoHealth {
	switch {
	case status.Origin == credentials.OriginNone:
		return gen.MetadataSourceInfoHealthDisabled
	case status.Validation == credentials.ValidationInvalid:
		return gen.MetadataSourceInfoHealthDegraded
	}
	return gen.MetadataSourceInfoHealthOk
}

func MetadataCredentialProblem(err error) error {
	switch {
	case errors.Is(err, sources.ErrNoCredentialTest):
		return &Problem{Status: http.StatusNotImplemented, Code: "not_implemented", Detail: "This metadata source has no credential test yet."}
	case errors.Is(err, credentials.ErrUnknownSource):
		return &Problem{Status: http.StatusNotFound, Code: "not_found", Detail: "That metadata source has no credentials."}
	case errors.Is(err, credentials.ErrUnsupportedKind):
		return &Problem{Status: http.StatusUnprocessableEntity, Code: "validation_failed", Detail: "This metadata source does not take a PIN."}
	case errors.Is(err, credentials.ErrInvalidSecret):
		return &Problem{Status: http.StatusUnprocessableEntity, Code: "validation_failed", Detail: "Enter a value of printable characters, up to 1024 long."}
	default:
		return err
	}
}

func MetadataDiscoveryBody(page metadata.DiscoverPage, statuses map[string][]sources.SlotStatus) gen.DiscoveryPage {
	out := gen.DiscoveryPage{Page: max(page.Page, 1), TotalPages: page.TotalPages, LibraryStatus: gen.Withheld,
		Results: make([]gen.DiscoveryResult, 0, len(page.Items))}
	for _, item := range page.Items {
		result := gen.DiscoveryResult{TmdbId: item.Ref.ID, Title: item.Title}
		if item.Year > 0 {
			year := item.Year
			result.Year = &year
		}
		if item.Overview != "" {
			overview := item.Overview
			result.Overview = &overview
		}
		if statuses != nil {
			rows := statuses[item.Ref.ID]
			slots := make([]gen.DiscoverySlotStatus, 0, len(rows))
			for _, row := range rows {
				slots = append(slots, gen.DiscoverySlotStatus{SlotId: row.SlotID, Monitored: row.Monitored, Status: gen.DiscoverySlotStatusStatus(row.Status)})
			}
			result.Library = &slots
		}
		out.Results = append(out.Results, result)
	}
	if statuses != nil {
		out.LibraryStatus = gen.Included
	}
	return out
}

func MetadataDiscoveryProblem(err error) error {
	if errors.Is(err, sources.ErrInvalidRelatedID) {
		return &Problem{Status: http.StatusBadRequest, Code: "validation_failed", Detail: "Choose a valid TMDb ID."}
	}
	if errors.Is(err, metadata.ErrNotFound) {
		return &Problem{Status: http.StatusNotFound, Code: "not_found", Detail: "TMDb could not find this title."}
	}
	if _, ok := errors.AsType[*metadata.AuthError](err); ok {
		return &Problem{Status: http.StatusBadGateway, Code: "upstream_auth_failed", Detail: "TMDb needs a valid credential."}
	}
	if errors.Is(err, context.Canceled) {
		return err
	}
	return &Problem{Status: http.StatusServiceUnavailable, Code: "provider_unavailable", Detail: "TMDb is unavailable."}
}
