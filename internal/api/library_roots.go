package api

import (
	"errors"

	"github.com/oapi-codegen/nullable"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/library/roots"
)

func RootFolderToWire(view roots.View) gen.RootFolderResource {
	if view.RootFolder == nil {
		return gen.RootFolderResource{}
	}
	row := view.RootFolder
	body := gen.RootFolderResource{
		Id: row.ID, Path: row.Path, Kind: gen.RootFolderResourceKind(row.MediaKind), Marker: row.Marker,
		ReadOnly: row.ReadOnly, DefaultImport: row.DefaultImport, Version: row.Version,
		SlotDefinitionId: nullable.NewNullNullable[any](), DefaultNamingSchemeId: nullable.NewNullNullable[string](),
		Issues: []gen.RootFolderIssue{}, FreeBytes: view.FreeBytes,
		Scan: gen.RootFolderScanSettings(view.Scan),
	}
	body.AddDefaults.AutoAdd = row.AutoAdd
	body.ImportOptions.Method = gen.RootFolderResourceImportOptionsMethod(row.ImportMethod)
	body.ImportOptions.VerifyHash = row.VerifyHash
	if row.DefaultNamingSchemeID != nil {
		body.DefaultNamingSchemeId.Set(*row.DefaultNamingSchemeID)
	}
	if view.Issue != "" {
		body.Issues = append(body.Issues, gen.RootFolderIssue{Code: "platform.root_unavailable", Reason: gen.RootFolderIssueReason(view.Issue)})
	}
	return body
}

type translatedRootError struct {
	error
	response *Problem
}

func (err *translatedRootError) Unwrap() []error { return []error{err.response, err.error} }

func RootProblem(err error) error {
	if _, ok := err.(*translatedRootError); ok {
		return err
	}
	if refusal, ok := errors.AsType[*roots.Problem](err); ok {
		response := &Problem{Status: refusal.Status, Code: refusal.Code, Detail: refusal.Detail}
		if err == refusal {
			return response
		}
		return &translatedRootError{error: err, response: response}
	}
	return err
}
