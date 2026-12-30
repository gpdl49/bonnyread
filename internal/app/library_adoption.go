package app

import (
	"context"
	"path/filepath"

	"github.com/gpdl49/bonnyread/internal/kinds/movie"

	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

// R8d moves the adoption wire bindings to the API edge.
func (app *App) scanLibraryAdoption(ctx context.Context) (httpapi.Reply, error) {
	result, err := app.rootService().ScanAdoption(ctx, func(ctx context.Context, catalog *ent.Client) (bool, []string, error) {
		return moviecatalog.RootsInScope(ctx, catalog, access.ScopeFilter(requestPrincipal(ctx), "library:read"))
	}, app.movieCatalogue().ResolveAdoptionProposals)
	if err != nil {
		return httpapi.Reply{}, httpapi.RootProblem(err)
	}
	body := gen.LibraryAdoptionScan{Candidates: []gen.LibraryAdoptionCandidate{}}
	type issue = struct {
		Code   string `json:"code"`
		Path   string `json:"path"`
		RootId string `json:"rootId"`
	}
	body.Issues = []issue{}
	for _, item := range result.Issues {
		body.Issues = append(body.Issues, issue{Code: item.Code, Path: item.Path, RootId: item.RootID})
	}
	for _, item := range result.Candidates {
		candidate := gen.LibraryAdoptionCandidate{
			Id: item.ID, RootId: item.RootID, Path: item.Path, SizeBytes: item.Size,
			Title: item.Title, Year: item.Year, Slot: item.Slot, Match: gen.LibraryAdoptionCandidateMatch(item.Match),
			Extras: make([]gen.LibraryExtra, 0, len(item.Extras)),
		}
		if item.Match == "external_id" {
			candidate.MetadataId = &item.ExternalIDs[0]
		} else if item.Match == "ambiguous" {
			candidate.MetadataIds = &item.ExternalIDs
		}
		for _, extra := range item.Extras {
			candidate.Extras = append(candidate.Extras, libraryExtra(extra.Path, gen.LibraryExtraKind(extra.Kind),
				extra.Managed, extra.Language, extra.Forced, extra.HearingImpaired))
		}
		body.Candidates = append(body.Candidates, candidate)
	}
	return response(200, body)
}

func (app *App) confirmLibraryAdoption(ctx context.Context, input *gen.LibraryAdoptionConfirmation) (httpapi.Reply, error) {
	var confirmation *libraryroots.AdoptionConfirmation
	if input != nil {
		confirmation = &libraryroots.AdoptionConfirmation{
			CandidateID: input.CandidateId, MetadataID: input.MetadataId, Title: input.Title, Year: input.Year, Slot: input.Slot,
		}
	}
	var reply httpapi.Reply
	err := movie.ConfirmAdoption(ctx, app.rootService(), requestPrincipal(ctx), confirmation,
		func(ctx context.Context, client *ent.Client, item *catalogrow.Movie, files []catalogrow.MovieFile) error {
			var err error
			reply, err = itemResponse(ctx, client, item, files)
			return err
		})
	return reply, httpapi.RootProblem(movieProblem(err))
}

func itemResponse(ctx context.Context, catalog *ent.Client, item *catalogrow.Movie, files []catalogrow.MovieFile) (httpapi.Reply, error) {
	body, err := catalogItemBody(ctx, catalog, item, files)
	if err != nil {
		return httpapi.Reply{}, err
	}
	return response(200, body)
}

func catalogItemBody(ctx context.Context, catalog *ent.Client, item *catalogrow.Movie, files []catalogrow.MovieFile) (map[string]any, error) {
	body := itemBody(item, files)
	paths := body["files"].([]map[string]any)
	if item.Monitored {
		for index, file := range files {
			paths[index]["rootId"] = file.RootFolderID
		}
		return body, nil
	}
	body["slotPath"] = item.SlotPath
	for index, file := range files {
		extras, err := movie.FileExtras(ctx, catalog, file.ID)
		if err != nil {
			return nil, err
		}
		list := make([]gen.LibraryExtra, 0, len(extras))
		for _, extra := range extras {
			list = append(list, libraryExtra(filepath.ToSlash(extra.Path), gen.LibraryExtraKind(extra.Kind),
				extra.Managed, extra.Language, extra.Forced, extra.HearingImpaired))
		}
		paths[index]["rootId"] = file.RootFolderID
		if file.Transfer != nil {
			paths[index]["transfer"] = *file.Transfer
		}
		paths[index]["extras"] = list
	}
	return body, nil
}

func libraryExtra(path string, kind gen.LibraryExtraKind, managed bool, language string, forced, hearingImpaired bool) gen.LibraryExtra {
	extra := gen.LibraryExtra{Path: path, Kind: kind, Managed: managed}
	if kind == gen.Subtitle {
		extra.Language, extra.Forced, extra.HearingImpaired = &language, &forced, &hearingImpaired
	}
	return extra
}
