package api

import (
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	libraryadoption "github.com/gpdl49/bonnyread/internal/domain/library/adoption"

	"context"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/api/gen"
)

// TVLibraryImportBackend proposes and confirms in-place adoption of existing
// TV series folders (06-import.md IMP-084 to IMP-086).
type TVLibraryImportBackend interface {
	ListTVLibraryImportProposals(ctx context.Context, rootID string) (gen.TVLibraryImportProposals, error)
	ConfirmTVLibraryImport(ctx context.Context, input gen.TVLibraryImportConfirmation) (gen.TVLibraryImportResult, error)
}

func (s *server) tvLibraryImportBackend() (TVLibraryImportBackend, error) {
	backend, ok := s.backend.(TVLibraryImportBackend)
	if !ok {
		return nil, &Problem{Status: http.StatusNotImplemented, Code: "not_implemented", Detail: "This backend does not import TV libraries."}
	}
	return backend, nil
}

func (s *server) ListTVLibraryImportProposals(ctx context.Context, req gen.ListTVLibraryImportProposalsRequestObject) (gen.ListTVLibraryImportProposalsResponseObject, error) {
	backend, err := s.tvLibraryImportBackend()
	if err != nil {
		return nil, err
	}
	var root string
	if req.Params.RootId != nil {
		root = *req.Params.RootId
	}
	body, err := backend.ListTVLibraryImportProposals(ctx, root)
	return gen.ListTVLibraryImportProposals200JSONResponse(body), err
}

func (s *server) ConfirmTVLibraryImport(ctx context.Context, req gen.ConfirmTVLibraryImportRequestObject) (gen.ConfirmTVLibraryImportResponseObject, error) {
	backend, err := s.tvLibraryImportBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ConfirmTVLibraryImport(ctx, *req.Body)
	return gen.ConfirmTVLibraryImport200JSONResponse(body), err
}

// TVAdoption provides the typed proposals and confirmation result to the API.
type TVAdoption interface {
	ListProposals(context.Context, access.Principal, string) (libraryadoption.TVAdoptionProposals, error)
	Confirm(context.Context, access.Principal, libraryadoption.TVAdoptionInput) (libraryadoption.TVAdoptionResult, error)
}

func ListTVLibraryImportProposals(ctx context.Context, adoption TVAdoption, rootID string, problem func(error) error) (gen.TVLibraryImportProposals, error) {
	result, err := adoption.ListProposals(ctx, RequestPrincipal(ctx), rootID)
	wire := gen.TVLibraryImportProposals{Proposals: make([]gen.TVLibraryImportProposal, 0, len(result.Proposals))}
	for _, row := range result.Proposals {
		wire.Proposals = append(wire.Proposals, gen.TVLibraryImportProposal{
			ExternalIds: row.ExternalIDs, Folder: row.Folder, Issues: row.Issues, Match: gen.TVLibraryImportProposalMatch(row.Match),
			MetadataId: row.MetadataID, RootId: row.RootID, SeriesId: row.SeriesID, Title: row.Title, VideoFiles: row.VideoFiles, Year: row.Year,
		})
	}
	return wire, problem(err)
}

func ConfirmTVLibraryImport(ctx context.Context, adoption TVAdoption, input gen.TVLibraryImportConfirmation, problem func(error) error) (gen.TVLibraryImportResult, error) {
	row, err := adoption.Confirm(ctx, RequestPrincipal(ctx), libraryadoption.TVAdoptionInput{Folder: input.Folder, MetadataID: input.MetadataId, RootID: input.RootId})
	if err != nil {
		return gen.TVLibraryImportResult{}, problem(err)
	}
	files := func(rows []libraryadoption.TVAdoptedFile) []gen.TVLibraryImportFile {
		out := make([]gen.TVLibraryImportFile, 0, len(rows))
		for _, file := range rows {
			var reason *gen.TVLibraryImportFileReason
			if file.Reason != nil {
				value := gen.TVLibraryImportFileReason(*file.Reason)
				reason = &value
			}
			out = append(out, gen.TVLibraryImportFile{Episodes: file.Episodes, MediaFileId: file.MediaFileID, Path: file.Path, Reason: reason})
		}
		return out
	}
	return gen.TVLibraryImportResult{Adopted: files(row.Adopted), ExtrasAdded: row.ExtrasAdded, Folder: row.Folder,
		RootId: row.RootID, SeriesId: row.SeriesID, Unmatched: files(row.Unmatched)}, nil
}
