package roots

import (
	"context"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	libraryadoption "github.com/gpdl49/bonnyread/internal/domain/library/adoption"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfileextra"
)

type AdoptionConfirmation struct {
	CandidateID string
	MetadataID  *string
	Title       string
	Year        int
	Slot        string
}

type AdoptionHooks struct {
	Authorize func(context.Context, *ent.Client, string) (bool, error)
	Replay    func(context.Context, *store.Tx, int64, libraryadoption.Candidate, string, string) error
	Create    func(context.Context, *store.Tx, libraryadoption.Candidate, *AdoptionConfirmation, string, string, []string) (int64, int64, error)
	Finish    func(context.Context, *store.Tx, int64) error
}

func fileKey(key *string) string {
	if key == nil {
		return ""
	}
	return *key
}

type AdoptionResolver interface {
	ResolveAdoptionProposals(context.Context, []libraryadoption.Candidate)
}

func (service *Service) ScanAdoption(ctx context.Context, scope func(context.Context, *ent.Client) (bool, []string, error), resolver AdoptionResolver) (libraryadoption.Result, error) {
	service.state.RLock()
	defer service.state.RUnlock()
	scan, err := service.state.Adoption().Scan(ctx)
	if err != nil {
		return libraryadoption.Result{}, problem(503, "source_unavailable", "The adoption roots could not be inspected safely")
	}
	files, err := service.store.Catalog.CatalogFile.Query().Where(catalogfile.SourceEQ(catalogfile.SourceLibraryImport)).All(ctx)
	if err != nil {
		return libraryadoption.Result{}, err
	}
	adoptedPaths := make(map[string]bool, len(files))
	adoptedInodes := make(map[string]bool, len(files))
	for _, file := range files {
		adoptedPaths[file.RootFolderID+"/"+file.Path] = true
		adoptedInodes[fileKey(file.FileKey)] = true
	}
	result := libraryadoption.Result{Candidates: []libraryadoption.Candidate{}, Issues: []libraryadoption.Issue{}}
	// Only roots whose movies are in the caller's library:read scope are
	// reported (IAM-064).
	all, roots, err := scope(ctx, service.store.Catalog)
	if err != nil {
		return libraryadoption.Result{}, err
	}
	visible := func(root string) bool { return all || slices.Contains(roots, root) }
	for _, item := range scan.Issues {
		if !visible(item.RootID) {
			continue
		}
		result.Issues = append(result.Issues, item)
	}
	for _, item := range scan.Candidates {
		if !visible(item.RootID) {
			continue
		}
		if adoptedPaths[item.RootID+"/"+item.Path] {
			continue
		}
		if adoptedInodes[item.FileKey] {
			result.Issues = append(result.Issues, libraryadoption.Issue{Code: "duplicate_file", Path: item.Path, RootID: item.RootID})
			continue
		}
		result.Candidates = append(result.Candidates, item)
	}
	if len(result.Candidates) > 0 {
		resolver.ResolveAdoptionProposals(ctx, result.Candidates)
	}
	return result, nil
}

func (service *Service) ConfirmAdoption(ctx context.Context, input *AdoptionConfirmation, hooks AdoptionHooks) error {
	service.state.RLock()
	defer service.state.RUnlock()
	if input == nil || input.Year < 1880 || input.Year > 2100 || !libraryadoption.ValidSlot(input.Slot) {
		return problem(422, "validation_failed", "Choose a supported movie slot and release year")
	}
	title := strings.Join(strings.Fields(input.Title), " ")
	if title == "" || utf8.RuneCountInString(title) > 256 || strings.ContainsFunc(input.Title, unicode.IsControl) {
		return problem(422, "validation_failed", "Enter a movie title")
	}
	scan, err := service.state.Adoption().Scan(ctx)
	if err != nil {
		return problem(503, "source_unavailable", "The adoption roots could not be inspected safely")
	}
	index := slices.IndexFunc(scan.Candidates, func(item libraryadoption.Candidate) bool { return item.ID == input.CandidateID })
	if index < 0 {
		return staleAdoption()
	}
	candidate := scan.Candidates[index]
	allowed, err := hooks.Authorize(ctx, service.store.Catalog, candidate.RootID)
	if err != nil {
		return err
	}
	if !allowed {
		return staleAdoption()
	}
	metadataID, aliases, err := adoptionIdentity(input, title, candidate)
	if err != nil {
		return err
	}
	return service.store.Transact(ctx, func(tx *store.Tx) error {
		if !service.state.Adoption().Current(ctx, candidate) {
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
			return hooks.Replay(ctx, tx, existing[0], candidate, title, metadataID)
		}
		itemID, fileID, err := hooks.Create(ctx, tx, candidate, input, title, metadataID, aliases)
		if err != nil {
			return err
		}
		for _, extra := range candidate.Extras {
			if err := tx.Catalog.CatalogFileExtra.Create().SetFileID(fileID).SetPath(extra.Path).
				SetKind(catalogfileextra.Kind(extra.Kind)).SetManaged(extra.Managed).
				SetLanguage(extra.Language).SetForced(extra.Forced).SetHearingImpaired(extra.HearingImpaired).Exec(ctx); err != nil {
				return err
			}
		}
		return hooks.Finish(ctx, tx, itemID)
	})
}

func staleAdoption() error {
	return problem(409, "stale_candidate", "Scan the library again before confirming this candidate")
}

func adoptionIdentity(input *AdoptionConfirmation, title string, candidate libraryadoption.Candidate) (string, []string, error) {
	var selected string
	aliases := candidate.ExternalIDs
	switch {
	case input.MetadataID != nil:
		selected = libraryadoption.ExternalID(*input.MetadataID)
		if selected == "" || (len(aliases) > 0 && !slices.Contains(aliases, selected)) {
			return "", nil, problem(422, "validation_failed", "Choose a recognized movie ID that agrees with the reviewed metadata")
		}
	case candidate.Match == "ambiguous":
		return "", nil, problem(422, "validation_failed", "Choose the correct external ID from the movie sidecars")
	case len(aliases) > 0:
		selected = aliases[0]
	}
	if selected == "" {
		return catalogrow.LocalMovieMetadataID(title, input.Year), nil, nil
	}
	switch {
	case candidate.Match == "ambiguous" || len(aliases) == 0:
		aliases = []string{selected}
	}
	return "library:" + selected, aliases, nil
}
