package api

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"
	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

func (api *MovieAPI) ScanAdoption(ctx context.Context, roots *libraryroots.Service) (Reply, error) {
	result, err := roots.ScanAdoption(ctx, func(ctx context.Context, catalog *ent.Client) (bool, []string, error) {
		return api.catalogue().RootsInScope(ctx, catalog, access.ScopeFilter(RequestPrincipal(ctx), "library:read"))
	}, api.catalogue())
	if err != nil {
		return Reply{}, RootProblem(err)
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
			candidate.Extras = append(candidate.Extras, LibraryExtra(extra.Path, gen.LibraryExtraKind(extra.Kind),
				extra.Managed, extra.Language, extra.Forced, extra.HearingImpaired))
		}
		body.Candidates = append(body.Candidates, candidate)
	}
	return Response(200, body)
}

func (api *MovieAPI) ConfirmAdoption(ctx context.Context, roots *libraryroots.Service, input *gen.LibraryAdoptionConfirmation) (Reply, error) {
	var confirmation *libraryroots.AdoptionConfirmation
	if input != nil {
		confirmation = &libraryroots.AdoptionConfirmation{
			CandidateID: input.CandidateId, MetadataID: input.MetadataId, Title: input.Title, Year: input.Year, Slot: input.Slot,
		}
	}
	var reply Reply
	err := api.catalogue().ConfirmAdoption(ctx, roots, RequestPrincipal(ctx), confirmation,
		func(ctx context.Context, client *ent.Client, item *catalogrow.Movie, files []catalogrow.MovieFile) error {
			var err error
			reply, err = api.ItemResponse(ctx, client, item, files)
			return err
		})
	return reply, RootProblem(api.problem(err))
}
