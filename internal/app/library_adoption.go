package app

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"time"

	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	libraryadoption "github.com/gpdl49/bonnyread/internal/domain/library/adoption"
	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfileextra"
)

func (app *App) scanLibraryAdoption(ctx context.Context) (httpapi.Reply, error) {
	result, err := app.rootService().ScanAdoption(ctx, func(ctx context.Context, catalog *ent.Client) (bool, []string, error) {
		return moviecatalog.RootsInScope(ctx, catalog, access.ScopeFilter(requestPrincipal(ctx), "library:read"))
	}, app.resolveAdoptionProposals)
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

// R8b owns movie proposal lookup and confirmation settlement.
func (app *App) resolveAdoptionProposals(ctx context.Context, candidates []libraryadoption.Candidate) {
	lookup, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	catalog, err := app.managed.LegacyIndexer().CatalogMovie(lookup)
	if err != nil {
		return
	}
	for i := range candidates {
		resolveAdoptionProposal(&candidates[i], catalog)
	}
}

func resolveAdoptionProposal(candidate *libraryadoption.Candidate, catalog acquisition.Movie) {
	if candidate.Match == "ambiguous" || catalog.ID == "" {
		return
	}
	if candidate.Match == "external_id" {
		if !slices.Contains(catalog.ExternalIDs, candidate.ExternalIDs[0]) {
			return
		}
	} else if candidate.Year != catalog.Year || !strings.EqualFold(candidate.Title, catalog.Title) {
		return
	}
	candidate.Title, candidate.Year = catalog.Title, catalog.Year
}

func (app *App) confirmLibraryAdoption(ctx context.Context, input *gen.LibraryAdoptionConfirmation) (httpapi.Reply, error) {
	var confirmation *libraryroots.AdoptionConfirmation
	if input != nil {
		confirmation = &libraryroots.AdoptionConfirmation{
			CandidateID: input.CandidateId, MetadataID: input.MetadataId, Title: input.Title, Year: input.Year, Slot: input.Slot,
		}
	}
	var reply httpapi.Reply
	err := app.rootService().ConfirmAdoption(ctx, confirmation, libraryroots.AdoptionHooks{
		Authorize: authorizeAdoption,
		Replay: func(ctx context.Context, tx *store.Tx, id int64, candidate libraryadoption.Candidate, title, metadataID string) error {
			file, err := catalogrow.MovieFileByID(ctx, tx.Catalog, id)
			if ent.IsNotFound(err) {
				return problem(409, "conflict", "This path or file already belongs to another placement")
			}
			if err != nil {
				return err
			}
			reply, err = repeatedAdoption(ctx, tx, file, candidate, confirmation, title, metadataID)
			return err
		},
		Create: createAdoptedMovie,
		Finish: func(ctx context.Context, tx *store.Tx, itemID int64) error {
			var err error
			reply, err = finishAdoptedMovie(ctx, tx, itemID)
			return err
		},
	})
	if ent.IsConstraintError(err) || ent.IsNotSingular(err) {
		return httpapi.Reply{}, problem(409, "conflict", "This file or movie already belongs to another placement")
	}
	return reply, httpapi.RootProblem(err)
}

func authorizeAdoption(ctx context.Context, catalog *ent.Client, rootID string) (bool, error) {
	target, err := rootTarget(ctx, catalog, rootID)
	if err != nil {
		return false, err
	}
	// A candidate in a root outside the caller's scope is reported like an
	// unknown one.
	if err := authorizeTarget(ctx, "library:create", target); err != nil {
		var p *httpapi.Problem
		if errors.As(err, &p) && p.Status == 404 {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func createAdoptedMovie(ctx context.Context, tx *store.Tx, candidate libraryadoption.Candidate, input *libraryroots.AdoptionConfirmation, title, metadataID string, aliases []string) (int64, int64, error) {
	movies, err := catalogrow.AllMovies(ctx, tx.Catalog)
	if err != nil {
		return 0, 0, err
	}
	for _, item := range movies {
		if item.Monitored && !strings.HasPrefix(item.MetadataID, "tmdb:") {
			continue
		}
		if item.MetadataID == metadataID || slices.ContainsFunc(aliases, func(id string) bool {
			return slices.Contains(item.ExternalIds, id)
		}) {
			return 0, 0, problem(409, "title_exists", "This movie already exists in the library")
		}
	}
	created, err := moviecatalog.CreateMovie(ctx, tx, moviecatalog.MovieInput{Title: title, Year: input.Year, Slot: input.Slot,
		ExternalIDs: append([]string{metadataID}, aliases...),
		Placement:   &moviecatalog.MoviePlacement{RootID: candidate.RootID, Folder: catalogrow.MovieFolderOf(candidate.Path)}})
	if errors.Is(err, moviecatalog.ErrMovieHasNoSlot) {
		return 0, 0, problem(409, "conflict", "Configure a movie quality profile before adopting files")
	}
	if err != nil {
		return 0, 0, err
	}
	itemID := created.ID
	file, err := moviecatalog.AddMovieFile(ctx, tx, itemID, moviecatalog.MovieFileInput{RootID: candidate.RootID, Path: candidate.Path,
		SizeBytes: candidate.Size, FileKey: candidate.FileKey, CandidateID: candidate.ID,
		Source: catalogfile.SourceLibraryImport, Transfer: catalogfile.TransferInPlace})
	if errors.Is(err, moviecatalog.ErrMovieHasNoSlot) {
		return 0, 0, problem(409, "conflict", "Configure a movie quality profile before adopting files")
	}
	if err != nil {
		return 0, 0, err
	}
	return itemID, file.ID, nil
}

func finishAdoptedMovie(ctx context.Context, tx *store.Tx, itemID int64) (httpapi.Reply, error) {
	if _, err := moviecatalog.MovieFilesChanged(ctx, tx, itemID); err != nil {
		return httpapi.Reply{}, err
	}
	view, err := catalogrow.MovieByID(ctx, tx.Catalog, itemID)
	if err != nil {
		return httpapi.Reply{}, err
	}
	if err := publishChange(ctx, tx, "items", "item", view.APIID(), "created", 1); err != nil {
		return httpapi.Reply{}, err
	}
	files, err := catalogrow.MovieFilesOf(ctx, tx.Catalog, itemID)
	if err != nil {
		return httpapi.Reply{}, err
	}
	return itemResponse(ctx, tx.Catalog, view, files)
}

func repeatedAdoption(ctx context.Context, tx *store.Tx, file catalogrow.MovieFile, candidate libraryadoption.Candidate, input *libraryroots.AdoptionConfirmation, title, metadataID string) (httpapi.Reply, error) {
	if file.RootFolderID != candidate.RootID || file.Path != candidate.Path || valueOf(file.FileKey) != candidate.FileKey {
		return httpapi.Reply{}, problem(409, "conflict", "This path or file already belongs to another placement")
	}
	item, err := catalogrow.MovieByID(ctx, tx.Catalog, file.ItemID)
	if err != nil {
		return httpapi.Reply{}, err
	}
	matchesID := item.MetadataID == metadataID || slices.Contains(item.ExternalIds, strings.TrimPrefix(metadataID, "library:"))
	if !matchesID || item.Title != title || item.Year != input.Year || item.Slot != input.Slot || valueOf(file.CandidateID) != candidate.ID {
		return httpapi.Reply{}, problem(409, "conflict", "This file already has a different placement")
	}
	return itemResponse(ctx, tx.Catalog, item, []catalogrow.MovieFile{file})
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
		extras, err := catalog.CatalogFileExtra.Query().Where(catalogfileextra.FileIDEQ(file.ID)).Order(ent.Asc("path")).All(ctx)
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
