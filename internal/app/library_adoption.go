package app

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	libraryadoption "github.com/gpdl49/bonnyread/internal/domain/library/adoption"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfileextra"
)

func (app *App) scanLibraryAdoption(ctx context.Context) (httpapi.Reply, error) {
	app.rootMu.RLock()
	defer app.rootMu.RUnlock()
	scan, err := app.adoption.Scan(ctx)
	if err != nil {
		return httpapi.Reply{}, problem(503, "source_unavailable", "The adoption roots could not be inspected safely")
	}
	files, err := app.store.Catalog.CatalogFile.Query().Where(catalogfile.SourceEQ(catalogfile.SourceLibraryImport)).All(ctx)
	if err != nil {
		return httpapi.Reply{}, err
	}
	adoptedPaths := make(map[string]bool, len(files))
	adoptedInodes := make(map[string]bool, len(files))
	for _, file := range files {
		adoptedPaths[file.RootFolderID+"/"+file.Path] = true
		adoptedInodes[valueOf(file.FileKey)] = true
	}
	result := gen.LibraryAdoptionScan{Candidates: []gen.LibraryAdoptionCandidate{}}
	type issue = struct {
		Code   string `json:"code"`
		Path   string `json:"path"`
		RootId string `json:"rootId"`
	}
	result.Issues = []issue{}
	// Only roots whose movies are in the caller's library:read scope are
	// reported (IAM-064).
	all, roots, err := rootsInScope(ctx, app.store.Catalog, access.ScopeFilter(requestPrincipal(ctx), "library:read"))
	if err != nil {
		return httpapi.Reply{}, err
	}
	visible := func(root string) bool { return all || slices.Contains(roots, root) }
	for _, item := range scan.Issues {
		if !visible(item.RootID) {
			continue
		}
		result.Issues = append(result.Issues, issue{Code: item.Code, Path: item.Path, RootId: item.RootID})
	}
	for _, item := range scan.Candidates {
		if !visible(item.RootID) {
			continue
		}
		if adoptedPaths[item.RootID+"/"+item.Path] {
			continue
		}
		if adoptedInodes[item.FileKey] {
			result.Issues = append(result.Issues, issue{Code: "duplicate_file", Path: item.Path, RootId: item.RootID})
			continue
		}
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
		result.Candidates = append(result.Candidates, candidate)
	}
	if len(result.Candidates) > 0 {
		app.resolveAdoptionProposals(ctx, result.Candidates)
	}
	return response(200, result)
}

func (app *App) resolveAdoptionProposals(ctx context.Context, candidates []gen.LibraryAdoptionCandidate) {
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

func resolveAdoptionProposal(candidate *gen.LibraryAdoptionCandidate, catalog acquisition.Movie) {
	if candidate.Match == gen.Ambiguous || catalog.ID == "" {
		return
	}
	if candidate.MetadataId != nil {
		if !slices.Contains(catalog.ExternalIDs, *candidate.MetadataId) {
			return
		}
	} else if candidate.Year != catalog.Year || !strings.EqualFold(candidate.Title, catalog.Title) {
		return
	}
	candidate.Title, candidate.Year = catalog.Title, catalog.Year
}

func (app *App) confirmLibraryAdoption(ctx context.Context, input *gen.LibraryAdoptionConfirmation) (httpapi.Reply, error) {
	app.rootMu.RLock()
	defer app.rootMu.RUnlock()
	if input == nil || input.Year < 1880 || input.Year > 2100 || !libraryadoption.ValidSlot(input.Slot) {
		return httpapi.Reply{}, problem(422, "validation_failed", "Choose a supported movie slot and release year")
	}
	title := strings.Join(strings.Fields(input.Title), " ")
	if title == "" || utf8.RuneCountInString(title) > 256 || strings.ContainsFunc(input.Title, unicode.IsControl) {
		return httpapi.Reply{}, problem(422, "validation_failed", "Enter a movie title")
	}
	scan, err := app.adoption.Scan(ctx)
	if err != nil {
		return httpapi.Reply{}, problem(503, "source_unavailable", "The adoption roots could not be inspected safely")
	}
	index := slices.IndexFunc(scan.Candidates, func(item libraryadoption.Candidate) bool { return item.ID == input.CandidateId })
	if index < 0 {
		return httpapi.Reply{}, staleAdoption()
	}
	candidate := scan.Candidates[index]
	target, err := rootTarget(ctx, app.store.Catalog, candidate.RootID)
	if err != nil {
		return httpapi.Reply{}, err
	}
	// A candidate in a root outside the caller's scope is reported like an
	// unknown one.
	if err := authorizeTarget(ctx, "library:create", target); err != nil {
		var p *httpapi.Problem
		if errors.As(err, &p) && p.Status == 404 {
			return httpapi.Reply{}, staleAdoption()
		}
		return httpapi.Reply{}, err
	}
	metadataID, aliases, err := adoptionIdentity(input, title, candidate)
	if err != nil {
		return httpapi.Reply{}, err
	}
	var reply httpapi.Reply
	err = app.store.Transact(ctx, func(tx *store.Tx) error {
		if !app.adoption.Current(ctx, candidate) {
			return staleAdoption()
		}
		existing, err := tx.Catalog.CatalogFile.Query().Where(catalogfile.Or(
			catalogfile.And(catalogfile.RootFolderIDEQ(candidate.RootID), catalogfile.PathEQ(candidate.Path)),
			catalogfile.FileKeyEQ(candidate.FileKey),
		)).IDs(ctx)
		switch {
		case err != nil:
			return err
		case len(existing) > 1:
			return problem(409, "conflict", "This file or movie already belongs to another placement")
		case len(existing) == 1:
			file, err := store.MovieFileByID(ctx, tx.Catalog, existing[0])
			if ent.IsNotFound(err) {
				return problem(409, "conflict", "This path or file already belongs to another placement")
			}
			if err != nil {
				return err
			}
			reply, err = repeatedAdoption(ctx, tx, file, candidate, input, title, metadataID)
			return err
		}
		movies, err := store.AllMovies(ctx, tx.Catalog)
		if err != nil {
			return err
		}
		for _, item := range movies {
			if item.Monitored && !strings.HasPrefix(item.MetadataID, "tmdb:") {
				continue
			}
			if item.MetadataID == metadataID || slices.ContainsFunc(aliases, func(id string) bool {
				return slices.Contains(item.ExternalIds, id)
			}) {
				return problem(409, "title_exists", "This movie already exists in the library")
			}
		}
		created, err := store.CreateMovie(ctx, tx, store.MovieInput{Title: title, Year: input.Year, Slot: input.Slot,
			ExternalIDs: append([]string{metadataID}, aliases...),
			Placement:   &store.MoviePlacement{RootID: candidate.RootID, Folder: store.MovieFolderOf(candidate.Path)}})
		if errors.Is(err, store.ErrMovieHasNoSlot) {
			return problem(409, "conflict", "Configure a movie quality profile before adopting files")
		}
		if err != nil {
			return err
		}
		itemID := created.ID
		file, err := store.AddMovieFile(ctx, tx, itemID, store.MovieFileInput{RootID: candidate.RootID, Path: candidate.Path,
			SizeBytes: candidate.Size, FileKey: candidate.FileKey, CandidateID: candidate.ID,
			Source: catalogfile.SourceLibraryImport, Transfer: catalogfile.TransferInPlace})
		if errors.Is(err, store.ErrMovieHasNoSlot) {
			return problem(409, "conflict", "Configure a movie quality profile before adopting files")
		}
		if err != nil {
			return err
		}
		for _, extra := range candidate.Extras {
			if err := tx.Catalog.CatalogFileExtra.Create().SetFileID(file.ID).SetPath(extra.Path).
				SetKind(catalogfileextra.Kind(extra.Kind)).SetManaged(extra.Managed).
				SetLanguage(extra.Language).SetForced(extra.Forced).SetHearingImpaired(extra.HearingImpaired).Exec(ctx); err != nil {
				return err
			}
		}
		if _, err := store.MovieFilesChanged(ctx, tx, itemID); err != nil {
			return err
		}
		view, err := store.MovieByID(ctx, tx.Catalog, itemID)
		if err != nil {
			return err
		}
		if err := publishChange(ctx, tx, "items", "item", view.APIID(), "created", 1); err != nil {
			return err
		}
		files, err := store.MovieFilesOf(ctx, tx.Catalog, itemID)
		if err != nil {
			return err
		}
		reply, err = itemResponse(ctx, tx.Catalog, view, files)
		return err
	})
	if ent.IsConstraintError(err) || ent.IsNotSingular(err) {
		return httpapi.Reply{}, problem(409, "conflict", "This file or movie already belongs to another placement")
	}
	return reply, err
}

func staleAdoption() error {
	return problem(409, "stale_candidate", "Scan the library again before confirming this candidate")
}

func adoptionIdentity(input *gen.LibraryAdoptionConfirmation, title string, candidate libraryadoption.Candidate) (string, []string, error) {
	var selected string
	aliases := candidate.ExternalIDs
	switch {
	case input.MetadataId != nil:
		selected = libraryadoption.ExternalID(*input.MetadataId)
		if selected == "" || (len(aliases) > 0 && !slices.Contains(aliases, selected)) {
			return "", nil, problem(422, "validation_failed", "Choose a recognized movie ID that agrees with the reviewed metadata")
		}
	case candidate.Match == "ambiguous":
		return "", nil, problem(422, "validation_failed", "Choose the correct external ID from the movie sidecars")
	case len(aliases) > 0:
		selected = aliases[0]
	}
	if selected == "" {
		return store.LocalMovieMetadataID(title, input.Year), nil, nil
	}
	switch {
	case candidate.Match == "ambiguous" || len(aliases) == 0:
		aliases = []string{selected}
	}
	return "library:" + selected, aliases, nil
}

func repeatedAdoption(ctx context.Context, tx *store.Tx, file store.MovieFile, candidate libraryadoption.Candidate, input *gen.LibraryAdoptionConfirmation, title, metadataID string) (httpapi.Reply, error) {
	if file.RootFolderID != candidate.RootID || file.Path != candidate.Path || valueOf(file.FileKey) != candidate.FileKey {
		return httpapi.Reply{}, problem(409, "conflict", "This path or file already belongs to another placement")
	}
	item, err := store.MovieByID(ctx, tx.Catalog, file.ItemID)
	if err != nil {
		return httpapi.Reply{}, err
	}
	matchesID := item.MetadataID == metadataID || slices.Contains(item.ExternalIds, strings.TrimPrefix(metadataID, "library:"))
	if !matchesID || item.Title != title || item.Year != input.Year || item.Slot != input.Slot || valueOf(file.CandidateID) != candidate.ID {
		return httpapi.Reply{}, problem(409, "conflict", "This file already has a different placement")
	}
	return itemResponse(ctx, tx.Catalog, item, []store.MovieFile{file})
}

func itemResponse(ctx context.Context, catalog *ent.Client, item *store.Movie, files []store.MovieFile) (httpapi.Reply, error) {
	body, err := catalogItemBody(ctx, catalog, item, files)
	if err != nil {
		return httpapi.Reply{}, err
	}
	return response(200, body)
}

func catalogItemBody(ctx context.Context, catalog *ent.Client, item *store.Movie, files []store.MovieFile) (map[string]any, error) {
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
