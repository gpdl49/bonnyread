package movie

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	libraryadoption "github.com/gpdl49/bonnyread/internal/domain/library/adoption"
	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/titlekey"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfileextra"
)

func (s *Catalogue) ResolveAdoptionProposals(ctx context.Context, candidates []libraryadoption.Candidate) {
	lookup, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	catalog, err := s.legacyIndexer().CatalogMovie(lookup)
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
	} else if candidate.Year != catalog.Year || titlekey.Key(candidate.Title) != titlekey.Key(catalog.Title) {
		return
	}
	candidate.Title, candidate.Year = catalog.Title, catalog.Year
}

type adoptionReply func(context.Context, *ent.Client, *catalogrow.Movie, []catalogrow.MovieFile) error

func (*Catalogue) ConfirmAdoption(ctx context.Context, roots *libraryroots.Service, principal access.Principal, confirmation *libraryroots.AdoptionConfirmation, reply func(context.Context, *ent.Client, *catalogrow.Movie, []catalogrow.MovieFile) error) error {
	err := roots.ConfirmAdoption(ctx, confirmation, libraryroots.AdoptionHooks{
		Authorize: func(ctx context.Context, catalog *ent.Client, rootID string) (bool, error) {
			return authorizeAdoption(ctx, catalog, principal, rootID)
		},
		Replay: func(ctx context.Context, tx *store.Tx, id int64, candidate libraryadoption.Candidate, title, metadataID string) error {
			file, err := catalogrow.MovieFileByID(ctx, tx.Catalog, id)
			if ent.IsNotFound(err) {
				return problem(409, "conflict", "This path or file already belongs to another placement")
			}
			if err != nil {
				return err
			}
			return repeatedAdoption(ctx, tx, file, candidate, confirmation, title, metadataID, reply)
		},
		Create: createAdoptedMovie,
		Finish: func(ctx context.Context, tx *store.Tx, itemID int64) error {
			return finishAdoptedMovie(ctx, tx, itemID, reply)
		},
	})
	if ent.IsConstraintError(err) || ent.IsNotSingular(err) {
		return problem(409, "conflict", "This file or movie already belongs to another placement")
	}
	return err
}
func authorizeAdoption(ctx context.Context, catalog *ent.Client, principal access.Principal, rootID string) (bool, error) {
	target, err := moviecatalog.RootTarget(ctx, catalog, rootID)
	if err != nil {
		return false, err
	}
	// A candidate in a root outside the caller's scope is reported like an
	// unknown one.
	if err := access.AuthorizeMutation(principal, "library:create", target); err != nil {
		var p *access.Denial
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

func finishAdoptedMovie(ctx context.Context, tx *store.Tx, itemID int64, reply adoptionReply) error {
	if _, err := moviecatalog.MovieFilesChanged(ctx, tx, itemID); err != nil {
		return err
	}
	view, err := catalogrow.MovieByID(ctx, tx.Catalog, itemID)
	if err != nil {
		return err
	}
	if err := store.PublishChange(ctx, tx, "items", "item", view.APIID(), "created", 1); err != nil {
		return err
	}
	files, err := catalogrow.MovieFilesOf(ctx, tx.Catalog, itemID)
	if err != nil {
		return err
	}
	return reply(ctx, tx.Catalog, view, files)
}

func repeatedAdoption(ctx context.Context, tx *store.Tx, file catalogrow.MovieFile, candidate libraryadoption.Candidate, input *libraryroots.AdoptionConfirmation, title, metadataID string, reply adoptionReply) error {
	if file.RootFolderID != candidate.RootID || file.Path != candidate.Path || adoptionField(file.FileKey) != candidate.FileKey {
		return problem(409, "conflict", "This path or file already belongs to another placement")
	}
	item, err := catalogrow.MovieByID(ctx, tx.Catalog, file.ItemID)
	if err != nil {
		return err
	}
	known, err := moviecatalog.MovieByExternalID(ctx, tx.Catalog, metadataID)
	if err != nil {
		return err
	}
	matchesID := known != nil && known.ID == item.ID || known == nil && item.MetadataID == metadataID
	if !matchesID || item.Title != title || item.Year != input.Year || item.Slot != input.Slot || adoptionField(file.CandidateID) != candidate.ID {
		return problem(409, "conflict", "This file already has a different placement")
	}
	return reply(ctx, tx.Catalog, item, []catalogrow.MovieFile{file})
}

func adoptionField(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func (*Catalogue) FileExtras(ctx context.Context, catalog *ent.Client, fileID int64) ([]*ent.CatalogFileExtra, error) {
	return catalog.CatalogFileExtra.Query().Where(catalogfileextra.FileIDEQ(fileID)).Order(ent.Asc("path")).All(ctx)
}
func (*Catalogue) RootsInScope(ctx context.Context, catalog *ent.Client, scope access.Scope) (bool, []string, error) {
	return moviecatalog.RootsInScope(ctx, catalog, scope)
}
