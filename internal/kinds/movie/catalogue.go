package movie

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	"github.com/gpdl49/bonnyread/internal/domain/library/monitoring"
	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tmdb"
	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/searchintent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
)

const Slot = "1080p"

type Catalogue struct {
	now             func() time.Time
	legacyIndexer   func() *acquisition.Client
	tmdb            *tmdb.Client
	queueItemSearch func(context.Context, *store.Tx, int64, searchintent.Lane, string, *string) (int, error)
}

func NewCatalogue(legacyIndexer func() *acquisition.Client, metadata *tmdb.Client,
	queueItemSearch func(context.Context, *store.Tx, int64, searchintent.Lane, string, *string) (int, error), now func() time.Time) *Catalogue {
	return &Catalogue{now: now, legacyIndexer: legacyIndexer, tmdb: metadata, queueItemSearch: queueItemSearch}
}

type Problem struct {
	Status int
	Code   string
	Detail string
}

func (p *Problem) Error() string { return p.Code }

func problem(status int, code, detail string) error {
	return &Problem{Status: status, Code: code, Detail: detail}
}

func AuthorizeMonitor(ctx context.Context, catalog *ent.Client, principal access.Principal) error {
	// The monitored movie imports into the default movie root (IAM-064).
	target := access.Target{Kind: access.KindMovie}
	if root, err := libraryroots.DefaultMovieRoot(ctx, catalog); err == nil {
		if target, err = moviecatalog.RootTarget(ctx, catalog, root.ID); err != nil {
			return err
		}
	} else if !ent.IsNotFound(err) {
		return err
	}
	return access.AuthorizeMutation(principal, "library:create", target)
}

func (s *Catalogue) Monitor(ctx context.Context, tx *store.Tx, principal access.Principal, input acquisition.Movie, searchOnAdd bool, providerErr error, minimum ...titleslot.MinimumAvailability) (*catalogrow.Movie, error) {
	if providerErr != nil {
		return nil, providerErr
	}
	if err := AuthorizeMonitor(ctx, tx.Catalog, principal); err != nil {
		return nil, err
	}
	// Adding a monitored movie again is idempotent; another movie is added
	// beside it (multi-movie library).
	movies, err := catalogrow.AllMovies(ctx, tx.Catalog)
	if err != nil {
		return nil, err
	}
	if i := slices.IndexFunc(movies, func(m *catalogrow.Movie) bool { return m.SlotPath == "" && m.MetadataID == input.ID }); i >= 0 {
		prior := movies[i]
		if !prior.Monitored {
			if err := moviecatalog.Authorize(ctx, tx.Catalog, principal, "library:update", prior); err != nil {
				return nil, err
			}
			slot, err := tx.Catalog.ItemSlot.UpdateOneID(prior.ItemSlotID).SetMonitored(true).AddVersion(1).Save(ctx)
			if err != nil {
				return nil, err
			}
			if err := monitoring.PublishChange(ctx, tx, slot, "manual"); err != nil {
				return nil, err
			}
			prior.Monitored = true
		}
		if prior.RuntimeMinutes == nil && input.RuntimeMinutes != nil {
			if err := moviecatalog.SetMovieRuntime(ctx, tx, prior.ID, *input.RuntimeMinutes); err != nil {
				return nil, err
			}
			if prior, err = catalogrow.MovieByID(ctx, tx.Catalog, prior.ID); err != nil {
				return nil, err
			}
		}
		return prior, nil
	}
	if strings.HasPrefix(input.ID, "tmdb:") {
		adoptedIDs := make([]string, 0, len(input.ExternalIDs))
		for _, id := range input.ExternalIDs {
			adoptedIDs = append(adoptedIDs, "library:"+id)
		}
		if slices.ContainsFunc(movies, func(m *catalogrow.Movie) bool { return slices.Contains(adoptedIDs, m.MetadataID) }) {
			return nil, problem(409, "title_exists", "This movie already exists in the library")
		}
	}
	var availability *titleslot.MinimumAvailability
	if len(minimum) > 0 && minimum[0] != "" {
		availability = &minimum[0]
	} else if strings.HasPrefix(input.ID, "tmdb:") {
		availability = new(titleslot.MinimumAvailabilityReleased)
	}
	view, err := moviecatalog.CreateMovie(ctx, tx, moviecatalog.MovieInput{Now: s.now(), Title: input.Title, Year: input.Year,
		RuntimeMinutes: input.RuntimeMinutes, MinimumAvailability: availability, Slot: Slot, ExternalIDs: append([]string{input.ID}, input.ExternalIDs...)})
	if errors.Is(err, moviecatalog.ErrMovieHasNoSlot) {
		return nil, problem(409, "conflict", "Configure a default movie root folder and a movie quality profile before monitoring a movie")
	}
	if errors.Is(err, moviecatalog.ErrMovieExists) {
		return nil, problem(409, "title_exists", "This movie already exists in the library")
	}
	if err != nil {
		return nil, err
	}
	if err := store.PublishChange(ctx, tx, "items", "item", view.APIID(), "created", 1); err != nil {
		return nil, err
	}
	// Search-on-add is opt-in (DOM-073); the search runs in the added lane
	// (DLD-111).
	if searchOnAdd {
		if _, err := s.queueItemSearch(ctx, tx, view.ID, searchintent.LaneAdded, "added", nil); err != nil {
			return nil, err
		}
	}
	return view, nil
}

func (*Catalogue) AuthorizeMonitor(ctx context.Context, catalog *ent.Client, principal access.Principal) error {
	return AuthorizeMonitor(ctx, catalog, principal)
}

type RootBootstrap struct{}

func (RootBootstrap) EnsureRequestSlot(ctx context.Context, tx *store.Tx) error {
	_, err := moviecatalog.EnsureMovieRequestSlot(ctx, tx, Slot)
	return err
}
