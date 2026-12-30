package app

import (
	"context"

	"github.com/riverqueue/river/rivertype"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/library/scanning"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

var _ httpapi.TVLibraryImportBackend = (*App)(nil)

// R8d binds the catalogue, scanner and the shared root lock at composition.
func (app *App) tvAdoption() *tv.Adoption {
	return tv.NewAdoption(app.tvCatalogue(), app.releaseParser, &app.rootMu,
		func(ctx context.Context, tx *store.Tx, args scanning.Args) (*rivertype.JobRow, error) {
			return app.scanService().Enqueue(ctx, tx, args)
		})
}

func (app *App) ListTVLibraryImportProposals(ctx context.Context, rootID string) (gen.TVLibraryImportProposals, error) {
	ctx, cancel := callContext(ctx)
	defer cancel()
	result, err := app.tvAdoption().ListProposals(ctx, requestPrincipal(ctx), rootID)
	wire := gen.TVLibraryImportProposals{Proposals: make([]gen.TVLibraryImportProposal, 0, len(result.Proposals))}
	for _, row := range result.Proposals {
		wire.Proposals = append(wire.Proposals, gen.TVLibraryImportProposal{
			ExternalIds: row.ExternalIDs, Folder: row.Folder, Issues: row.Issues, Match: gen.TVLibraryImportProposalMatch(row.Match),
			MetadataId: row.MetadataID, RootId: row.RootID, SeriesId: row.SeriesID, Title: row.Title, VideoFiles: row.VideoFiles, Year: row.Year,
		})
	}
	return wire, tvProblem(err)
}

func (app *App) ConfirmTVLibraryImport(ctx context.Context, input gen.TVLibraryImportConfirmation) (gen.TVLibraryImportResult, error) {
	row, err := app.tvAdoption().Confirm(ctx, requestPrincipal(ctx), tv.AdoptionInput{Folder: input.Folder, MetadataID: input.MetadataId, RootID: input.RootId})
	if err != nil {
		return gen.TVLibraryImportResult{}, tvProblem(err)
	}
	files := func(rows []tv.AdoptedFile) []gen.TVLibraryImportFile {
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
